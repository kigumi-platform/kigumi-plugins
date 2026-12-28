package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/prometheus/client_golang/prometheus"
	"golang.org/x/crypto/bcrypt"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/buildinfo"
	"kigumi.sadman.xyz/kigumi/spec"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/health"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/logs"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/metrics"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/route"
	records "kigumi.sadman.xyz/kigumi-plugins/sdk/go/store"
)

// defaultPluginName is the plugin's name unless core configures another
// (KIGUMI_PLUGIN_NAME), which lets one binary run as several plugins.
const defaultPluginName = "auth-basic"

const (
	defaultTTL = 12 * time.Hour
	// revalidate is how often core asks whether a session still stands, so a
	// removed user, a new password or new groups apply within it.
	revalidate   = "15s"
	coreTimeout  = 5 * time.Second
	defaultLabel = "Username and password"
	defaultIcon  = "lock"
	maxBodyBytes = 1 << 20
)

type config struct {
	SessionTTL      time.Duration
	Label           string
	Icon            string
	AddressFailures int // failed sign-ins from one address that lock it; 0 never
}

type server struct {
	health    health.Conditions // its answer to GET /_kigumi/health
	name      string            // the configured plugin name
	token     [sha256.Size]byte // sha256 of the bearer token, compared in constant time
	db        *records.DB
	store     *store
	users     *limiter // failed sign-ins by username
	addresses *limiter // failed sign-ins by client address, of any users
	dummyHash []byte
	mux       *http.ServeMux

	// metrics and checks: see metrics.go.
	metrics *metrics.Registry
	checks  *prometheus.CounterVec

	// core is core's local URL, which sign-ins are handed to with
	// coreToken, this plugin's token.
	core      string
	coreToken string
	client    *http.Client

	mu  sync.RWMutex
	cfg *config // nil until configured
}

// newServer prepares a server that keeps its users in db, and the
// password-timing dummy hash.
func newServer(token string, db *records.DB) (*server, error) {
	junk := make([]byte, 32)
	if _, err := rand.Read(junk); err != nil {
		return nil, err
	}
	// Computed once, at the same cost as real hashes, so unknown users take as long as known ones.
	dummy, err := bcrypt.GenerateFromPassword(junk, bcryptCost)
	if err != nil {
		return nil, err
	}
	s := &server{name: defaultPluginName,
		token:     sha256.Sum256([]byte(token)),
		db:        db,
		store:     &store{db},
		users:     newLimiter(db, "user", maxFailures, lockDuration),
		addresses: newLimiter(db, "address", defaultAddressFailures, addressLock),
		dummyHash: dummy,
		coreToken: token,
		client:    &http.Client{Timeout: coreTimeout, Transport: logs.Transport(nil)},
	}
	s.mux = http.NewServeMux()
	s.mux.HandleFunc("GET /_kigumi/manifest", s.handleManifest)
	s.mux.HandleFunc("GET /_kigumi/health", s.handleHealth)
	s.initMetrics()
	s.mux.HandleFunc("PUT /_kigumi/config", health.TakeConfig(s.handleConfig))
	s.mux.HandleFunc("POST /_kigumi/cap/auth.v1/authenticate", s.handleAuthenticate)
	s.mux.HandleFunc("POST /_kigumi/cap/auth.v1/session", s.handleSession)
	s.mux.HandleFunc("POST /_kigumi/cap/auth.v1/user", s.handleUser)
	s.mux.HandleFunc("/", s.serveUI)
	return s, nil
}

// ServeHTTP checks the bearer token on every request before routing.
func (s *server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !s.tokenOK(r) {
		w.Header().Set("WWW-Authenticate", "Bearer")
		writeJSON(w, http.StatusUnauthorized, map[string]any{"error": map[string]string{"code": "unauthorized", "message": "missing or invalid plugin token"}})
		return
	}
	route.Hand(s.mux, nil, mountPrefix).ServeHTTP(w, r)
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

// ---- config ----

func parseConfig(raw []byte) (*config, error) {
	var in struct {
		SessionTTL *string `json:"sessionTTL"`
		Label      *string `json:"label"`
		Icon       *string `json:"icon"`
		// AddressFailures is failed sign-ins from one address within 15
		// minutes that lock it for 15 minutes.
		AddressFailures *int `json:"addressFailures"`
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		return nil, fmt.Errorf("invalid config: %w", err)
	}
	if dec.More() {
		return nil, errors.New("invalid config: trailing data")
	}
	c := &config{SessionTTL: defaultTTL, Label: defaultLabel, Icon: defaultIcon, AddressFailures: defaultAddressFailures}
	if in.SessionTTL != nil {
		d, err := time.ParseDuration(*in.SessionTTL)
		if err != nil || d <= 0 {
			return nil, fmt.Errorf("invalid sessionTTL %q: want a positive Go duration such as 12h", *in.SessionTTL)
		}
		c.SessionTTL = d
	}
	if in.Label != nil {
		if n := utf8.RuneCountInString(*in.Label); n < 1 || n > 64 {
			return nil, errors.New("invalid label: want 1 to 64 characters")
		}
		c.Label = *in.Label
	}
	if in.Icon != nil {
		if !slices.Contains(spec.Icons, *in.Icon) {
			return nil, errors.New("invalid icon: want a name from the shell's sprite")
		}
		c.Icon = *in.Icon
	}
	if in.AddressFailures != nil {
		if n := *in.AddressFailures; n < 0 || n > 10_000 {
			return nil, errors.New("invalid addressFailures: want 0 (no limit) to 10000")
		}
		c.AddressFailures = *in.AddressFailures
	}
	return c, nil
}

// applyConfig validates raw and, if valid, makes the server ready.
func (s *server) applyConfig(raw []byte) error {
	c, err := parseConfig(raw)
	if err != nil {
		return err
	}
	s.mu.Lock()
	s.cfg = c
	s.mu.Unlock()
	s.addresses.setMax(c.AddressFailures)
	return nil
}

// config returns the applied config, or nil before configuration.
func (s *server) config() *config {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.cfg
}

func (s *server) handleConfig(w http.ResponseWriter, r *http.Request) {
	raw, err := io.ReadAll(io.LimitReader(r.Body, maxBodyBytes))
	if err == nil {
		err = s.applyConfig(raw)
	}
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": map[string]string{"code": "invalid_config", "message": err.Error()}})
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *server) handleHealth(w http.ResponseWriter, r *http.Request) {
	s.health.SetConfigured(s.config() != nil)
	s.db.SetCondition(&s.health)
	s.health.Write(w)
}

// handleManifest serves the manifest. auth.label follows the applied config,
// which in managed mode is KIGUMI_CONFIG, applied before the server listens,
// so core sees the configured label when it first reads the manifest.
func (s *server) handleManifest(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.manifest())
}

// manifest is the plugin manifest core fetches from /_kigumi/manifest.
func (s *server) manifest() map[string]any {
	label, icon := defaultLabel, defaultIcon
	if cfg := s.config(); cfg != nil {
		label, icon = cfg.Label, cfg.Icon
	}
	return map[string]any{
		"apiVersion":  "kigumi/v1",
		"database":    true,
		"telemetry":   map[string]any{"metrics": map[string]any{"prefix": metrics.Prefix(defaultPluginName)}},
		"name":        s.name,
		"version":     buildinfo.Version(),
		"description": "Username and password sign-in, with sessions kept by core, and HTTP Basic for API clients",
		"title":       "Password sign-in",
		"provides":    []string{"auth.v1"},
		"mount":       "/auth",
		"runtime":     map[string]any{"localFs": true},
		"ui":          map[string]any{"entry": "/login"},
		// Core keeps the sessions this plugin signs users in to, and asks it
		// about requests with an Authorization header (HTTP Basic).
		"auth": map[string]any{"label": label, "icon": icon, "anonymous": false, "sessions": "core", "revalidate": revalidate, "lookup": true, "reauth": true, "bearerPrefixes": []string{}, "basic": true},
		"configSchema": map[string]any{
			"type":                 "object",
			"additionalProperties": false,
			"properties": map[string]any{
				"sessionTTL": map[string]any{"type": "string", "default": "12h", "description": "How long a sign-in lasts at most, as a Go duration, e.g. 12h; core's auth.sessions.maxAge applies too"},
				"label":      map[string]any{"type": "string", "minLength": 1, "maxLength": 64, "default": defaultLabel, "description": "Text of this login's button on the sign-in chooser"},
				"icon":       map[string]any{"type": "string", "enum": spec.Icons, "default": defaultIcon, "description": "Icon of this login on the sign-in chooser"},
				"addressFailures": map[string]any{"type": "integer", "minimum": 0, "maximum": 10000, "default": defaultAddressFailures,
					"description": "Failed sign-ins from one address, of any users, within 15 minutes that lock the address out for 15 minutes; 0 for no limit. Stops password spraying. Behind a proxy it needs core's server.trustedProxies"},
			},
		},
	}
}

// ---- auth.v1 ----

type identity struct {
	Sub    string   `json:"sub"`
	Groups []string `json:"groups,omitempty"`
}

func (s *server) handleAuthenticate(w http.ResponseWriter, r *http.Request) {
	if s.config() == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": map[string]string{"code": "not_configured", "message": "the plugin has not received its configuration yet"}})
		return
	}
	var req struct {
		Headers map[string][]string `json:"headers"`
		Client  struct {
			IP string `json:"ip"`
		} `json:"client"`
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, maxBodyBytes))
	if err != nil || !isJSONObject(raw) || json.Unmarshal(raw, &req) != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": map[string]string{"code": "bad_request", "message": "body must be a JSON object"}})
		return
	}
	var id *identity
	u, err := s.identify(r.Context(), req.Headers, req.Client.IP)
	if err != nil {
		writeStoreError(w, r, err)
		return
	}
	if u != nil {
		id = &identity{Sub: u.Username, Groups: u.Groups}
	}
	writeJSON(w, http.StatusOK, map[string]any{"identity": id})
}

func isJSONObject(b []byte) bool {
	b = bytes.TrimSpace(b)
	return len(b) > 0 && b[0] == '{'
}

// identify resolves the forwarded Authorization header (HTTP Basic) to a
// user, or nil, for a request from ip. Browsers sign in through core, which
// keeps their sessions.
func (s *server) identify(ctx context.Context, headers map[string][]string, ip string) (*User, error) {
	var authz []string
	for k, v := range headers {
		if strings.EqualFold(k, "authorization") {
			authz = append(authz, v...)
		}
	}
	r := http.Request{Header: http.Header{"Authorization": authz}}
	if user, pass, ok := r.BasicAuth(); ok {
		return s.checkPassword(ctx, user, pass, ip)
	}
	return nil, nil
}

// handleSession answers core's session check: a session stands while its
// user exists with the password it signed in with (externalId is that
// password's fingerprint), and has the user's groups now.
func (s *server) handleSession(w http.ResponseWriter, r *http.Request) {
	if s.config() == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": map[string]string{"code": "not_configured", "message": "the plugin has not received its configuration yet"}})
		return
	}
	var req struct {
		Sub        string `json:"sub"`
		ExternalID string `json:"externalId"`
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, maxBodyBytes))
	if err != nil || !isJSONObject(raw) || json.Unmarshal(raw, &req) != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": map[string]string{"code": "bad_request", "message": "body must be a JSON object"}})
		return
	}
	var id *identity
	if name, ok := strings.CutPrefix(req.Sub, "user:default/"); ok {
		u, ok, err := s.store.lookup(r.Context(), name)
		var fp string
		if err == nil && ok {
			fp, err = s.store.fingerprintOf(r.Context(), &u)
		}
		if err != nil {
			writeStoreError(w, r, err)
			return
		}
		if ok && subtle.ConstantTimeCompare([]byte(req.ExternalID), []byte(fp)) == 1 {
			id = &identity{Sub: u.Username, Groups: u.Groups}
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"identity": id})
}

// handleUser answers core's user lookup: who a user is now, or null when it no longer has them, which stops their API tokens.
func (s *server) handleUser(w http.ResponseWriter, r *http.Request) {
	if s.config() == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": map[string]string{"code": "not_configured", "message": "the plugin has not received its configuration yet"}})
		return
	}
	var req struct {
		Sub string `json:"sub"`
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, maxBodyBytes))
	if err != nil || !isJSONObject(raw) || json.Unmarshal(raw, &req) != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": map[string]string{"code": "bad_request", "message": "body must be a JSON object"}})
		return
	}
	var id *identity
	if name, ok := strings.CutPrefix(req.Sub, "user:default/"); ok {
		u, ok, err := s.store.lookup(r.Context(), name)
		if err != nil {
			writeStoreError(w, r, err)
			return
		}
		if ok {
			id = &identity{Sub: u.Username, Groups: u.Groups}
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"identity": id})
}

// logName is the form of a typed username that the limiter counts and logs
// carry: lower case and at most 64 bytes.
func logName(username string) string {
	name := strings.ToLower(username)
	if len(name) > 64 {
		name = name[:64]
	}
	return name
}

// checkPassword answers the user with these credentials, nil when they are
// wrong, for client address ip ("" when not known), applying the
// failed-login limits by user and by address. An error is the database away,
// or too many at once: the limits can't be checked then, so nobody signs in.
// bcrypt always runs (against a dummy hash for unknown users) so timing does
// not reveal which usernames exist. Failures are counted for unknown names
// too. A success clears the user's failures, never the address's: one account
// an attacker holds must not let them go on guessing others.
func (s *server) checkPassword(ctx context.Context, username, password, ip string) (*User, error) {
	name := logName(username)
	byUser, ok, err := s.users.begin(ctx, name)
	defer func() { byUser.end(ctx) }()
	var byAddress *attempt
	if err == nil && ok {
		byAddress, ok, err = s.addresses.begin(ctx, addressKey(ip))
	}
	defer func() { byAddress.end(ctx) }()
	if err != nil {
		s.checks.WithLabelValues(checkUnavailable).Inc()
		return nil, err
	}
	if !ok {
		s.checks.WithLabelValues(checkLocked).Inc()
		return nil, nil
	}
	u, found, err := s.store.lookup(ctx, name)
	if err != nil { // nobody failed: the users are away
		s.checks.WithLabelValues(checkUnavailable).Inc()
		return nil, err
	}
	hash := s.dummyHash
	if found {
		hash = []byte(u.PasswordHash)
	}
	err = bcrypt.CompareHashAndPassword(hash, []byte(password))
	if err != nil || !found {
		if err != nil && !errors.Is(err, bcrypt.ErrMismatchedHashAndPassword) {
			slog.Warn("password check failed", "user", name, "err", err)
		}
		result := checkWrongPassword
		if !found {
			result = checkUnknownUser
		}
		s.checks.WithLabelValues(result).Inc()
		return nil, errors.Join(byUser.failed(ctx), byAddress.failed(ctx))
	}
	s.checks.WithLabelValues(checkSuccess).Inc()
	byUser.succeeded(ctx)
	return &u, nil
}
