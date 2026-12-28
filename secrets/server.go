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
	"strings"
	"sync/atomic"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/audit"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/authz"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/buildinfo"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/catalog"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/core"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/events"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/health"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/logs"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/metrics"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/permissions"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/picker"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/route"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/secretstore"
	records "kigumi.sadman.xyz/kigumi-plugins/sdk/go/store"
)

// defaultPluginName is the plugin's name unless core configures another
// (KIGUMI_PLUGIN_NAME).
const defaultPluginName = "secrets"

const (
	capability          = "secrets.v1"
	validatorCapability = "entity-validator.v1"
	maxBodyBytes        = 1 << 20
	coreTimeout         = 15 * time.Second
	indexTTL            = time.Minute
	secretChanged       = "secrets.secret.changed.v1"
)

type config struct {
	missingIsError bool
	expiryWarning  time.Duration
	checkInterval  time.Duration
}

type server struct {
	health   health.Conditions // its answer to GET /_kigumi/health
	name     string            // the configured plugin name
	core     string
	token    string
	sum      [sha256.Size]byte // of the token, compared in constant time
	http     *http.Client
	mux      *http.ServeMux
	metrics  *secretsMetrics
	catalog  *catalog.Client
	authz    *authz.Client
	audit    *audit.Recorder
	events   *events.Publisher
	status   *catalog.StatusReporter
	index    *catalog.Cache[*index]
	last     atomic.Pointer[index] // the last one read, for what a change concerns
	backends *backends
	db       *records.DB
	seen     *seen
	cfg      atomic.Pointer[config]
	now      func() time.Time
	watched  watched
}

func newServer(token, coreURL string, db *records.DB) *server {
	client := &http.Client{Timeout: coreTimeout, Transport: logs.Transport(nil)}
	s := &server{name: defaultPluginName, core: coreURL, token: token, sum: sha256.Sum256([]byte(token)), http: client, metrics: newMetrics(), db: db, seen: &seen{db}, now: time.Now,
		catalog: &catalog.Client{Core: coreURL, Token: token, HTTP: client},
		authz:   &authz.Client{Core: coreURL, Token: token, HTTP: client},
		audit:   audit.New(coreURL, token), events: events.NewPublisher(coreURL, token), status: catalog.NewStatusReporter(coreURL, token)}
	now := func() time.Time { return s.now() }
	s.cfg.Store(&config{expiryWarning: defaultExpiryDays * 24 * time.Hour, checkInterval: defaultInterval})
	s.index = &catalog.Cache[*index]{What: "SecretStores and what uses them", TTL: indexTTL, Now: now, Fetch: func(ctx context.Context) (*index, bool, error) {
		x, complete, err := s.fetchIndex(ctx)
		if err == nil {
			s.last.Store(x)
		}
		return x, complete, err
	}}
	s.backends = &backends{calls: s.calls, now: now, metrics: s.metrics, health: map[string]*healthSeen{}, known: map[string]known{}}
	// Only its config gates traffic: the catalog and the backends are
	// answered for by each request.
	s.health.ReadyWhen(health.Configured)
	s.mux = http.NewServeMux()
	s.mux.HandleFunc("GET /_kigumi/manifest", func(w http.ResponseWriter, r *http.Request) { writeJSON(w, http.StatusOK, s.manifest()) })
	s.mux.HandleFunc("GET /_kigumi/health", s.handleHealth)
	s.mux.Handle("GET /_kigumi/metrics", s.metrics.reg.Handler())
	s.mux.HandleFunc("PUT /_kigumi/config", health.TakeConfig(s.handleConfig))
	s.mux.HandleFunc("GET /_kigumi/cap/secrets.v1/stores", s.listStores)
	s.mux.HandleFunc("GET /_kigumi/cap/secrets.v1/secrets", s.listSecrets)
	s.mux.HandleFunc("GET /_kigumi/cap/secrets.v1/entity-secrets", s.entitySecrets)
	s.mux.HandleFunc("GET /_kigumi/cap/secrets.v1/locations", s.locations)
	s.mux.HandleFunc("GET /_kigumi/cap/entity-validator.v1/kinds", s.validatedKinds)
	s.mux.HandleFunc("POST /_kigumi/cap/entity-validator.v1/validate", s.validate)
	s.mux.HandleFunc("GET /_kigumi/cap/"+entityUICapability+"/extensions", s.extensions)
	s.mux.HandleFunc("GET /_kigumi/cap/"+entityUICapability+"/presence", s.presence)
	const pickers = "/_kigumi/cap/" + picker.Capability + "/pickers"
	s.mux.HandleFunc("GET "+pickers, s.listPickers)
	s.mux.HandleFunc("GET "+pickers+"/{id}", s.suggest)
	s.mux.HandleFunc("GET "+pickers+"/{id}/values", s.lookupValues)
	s.mux.HandleFunc("/_kigumi/", func(w http.ResponseWriter, r *http.Request) {
		writeError(w, http.StatusNotFound, "not_found", "no such endpoint")
	})
	s.mux.HandleFunc("/", s.serveUI)
	return s
}

func (s *server) calls() *core.Client { return &core.Client{URL: s.core, Token: s.token, HTTP: s.http} }

// ServeHTTP checks the bearer token on every request before routing.
func (s *server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !s.tokenOK(r) {
		w.Header().Set("WWW-Authenticate", "Bearer")
		writeError(w, http.StatusUnauthorized, "unauthorized", "missing or invalid plugin token")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	route.Named(s.mux).ServeHTTP(w, r)
}

func (s *server) tokenOK(r *http.Request) bool {
	h := r.Header.Get("Authorization")
	const prefix = "Bearer "
	if len(h) <= len(prefix) || !strings.EqualFold(h[:len(prefix)], prefix) {
		return false
	}
	got := sha256.Sum256([]byte(h[len(prefix):]))
	return subtle.ConstantTimeCompare(got[:], s.sum[:]) == 1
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

const (
	defaultExpiryDays = 14
	defaultInterval   = 10 * time.Minute
	minInterval       = time.Minute
	maxInterval       = 24 * time.Hour
)

func parseConfig(raw []byte) (*config, error) {
	in := struct {
		MissingSecrets    string `json:"missingSecrets"`
		ExpiryWarningDays int    `json:"expiryWarningDays"`
		CheckInterval     string `json:"checkInterval"`
	}{"warning", defaultExpiryDays, defaultInterval.String()}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		return nil, fmt.Errorf("invalid config: %w", err)
	}
	if dec.More() {
		return nil, errors.New("invalid config: trailing data")
	}
	if in.MissingSecrets != "warning" && in.MissingSecrets != "error" {
		return nil, errors.New("invalid config: missingSecrets: want warning or error")
	}
	if in.ExpiryWarningDays < 1 || in.ExpiryWarningDays > 365 {
		return nil, errors.New("invalid config: expiryWarningDays: want 1 to 365")
	}
	d, err := time.ParseDuration(in.CheckInterval)
	if err != nil || d < minInterval || d > maxInterval {
		return nil, errors.New("invalid config: checkInterval: want 1m to 24h, such as 10m")
	}
	return &config{in.MissingSecrets == "error", time.Duration(in.ExpiryWarningDays) * 24 * time.Hour, d}, nil
}

func (s *server) applyConfig(raw []byte) error {
	c, err := parseConfig(raw)
	if err != nil {
		return err
	}
	s.cfg.Store(c)
	// Core sends the config again when plugins changed: ask anew who
	// connects backends, and who decides.
	s.backends.reset()
	s.authz.Reset()
	return nil
}

func (s *server) handleHealth(w http.ResponseWriter, r *http.Request) {
	s.health.SetConfigured(s.cfg.Load() != nil)
	s.db.SetCondition(&s.health)
	s.health.Write(w)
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
	slog.Info("configured")
	w.WriteHeader(http.StatusNoContent)
}

// manifest is the plugin manifest core fetches from /_kigumi/manifest.
func (s *server) manifest() map[string]any {
	return map[string]any{
		"apiVersion":  "kigumi/v1",
		"database":    true,
		"telemetry":   map[string]any{"metrics": map[string]any{"prefix": metrics.Prefix(defaultPluginName)}},
		"name":        s.name,
		"version":     buildinfo.Version(),
		"title":       "Secrets",
		"description": "Shows which secrets teams have, how they are and what uses them, never their values",
		"provides":    []string{capability, validatorCapability, entityUICapability, picker.Capability},
		"mount":       defaultPrefix,
		"public":      []string{"/assets/"}, // the tabs' module, which the catalog loads without a session
		"api":         map[string]any{"openapi": "/openapi.yml"},
		"ui":          map[string]any{"entry": "/", "nav": map[string]any{"label": "Secrets", "icon": "lock", "order": 45}},
		"requires":    []string{"catalog.v1"},
		"optional":    []string{secretstore.Capability, "permission.v1", "notify.v1", "entity-status.v1"},
		"whenDown": map[string]string{"catalog.v1": "refuse", "permission.v1": "refuse", secretstore.Capability: "hide",
			"notify.v1": "hide", "entity-status.v1": "hide"},
		// What it may make the provider do when it calls for a person; core
		// withholds the contracts' other permissions.
		"delegation":    map[string][]string{"catalog.v1": {permissions.CatalogEntityRead}},
		"events":        map[string]any{"subscribes": []string{catalog.EntityChanged}, "provides": []string{secretChanged}},
		"notifications": topics,
		"runtime":       map[string]any{"localFs": true},
		"configSchema": map[string]any{
			"type":                 "object",
			"additionalProperties": false,
			"properties": map[string]any{
				"missingSecrets": map[string]any{"type": "string", "enum": []string{"warning", "error"}, "default": "warning",
					"description": "What a pull request gets for a secret that isn't in its store yet: a warning, or an error that fails the check"},
				"expiryWarningDays": map[string]any{"type": "integer", "minimum": 1, "maximum": 365, "default": defaultExpiryDays,
					"description": "How many days before a secret expires it is shown as expiring and its store's owner is told"},
				"checkInterval": map[string]any{"type": "string", "default": defaultInterval.String(),
					"description": "How often the secrets that entities name are checked, 1m to 24h; a change in the catalog is checked at once"},
			},
		},
	}
}
