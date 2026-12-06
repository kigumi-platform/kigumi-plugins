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
	"net/http"
	"strings"
	"sync/atomic"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/authz"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/catalog"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/events"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/health"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/logs"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/metrics"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/route"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/serviceaccount"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/workflowruns"
)

// defaultPluginName is the plugin's name unless core configures another
// (KIGUMI_PLUGIN_NAME).
const defaultPluginName = "deployment-source-workflows"

const (
	pluginVersion  = "0.1.0"
	maxBodyBytes   = 1 << 20
	capability     = "deployment-source.v1"
	engineCap      = "workflow.v1"
	permHistory    = "deployment.history.read"
	defaultTTL     = 5 * time.Minute
	maxTTL         = time.Hour
	catalogTimeout = 5 * time.Second
	engineTimeout  = 10 * time.Second
	workflowsTTL   = time.Minute
)

// settings is what the current config makes.
type settings struct {
	ttl time.Duration // how long an answer is kept for every user
}

type server struct {
	health   health.Conditions // its answer to GET /_kigumi/health
	name     string            // the configured plugin name
	token    [sha256.Size]byte // sha256 of the bearer token, compared in constant time
	mux      *http.ServeMux
	settings atomic.Pointer[settings] // nil until configured

	// core is core's local URL; coreToken our token.
	core      string
	coreToken string
	client    *http.Client
	// account is the service account kigumi.yml binds to the plugin, which
	// reads the engines' runs (README, "Permissions").
	account *serviceaccount.Source
	authz   *authz.Client
	// workflows are the catalog's Workflows whose runs are deployments.
	workflows catalog.Cache[[]deployWorkflow]
	answers   answerCache
	// runWatch and catalogWatch hear what drops answers (watch.go); nil
	// until watch starts them.
	runWatch     *events.Informer
	catalogWatch *catalog.Watcher
	// events publishes deployment-source.v1's own event; nil until watch.
	events *events.Publisher
	now    func() time.Time
}

func newServer(token string) *server {
	s := &server{name: defaultPluginName, token: sha256.Sum256([]byte(token)), coreToken: token,
		client: &http.Client{Timeout: engineTimeout, Transport: logs.Transport(nil)}, now: time.Now}
	// Only its config gates traffic; the other conditions are for admins.
	s.health.ReadyWhen(health.Configured)
	s.workflows = catalog.Cache[[]deployWorkflow]{What: "deploy workflows", TTL: workflowsTTL, Fetch: s.fetchWorkflows, Now: func() time.Time { return s.now() }}
	s.mux = http.NewServeMux()
	s.mux.HandleFunc("GET /_kigumi/manifest", s.handleManifest)
	s.mux.HandleFunc("GET /_kigumi/health", s.handleHealth)
	s.mux.Handle("GET /_kigumi/metrics", metrics.Handler())
	s.mux.HandleFunc("PUT /_kigumi/config", s.handleConfig)
	s.mux.HandleFunc("GET /_kigumi/cap/"+capability+"/deployments", s.handleDeployments)
	s.mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		writeError(w, http.StatusNotFound, "not_found", "no such endpoint")
	})
	return s
}

func (s *server) catalog() *catalog.Client {
	return &catalog.Client{Core: s.core, Token: s.coreToken, HTTP: s.client}
}

func (s *server) permissions() *authz.Client {
	if s.authz == nil {
		s.authz = &authz.Client{Core: s.core, Token: s.coreToken}
	}
	return s.authz
}

// ServeHTTP checks the bearer token on every request before routing.
func (s *server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !s.tokenOK(r) {
		w.Header().Set("WWW-Authenticate", "Bearer")
		writeError(w, http.StatusUnauthorized, "unauthorized", "missing or invalid plugin token")
		return
	}
	route.Named(s.mux).ServeHTTP(w, r)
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

// applyConfig checks raw and makes the server ready.
func (s *server) applyConfig(raw []byte) error {
	var in struct {
		CacheTTL *string `json:"cacheTTL"`
	}
	if t := bytes.TrimSpace(raw); len(t) == 0 || t[0] != '{' {
		return errors.New("invalid config: a JSON object is required")
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		return fmt.Errorf("invalid config: %w", err)
	}
	if dec.More() {
		return errors.New("invalid config: trailing data")
	}
	st := &settings{ttl: defaultTTL}
	if in.CacheTTL != nil {
		d, err := time.ParseDuration(*in.CacheTTL)
		if err != nil || d < 0 || d > maxTTL {
			return fmt.Errorf("invalid config: cacheTTL: a duration of 0s to %s, such as 5m", maxTTL)
		}
		st.ttl = d
	}
	s.settings.Store(st)
	s.answers.clear()
	return nil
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

// handleHealth is ready once configured; it says whether the bound service
// account can be had, which every answer needs, as a condition of its own.
func (s *server) handleHealth(w http.ResponseWriter, r *http.Request) {
	s.health.SetConfigured(s.settings.Load() != nil)
	s.health.Write(w)
}

// accountProblem notes on the health conditions whether the account could
// be had, so an operator sees why deployments are missing.
func (s *server) accountProblem(ctx context.Context, err error) {
	switch {
	case err == nil:
		s.health.Set("Account", true, "Bound", "")
	case errors.Is(err, serviceaccount.ErrNotBound):
		s.health.Set("Account", false, "NotBound", "bind a service account to this plugin in kigumi.yml (plugins[].serviceAccount) that may read the engines' runs")
	case errors.Is(err, serviceaccount.ErrNoAccount):
		s.health.Set("Account", false, "NotFound", "the bound service account is not in the catalog, or its owner is gone")
	default:
		s.health.Set("Account", false, "Unavailable", "core cannot give the bound service account's identity now")
	}
}

func (s *server) handleManifest(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.manifest())
}

// manifest is the plugin manifest core fetches from /_kigumi/manifest.
func (s *server) manifest() map[string]any {
	return map[string]any{
		"apiVersion":  "kigumi/v1",
		"telemetry":   map[string]any{"metrics": map[string]any{}}, // the SDK's shared metrics only
		"name":        s.name,
		"version":     pluginVersion,
		"description": "Deployments from workflow runs: the runs of the Workflows that say spec.deployment, from whichever workflow.v1 engine runs each",
		"title":       "Workflow deployments",
		"provides":    []string{capability},
		"requires":    []string{"catalog.v1"},
		"optional":    []string{engineCap, "permission.v1"},
		// What drops a kept answer: a run changed on any engine, an entity
		// in the catalog.
		"events": map[string]any{
			"subscribes": []string{workflowruns.RunChanged, catalog.EntityChanged},
			"provides":   []string{deploymentChanged}, // deployment-source.v1's own, for the tabs
		},
		"permissions": []map[string]string{
			{"name": permHistory, "description": "See an entity's deployments: what is live and went before, with versions, who and when, from every deploy tool (deployment-source.v1); not the runs' logs or other parameters", "resource": "catalog-entity"},
		},
		"configSchema": map[string]any{
			"type":                 "object",
			"additionalProperties": false,
			"properties": map[string]any{
				"cacheTTL": map[string]any{"type": "string", "minLength": 1, "description": "How long an answer about an entity is kept at most, for everyone who may see it, as a Go duration; a run or entity it was made of changing drops it sooner. Default 5m; at most 15s while changes cannot be heard; 0s keeps none"},
			},
		},
	}
}
