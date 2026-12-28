package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/buildinfo"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/health"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/metrics"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/route"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/store"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/timezone"
)

// defaultPluginName is the plugin's name unless core configures another
// (KIGUMI_PLUGIN_NAME).
const defaultPluginName = "catalog-source-signins"

const (
	maxBodyBytes       = 1 << 20
	defaultExpireAfter = 30 * 24 * time.Hour
	maxProfileField    = 256
	maxGroups          = 500
	coreCaller         = "kigumi" // X-Kigumi-Caller on the calls core makes as itself
)

// The annotations on every entity the plugin lists. Per auth plugin keys
// are added side by side, so a user who signs in through two keeps both.
const (
	managedByKey    = "kigumi/managed-by"
	managedBy       = "signin" // core takes such a User as no User entity
	syncedAtKey     = "kigumi/synced-at."
	idpSubjectKey   = "kigumi/idp-subject."
	observedPrec    = "observed"
	userLocation    = "users/"
	groupLocation   = "groups/"
	signinsPath     = "/_kigumi/cap/signin-observer.v1/signins"
	documentsPath   = "/_kigumi/cap/catalog-source.v1/documents"
	signinEvent     = "signin"
	revalidateEvent = "revalidate"
)

// nameRE is an entity name, as the catalog takes it; pluginRE a plugin name.
var (
	nameRE   = regexp.MustCompile(`^[a-z0-9]([a-z0-9._-]{0,62}[a-z0-9])?$`)
	pluginRE = regexp.MustCompile(`^[a-z][a-z0-9-]{0,62}$`)
)

type config struct {
	ExpireAfter time.Duration
	Providers   []string // the auth plugins whose sign-ins are listed; empty for all
}

// answer is a documents answer as sent: the JSON body and its ETag.
type answer struct {
	body    []byte
	etag    string
	version int64
	cfg     *config
}

type server struct {
	configured atomic.Bool       // it took a config from core
	health     health.Conditions // its answer to GET /_kigumi/health
	name       string            // the configured plugin name
	token      [sha256.Size]byte // sha256 of the bearer token, compared in constant time
	api        *http.ServeMux
	db         *store.DB
	signins    *signins
	now        func() time.Time

	mu   sync.Mutex
	cfg  *config
	last *answer
}

func newServer(token string, db *store.DB, now func() time.Time) *server {
	s := &server{name: defaultPluginName, token: sha256.Sum256([]byte(token)), db: db, signins: &signins{db}, now: now,
		cfg: &config{ExpireAfter: defaultExpireAfter}}
	s.api = http.NewServeMux()
	s.api.HandleFunc("GET /_kigumi/manifest", s.handleManifest)
	s.api.HandleFunc("GET /_kigumi/health", s.handleHealth)
	s.api.Handle("GET /_kigumi/metrics", metrics.Handler())
	s.api.HandleFunc("PUT /_kigumi/config", health.TakeConfig(s.handleConfig))
	s.api.HandleFunc("GET "+documentsPath, s.handleDocuments)
	s.api.HandleFunc("POST "+signinsPath, s.handleSignin)
	s.api.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		writeError(w, http.StatusNotFound, "not_found", "no such endpoint")
	})
	return s
}

// ServeHTTP checks the bearer token on every request before routing.
func (s *server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !s.tokenOK(r) {
		w.Header().Set("WWW-Authenticate", "Bearer")
		writeError(w, http.StatusUnauthorized, "unauthorized", "missing or invalid plugin token")
		return
	}
	route.Named(s.api).ServeHTTP(w, r)
}

func (s *server) tokenOK(r *http.Request) bool {
	h := r.Header.Get("Authorization")
	const prefix = "Bearer "
	if len(h) <= len(prefix) || !strings.EqualFold(h[:len(prefix)], prefix) {
		return false
	}
	got := sha256.Sum256([]byte(h[len(prefix):]))
	return subtle.ConstantTimeCompare(got[:], s.token[:]) == 1
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, code int, errCode, msg string) {
	writeJSON(w, code, map[string]any{"error": map[string]string{"code": errCode, "message": msg}})
}

// ---- config ----

func parseConfig(raw []byte) (*config, error) {
	var in struct {
		ExpireAfter *string   `json:"expireAfter"`
		Providers   *[]string `json:"providers"`
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		return nil, fmt.Errorf("invalid config: %w", err)
	}
	if dec.More() {
		return nil, errors.New("invalid config: trailing data")
	}
	c := &config{ExpireAfter: defaultExpireAfter}
	if in.ExpireAfter != nil {
		d, err := time.ParseDuration(*in.ExpireAfter)
		if err != nil || d < time.Hour {
			return nil, fmt.Errorf("invalid config: expireAfter %q must be a Go duration of at least 1h, such as 720h", *in.ExpireAfter)
		}
		c.ExpireAfter = d
	}
	if in.Providers != nil {
		for _, p := range *in.Providers {
			if !pluginRE.MatchString(p) {
				return nil, fmt.Errorf("invalid config: providers: %q is not a plugin name", p)
			}
		}
		c.Providers = *in.Providers
	}
	return c, nil
}

// applyConfig validates raw and makes it current; an invalid one changes
// nothing. What was noted under the last config is kept.
func (s *server) applyConfig(raw []byte) error {
	c, err := parseConfig(raw)
	if err != nil {
		return err
	}
	s.mu.Lock()
	s.cfg, s.last = c, nil
	s.mu.Unlock()
	return nil
}

func (s *server) config() *config {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cfg
}

func (s *server) handleConfig(w http.ResponseWriter, r *http.Request) {
	raw, err := io.ReadAll(io.LimitReader(r.Body, maxBodyBytes))
	if err == nil {
		err = s.applyConfig(raw)
	}
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_config", err.Error())
		return
	}
	s.configured.Store(true)
	w.WriteHeader(http.StatusNoContent)
}

// ---- sign-ins ----

// signin is what core tells of a sign-in (signin-observer.v1).
type signin struct {
	Event      string    `json:"event"`
	Provider   string    `json:"provider"`
	User       string    `json:"user"`
	IdPSubject string    `json:"idpSubject"`
	Groups     []string  `json:"groups"`
	Name       string    `json:"name"`
	Email      string    `json:"email"`
	Timezone   string    `json:"timezone"`
	At         time.Time `json:"at"`
}

// zone is z when it is an IANA zone, else "": core checks it, but what
// lands in the catalog must hold even for a plugin run by hand.
func zone(z string) string {
	if timezone.Load(z, nil) == nil {
		return ""
	}
	return z
}

// handleSignin serves signin-observer.v1: it notes who signed in. Only core
// may tell it; another plugin could otherwise list anyone it liked.
func (s *server) handleSignin(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("X-Kigumi-Caller") != coreCaller {
		writeError(w, http.StatusForbidden, "forbidden", "only core tells of sign-ins")
		return
	}
	var in signin
	if err := json.NewDecoder(io.LimitReader(r.Body, maxBodyBytes)).Decode(&in); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "malformed body: "+err.Error())
		return
	}
	user := nameOf(in.User, "user")
	switch {
	case in.Event != signinEvent && in.Event != revalidateEvent:
		writeError(w, http.StatusBadRequest, "bad_request", "event must be signin or revalidate")
		return
	case !pluginRE.MatchString(in.Provider):
		writeError(w, http.StatusBadRequest, "bad_request", "provider is not a plugin name")
		return
	case user == "":
		writeError(w, http.StatusBadRequest, "bad_request", "user is not a user in the default namespace")
		return
	case in.At.IsZero():
		writeError(w, http.StatusBadRequest, "bad_request", "at is required")
		return
	}
	cfg := s.config()
	if len(cfg.Providers) > 0 && !slices.Contains(cfg.Providers, in.Provider) {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	now := s.now()
	if in.At.After(now) { // the clocks are the same host's, or near enough
		in.At = now
	}
	if now.Sub(in.At) >= cfg.ExpireAfter {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	var groups []string
	for _, g := range in.Groups {
		if name := nameOf(g, "group"); name != "" && len(groups) < maxGroups {
			groups = append(groups, name)
		}
	}
	slices.Sort(groups)
	sn := seen{
		IdPSubject: clip(in.IdPSubject), Groups: slices.Compact(groups),
		Name: clip(in.Name), Email: clip(in.Email), Timezone: zone(in.Timezone), At: in.At.UTC().Truncate(time.Second),
	}
	changed, err := s.signins.note(r.Context(), user, in.Provider, sn)
	if err != nil {
		if !errors.Is(err, store.ErrUnavailable) {
			slog.ErrorContext(r.Context(), "cannot save who signed in", "err", err)
		}
		writeError(w, http.StatusServiceUnavailable, "unavailable", "cannot save the sign-in")
		return
	}
	if changed {
		slog.DebugContext(r.Context(), "sign-in noted", "user", user, "provider", in.Provider, "event", in.Event)
	}
	w.WriteHeader(http.StatusNoContent)
}

// clip answers s when it is short enough to list and has no control
// characters, else "".
func clip(s string) string {
	if len(s) > maxProfileField || strings.ContainsFunc(s, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
		return ""
	}
	return s
}

// ---- documents ----

// document is one catalog-source.v1 document.
type document struct {
	Location   string `json:"location"`
	Line       int    `json:"line"`
	Precedence string `json:"precedence"`
	UpdatedAt  string `json:"updatedAt,omitempty"`
	Document   any    `json:"document"`
}

// documents answers the users who signed in, and their groups, forgetting
// first what is older than expireAfter.
func (s *server) documents(ctx context.Context) (*answer, error) {
	cfg := s.config()
	version, err := s.signins.expire(ctx, s.now(), cfg.ExpireAfter)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.last != nil && s.last.version == version && s.last.cfg == cfg {
		return s.last, nil
	}
	users, version, err := s.signins.all(ctx)
	if err != nil {
		return nil, err
	}
	docs := buildDocuments(users, cfg)
	body, err := json.Marshal(map[string]any{"items": docs, "problems": []any{}})
	if err != nil {
		return nil, err
	}
	body = append(body, '\n')
	sum := sha256.Sum256(body)
	s.last = &answer{body: body, etag: `"` + hex.EncodeToString(sum[:16]) + `"`, version: version, cfg: cfg}
	return s.last, nil
}

// buildDocuments answers a User for each user and a Group for each group
// they are in, by location. Users of auth plugins cfg no longer lists are
// left out.
func buildDocuments(users map[string]map[string]seen, cfg *config) []document {
	docs := []document{}
	groups := map[string]bool{}
	for user, byPlugin := range users {
		annotations := map[string]string{managedByKey: managedBy}
		var memberOf []string
		var latest seen
		listed := false
		for plugin, sn := range byPlugin {
			if len(cfg.Providers) > 0 && !slices.Contains(cfg.Providers, plugin) {
				continue
			}
			listed = true
			annotations[syncedAtKey+plugin] = sn.At.Format(time.RFC3339)
			if sn.IdPSubject != "" {
				annotations[idpSubjectKey+plugin] = sn.IdPSubject
			}
			memberOf = append(memberOf, sn.Groups...)
			if sn.At.After(latest.At) || sn.At.Equal(latest.At) && sn.Name+sn.Email > latest.Name+latest.Email {
				latest = sn
			}
		}
		if !listed {
			continue
		}
		slices.Sort(memberOf)
		memberOf = slices.Compact(memberOf)
		spec := map[string]any{}
		profile := map[string]string{}
		if latest.Name != "" {
			profile["displayName"] = latest.Name
		}
		if latest.Email != "" {
			profile["email"] = latest.Email
		}
		if latest.Timezone != "" {
			profile["timezone"] = latest.Timezone
		}
		if len(profile) > 0 {
			spec["profile"] = profile
		}
		if len(memberOf) > 0 {
			spec["memberOf"] = memberOf
		}
		for _, g := range memberOf {
			groups[g] = true
		}
		docs = append(docs, document{Location: userLocation + user, Precedence: observedPrec, UpdatedAt: latest.At.Format(time.RFC3339), Document: map[string]any{
			"apiVersion": "kigumi/v1", "kind": "User",
			"metadata": map[string]any{"name": user, "annotations": annotations},
			"spec":     spec,
		}})
	}
	for g := range groups {
		docs = append(docs, document{Location: groupLocation + g, Precedence: observedPrec, Document: map[string]any{
			"apiVersion": "kigumi/v1", "kind": "Group",
			"metadata": map[string]any{"name": g, "annotations": map[string]string{managedByKey: managedBy}},
			"spec":     map[string]any{},
		}})
	}
	sort.Slice(docs, func(i, j int) bool { return docs[i].Location < docs[j].Location })
	return docs
}

func (s *server) handleDocuments(w http.ResponseWriter, r *http.Request) {
	a, err := s.documents(r.Context())
	if err != nil {
		slog.ErrorContext(r.Context(), "cannot read who signed in", "err", err)
		writeError(w, http.StatusServiceUnavailable, "source_unavailable", "who signed in can't be read right now")
		return
	}
	w.Header().Set("ETag", a.etag)
	if etagMatches(r.Header.Get("If-None-Match"), a.etag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Write(a.body)
}

// etagMatches reports whether an If-None-Match header names etag.
func etagMatches(header, etag string) bool {
	for _, t := range strings.Split(header, ",") {
		if t = strings.TrimSpace(t); t == etag || t == "*" {
			return true
		}
	}
	return false
}

func (s *server) handleHealth(w http.ResponseWriter, r *http.Request) {
	s.health.SetConfigured(s.configured.Load())
	s.db.SetCondition(&s.health)
	s.health.Write(w)
}

func (s *server) handleManifest(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.manifest())
}

// manifest is the plugin manifest core fetches from /_kigumi/manifest.
func (s *server) manifest() map[string]any {
	return map[string]any{
		"apiVersion":  "kigumi/v1",
		"database":    true,
		"telemetry":   map[string]any{"metrics": map[string]any{}}, // the SDK's shared metrics only
		"name":        s.name,
		"version":     buildinfo.Version(),
		"description": "Catalog source: a User entity for each user who signs in, and a Group for each of their groups",
		"title":       "Signed-in users",
		"provides":    []string{"catalog-source.v1", "signin-observer.v1"},
		"configSchema": map[string]any{
			"type":                 "object",
			"additionalProperties": false,
			"properties": map[string]any{
				"expireAfter": map[string]any{"type": "string", "default": "720h", "description": "How long after their last sign-in through an auth plugin a user stops being listed for it, as a Go duration of at least 1h"},
				"providers": map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "default": []string{},
					"description": "The auth plugins, by name in kigumi.yml, whose sign-ins are listed; empty for all"},
			},
		},
	}
}
