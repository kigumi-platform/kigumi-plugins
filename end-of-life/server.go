package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/authz"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/buildinfo"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/catalog"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/events"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/facts"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/health"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/logs"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/metrics"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/permissions"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/route"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/running"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/software"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/store"
)

// defaultPluginName is the plugin's name unless core configures another
// (KIGUMI_PLUGIN_NAME).
const (
	defaultPluginName = "end-of-life"
)

const (
	validatorCapability = "entity-validator.v1"
	maxBodyBytes        = 1 << 20
	maxValidateBody     = 32 << 20
	maxGlobal           = 50
	catalogTTL          = 10 * time.Second
	defSoonDays         = 90
	maxSoonDays         = 730
	defMaxAgeDays       = 30
	maxMaxAgeDays       = 365
)

var namespaceRE = regexp.MustCompile(`^[a-z0-9]([a-z0-9._-]{0,62}[a-z0-9])?$`)

type config struct {
	GlobalNamespaces []string     `json:"globalNamespaces"`
	Dates            datesConfig  `json:"dates"`
	SoonDays         *int         `json:"soonDays"`
	MaxAgeDays       *int         `json:"maxAgeDays"`
	Count            countConfig  `json:"count"`
	Notify           notifyConfig `json:"notify"`
}

func parseConfig(raw []byte) (*config, error) {
	c := &config{}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(c); err != nil {
		return nil, fmt.Errorf("invalid config: %w", err)
	}
	if dec.More() {
		return nil, errors.New("invalid config: trailing data")
	}
	if len(c.GlobalNamespaces) > maxGlobal {
		return nil, fmt.Errorf("invalid config: globalNamespaces: at most %d", maxGlobal)
	}
	for i, ns := range c.GlobalNamespaces {
		if !namespaceRE.MatchString(ns) {
			return nil, fmt.Errorf("invalid config: globalNamespaces[%d]: %q is not a namespace", i, ns)
		}
		if ns == "default" {
			return nil, fmt.Errorf("invalid config: globalNamespaces[%d]: default cannot be global: anyone who may add an entity there could change until when the company supports software; use a namespace only those who run kigumi may write to, such as kigumi-system", i)
		}
	}
	if c.SoonDays == nil {
		n := defSoonDays
		c.SoonDays = &n
	} else if *c.SoonDays < 0 || *c.SoonDays > maxSoonDays {
		return nil, fmt.Errorf("invalid config: soonDays: 0 to %d", maxSoonDays)
	}
	if c.MaxAgeDays == nil {
		n := defMaxAgeDays
		c.MaxAgeDays = &n
	} else if *c.MaxAgeDays < 1 || *c.MaxAgeDays > maxMaxAgeDays {
		return nil, fmt.Errorf("invalid config: maxAgeDays: 1 to %d", maxMaxAgeDays)
	}
	if c.Count.Categories == nil {
		c.Count.Categories = defaultCounts
	}
	if err := errors.Join(c.Dates.check(), c.Count.check(), c.Notify.check()); err != nil {
		return nil, fmt.Errorf("invalid config: %w", err)
	}
	return c, nil
}

// supports are the SoftwareSupports the catalog has, and what they say.
type supports struct {
	*rules
	ents []*entity
	key  string // changes with what they say
}

type server struct {
	configured atomic.Bool       // it took a config from core
	health     health.Conditions // its answer to GET /_kigumi/health
	metrics    *eolMetrics       // see metrics.go
	name       string            // the configured plugin name
	token      [sha256.Size]byte // sha256 of the bearer token, compared in constant time
	catalog    *catalog.Client
	authz      *authz.Client
	outline    atomic.Pointer[catalog.Outline] // the last large one
	db         *store.DB
	api        *http.ServeMux
	now        func() time.Time
	support    *catalog.Cache[*supports]

	dates     atomic.Pointer[dates] // never nil
	usedDates atomic.Int64          // their read_at in the database; -1 for none, as configured
	wake      chan struct{}         // the config changed

	pending running.Hints
	events  *events.Publisher

	recMu   sync.Mutex
	records records // follow
	view    *view   // of records, see current
	judged  map[judgedKey][]line

	mu  sync.Mutex
	cfg *config
}

func newServer(token string, db *store.DB) *server {
	cfg, err := parseConfig([]byte("{}"))
	if err != nil {
		panic(err)
	}
	s := &server{name: defaultPluginName, token: sha256.Sum256([]byte(token)), cfg: cfg, db: db, now: time.Now, wake: make(chan struct{}, 1),
		catalog: &catalog.Client{Token: token, HTTP: &http.Client{Timeout: 10 * time.Second, Transport: logs.Transport(nil)}}}
	s.authz = &authz.Client{Token: token, HTTP: s.catalog.HTTP}
	s.dates.Store(noDates())
	s.support = &catalog.Cache[*supports]{What: "SoftwareSupports", TTL: catalogTTL, Now: func() time.Time { return s.now() }, Fetch: s.fetchSupport}
	s.health.SetSeverity(condDates, health.SeverityWarning)
	s.health.ReadyWhen(health.Configured)
	s.api = http.NewServeMux()
	s.api.HandleFunc("GET /_kigumi/manifest", s.handleManifest)
	s.api.HandleFunc("GET /_kigumi/health", s.handleHealth)
	s.initMetrics()
	s.api.HandleFunc("PUT /_kigumi/config", health.TakeConfig(s.handleConfig))
	s.api.HandleFunc("GET /_kigumi/cap/entity-validator.v1/kinds", s.handleValidatedKinds)
	s.api.HandleFunc("POST /_kigumi/cap/entity-validator.v1/validate", s.handleValidate)
	(&facts.Source{Facts: offeredFacts, Read: s.readFacts}).Routes(s.api)
	s.api.HandleFunc("GET /_kigumi/cap/"+uiCapability+"/extensions", s.handleExtensions)
	s.api.HandleFunc("GET /_kigumi/cap/"+uiCapability+"/presence", s.handlePresence)
	s.api.HandleFunc("GET /_kigumi/cap/"+badgeCapability+"/badges", s.handleBadges)
	s.api.HandleFunc("GET /_kigumi/cap/"+calendarCapability+"/events", s.handleCalendarEvents)
	s.api.HandleFunc("/", s.serveUI)
	s.api.HandleFunc("/_kigumi/", func(w http.ResponseWriter, r *http.Request) {
		writeError(w, http.StatusNotFound, "not_found", "no such endpoint")
	})
	return s
}

// setCore points the plugin at core.
func (s *server) setCore(url string) { s.catalog.Core, s.authz.Core = url, url }

// run does the plugin's work besides answering until ctx ends.
func (s *server) run(ctx context.Context) {
	var wg sync.WaitGroup
	if s.catalog.Core != "" {
		w := catalog.NewWatcher(s.catalog.Core, s.catalog.Token, catalog.WatcherOptions{})
		s.support.Watch(w, supportKind)
		s.events = events.NewPublisher(s.catalog.Core, s.catalog.Token)
		s.hear(ctx, w, &wg)
		wg.Go(func() { s.events.Run(ctx) })
		wg.Go(func() { w.Run(ctx) })
		wg.Go(func() { s.db.Lead(ctx, "results", s.lead) })
		wg.Go(func() { s.db.Lead(ctx, "notices", (&teller{s: s}).run) }) // apart, so that a slow notify.v1 holds up no result
	}
	wg.Go(func() { s.db.Lead(ctx, "dates", s.refreshDates) })
	wg.Go(func() {
		for ctx.Err() == nil {
			if s.configured.Load() {
				s.takeDates(ctx)
			}
			wait := stepEvery
			if s.usedDates.Load() == 0 {
				wait = time.Second // nothing can be answered without
			}
			select {
			case <-ctx.Done():
			case <-time.After(wait):
			}
		}
	})
	wg.Wait()
}

// fetchSupport reads the company's SoftwareSupports.
func (s *server) fetchSupport(ctx context.Context) (*supports, bool, error) {
	var ents []*entity
	complete, err := s.catalog.List(ctx, catalog.Query{Kind: supportKind}, "", func(b json.RawMessage) {
		e, err := readEntity(b)
		if err != nil {
			slog.Warn("ignoring an entity that can't be read", "kind", supportKind, "err", err)
			return
		}
		ents = append(ents, e)
	})
	if err != nil {
		return nil, false, err
	}
	rs := compile(ents, s.config(), s.dates.Load())
	s.metrics.read(rs)
	h := sha256.New()
	for _, e := range ents {
		json.NewEncoder(h).Encode([]any{e.ref(), e.Spec})
	}
	return &supports{rs, ents, string(h.Sum(nil))}, complete, nil
}

// ServeHTTP checks the bearer token on every request before routing.
func (s *server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !s.tokenOK(r) {
		w.Header().Set("WWW-Authenticate", "Bearer")
		writeError(w, http.StatusUnauthorized, "unauthorized", "missing or invalid plugin token")
		return
	}
	route.Hand(s.api, apiRoutes, mountPrefix).ServeHTTP(w, r)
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

// applyConfig validates raw and makes it current; an invalid one changes
// nothing.
func (s *server) applyConfig(raw []byte) error {
	c, err := parseConfig(raw)
	if err != nil {
		return err
	}
	s.mu.Lock()
	s.cfg = c
	s.mu.Unlock()
	slog.Info("configured", "globalNamespaces", c.GlobalNamespaces, "dates", c.Dates.Source)
	s.support.Invalidate()
	s.configured.Store(true)
	select {
	case s.wake <- struct{}{}:
	default:
	}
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
	w.WriteHeader(http.StatusNoContent)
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
	str := func(d string) map[string]any {
		return map[string]any{"type": "string", "minLength": 1, "description": d}
	}
	object := func(d string, props map[string]any) map[string]any {
		return map[string]any{"type": "object", "additionalProperties": false, "description": d, "properties": props}
	}
	return map[string]any{
		"apiVersion":    "kigumi/v1",
		"telemetry":     map[string]any{"metrics": map[string]any{"prefix": metrics.Prefix(defaultPluginName)}},
		"name":          s.name,
		"version":       buildinfo.Version(),
		"title":         "End of life",
		"description":   "Knows how long software is supported, from public dates and the company's own, written as SoftwareSupport entities",
		"provides":      []string{validatorCapability, facts.Capability, uiCapability, badgeCapability, calendarCapability},
		"badges":        []map[string]string{{"id": badgeID, "scope": "entity", "title": "Software out of support, or soon"}},
		"mount":         defaultPrefix,
		"ui":            map[string]any{"entry": "/", "nav": map[string]any{"label": "End of life", "icon": "clock", "order": 41}},
		"public":        []string{"/assets/"}, // the card's module, which the catalog loads without a session
		"api":           map[string]any{"openapi": "/openapi.yml"},
		"requires":      []string{"catalog.v1"},
		"optional":      []string{deploymentCapability, registryCapability, software.Capability, "permission.v1", notifyCapability},
		"whenDown":      map[string]string{"catalog.v1": "stale", deploymentCapability: "stale", registryCapability: "stale", software.Capability: "stale", "permission.v1": "refuse", notifyCapability: "hide"},
		"notifications": topics,
		// For a person it only asks what they can read.
		"delegation": map[string][]string{"catalog.v1": {permissions.CatalogEntityRead}, deploymentCapability: {}, registryCapability: {}, software.Capability: {}},
		"database":   true,
		"events":     map[string]any{"subscribes": []string{catalog.EntityChanged, deploymentChanged, imagePushed, software.Changed}, "provides": []string{facts.Changed}},
		"configSchema": object("", map[string]any{
			"globalNamespaces": map[string]any{"type": "array", "maxItems": maxGlobal, "items": map[string]any{"type": "string", "pattern": namespaceRE.String()},
				"description": "Namespaces whose SoftwareSupports apply, such as kigumi-system; let only the platform's owners write there. One anywhere else is not applied"},
			"soonDays":   map[string]any{"type": "integer", "minimum": 0, "maximum": maxSoonDays, "description": "How many days before its last day software is shown as ending soon"},
			"maxAgeDays": map[string]any{"type": "integer", "minimum": 1, "maximum": maxMaxAgeDays, "description": "For how many days what a service runs counts as known when its deployments can't be read any more"},
			"dates": object("Where the public dates come from", map[string]any{
				"source": map[string]any{"type": "string", "enum": []string{sourceURL, sourceFile, sourceOff},
					"description": "url (the default), file, or off for only the company's own dates"},
				"url": object("For the source url", map[string]any{
					"address": map[string]any{"type": "string", "pattern": "^https://", "description": "Where to download them, " + publicDates + " unless you have a mirror"},
					"caFile":  str("A PEM file of the certificate authorities the address is trusted by, besides the system's"),
				}),
				"file": object("For the source file", map[string]any{
					"path": str("A file with the answer of " + publicDates + ", such as one a job downloads"),
				}),
			}),
			"notify": object("When teams are told about the software they run", map[string]any{
				"days": map[string]any{"type": "array", "maxItems": maxNotifyDays, "uniqueItems": true, "items": map[string]any{"type": "integer", "minimum": 0, "maximum": maxSoonDays},
					"description": "How many days before a version's last day its teams are told; unset, 180, 90 and 30. Empty for not at all"},
				"ended": map[string]any{"type": "boolean", "description": "Whether they are told of a version that isn't supported any more; unset, they are"},
			}),
			"count": object("Which software counts for a service; the rest is only listed", map[string]any{
				"categories": map[string]any{"type": "array", "uniqueItems": true, "items": map[string]any{"type": "string", "enum": categories},
					"description": "The categories that count; unset, " + strings.Join(defaultCounts, ", ")},
				"ignore": map[string]any{"type": "array", "maxItems": maxIgnore, "uniqueItems": true, "items": map[string]any{"type": "string", "pattern": softwareRE.String()},
					"description": "Software that doesn't count, by its short name, such as openssl"},
			}),
		}),
	}
}
