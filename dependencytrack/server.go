package main

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/authz"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/buildinfo"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/catalog"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/events"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/facts"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/findings"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/health"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/logs"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/metrics"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/permissions"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/route"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/running"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/toolprojects"
)

// defaultPluginName is the plugin's name unless core configures another
// (KIGUMI_PLUGIN_NAME).
const defaultPluginName = "dependencytrack"

const (
	maxBodyBytes   = 1 << 20
	catalogTimeout = 5 * time.Second
)

type server struct {
	health   health.Conditions // its answer to GET /_kigumi/health
	name     string            // the configured plugin name
	token    [sha256.Size]byte // sha256 of the bearer token, compared in constant time
	mux      *http.ServeMux
	settings atomic.Pointer[settings] // nil until configured
	projects *toolprojects.Projects[snapshot]

	// core is core's local URL; coreToken our token.
	core      string
	coreToken string
	client    *http.Client
	authz     *authz.Client // permissions() makes it
	authzOnce sync.Once
	now       func() time.Time
	ran       sync.Map // what each entity ran when that was last known: ref to *running.Found
}

// permRead is the plugin's own permission.
func (s *server) permRead() string { return s.name + ".project.read" }

// timing is how often projects are read. Tests change it.
var timing = toolprojects.Timing{ReadEvery: time.Hour}

func newServer(name, token string) *server {
	s := &server{name: name, token: sha256.Sum256([]byte(token)), coreToken: token,
		client: &http.Client{Timeout: 2 * catalogTimeout, Transport: logs.Transport(nil)}, now: time.Now}
	// Only its config gates traffic; the other conditions are for admins.
	s.health.ReadyWhen(health.Configured)
	r := metrics.New(defaultPluginName)
	s.projects = toolprojects.New(toolprojects.Options[snapshot]{Plugin: name, Tool: tool, Catalog: s.catalog, Health: &s.health, Metrics: r,
		Hook: hook, Events: s.changed, About: "license and policy violations", Now: func() time.Time { return s.now() }, Timing: timing,
		Instances: true, ByEntity: true, Also: also, Soon: s.soon, Subscribe: []string{running.DeploymentChanged}})
	s.mux = http.NewServeMux()
	s.mux.HandleFunc("GET /_kigumi/manifest", s.handleManifest)
	s.mux.HandleFunc("GET /_kigumi/health", s.handleHealth)
	s.mux.Handle("GET /_kigumi/metrics", r.Handler())
	s.mux.HandleFunc("PUT /_kigumi/config", health.TakeConfig(s.handleConfig))
	// Made for each request: core's address is known later.
	s.mux.HandleFunc("POST /_kigumi/cap/"+findings.Capability+"/", func(w http.ResponseWriter, r *http.Request) {
		mux := http.NewServeMux()
		(&findings.Source{Authz: s.permissions(), Catalog: s.catalog(), Images: s.readImages, Entities: s.readFindings, Webhook: s.projects.Webhook}).Routes(mux)
		mux.ServeHTTP(w, r)
	})
	(&facts.Source{Facts: offeredFacts, Read: s.readFacts}).Routes(s.mux)
	s.mux.HandleFunc("GET /_kigumi/cap/"+uiCapability+"/extensions", s.handleExtensions)
	s.mux.HandleFunc("GET /_kigumi/cap/"+uiCapability+"/presence", s.handlePresence)
	s.mux.HandleFunc("/", s.serveUI)
	return s
}

// connect makes what talks to core, before a config starts what uses it.
func (s *server) connect(core string) {
	s.core = core
	s.projects.Connect(core, s.coreToken)
}

// changed are the contracts' events that tell that what is known of refs
// changed.
func (s *server) changed(refs []string) (out []events.Event) {
	st := s.settings.Load()
	if st == nil {
		return nil
	}
	if st.findings {
		for _, ref := range refs {
			out = append(out, events.Event{Type: findings.Changed, Subject: ref})
		}
	}
	if st.policies {
		out = append(out, facts.ChangedEvents(slices.DeleteFunc(slices.Clone(refs), func(ref string) bool { return !toolprojects.IsRef(ref) }))...)
	}
	return out
}

func (s *server) catalog() *catalog.Client {
	return &catalog.Client{Core: s.core, Token: s.coreToken, HTTP: s.client}
}

// permissions is made at the first request, when core's address is known.
func (s *server) permissions() *authz.Client {
	s.authzOnce.Do(func() { s.authz = &authz.Client{Core: s.core, Token: s.coreToken, Required: true} })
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

// applyConfig checks raw, starts reading its servers and makes the plugin
// ready.
func (s *server) applyConfig(raw []byte) error {
	st, err := parseConfig(raw)
	if err != nil {
		return fmt.Errorf("invalid config: %w", err)
	}
	for id, v := range st.servers {
		if strings.HasPrefix(v.api.Base, "http://") {
			slog.Warn("the API key is sent without TLS; use an https address unless the network between is trusted", "server", id)
		}
	}
	st.config.Read = func(ctx context.Context, id, project string, refs []string) (*snapshot, error) {
		return s.read(ctx, st, id, project, refs)
	}
	s.settings.Store(st)
	s.projects.Configure(st.config)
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

// handleHealth is ready once configured: a Dependency-Track that is away is for
// admins to see, as the others still answer.
func (s *server) handleHealth(w http.ResponseWriter, r *http.Request) {
	s.health.SetConfigured(s.settings.Load() != nil)
	s.health.Write(w)
}

func (s *server) handleManifest(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.manifest())
}

// manifest is the plugin manifest core fetches from /_kigumi/manifest.
func (s *server) manifest() map[string]any {
	return map[string]any{
		"apiVersion":  "kigumi/v1",
		"telemetry":   map[string]any{"metrics": map[string]any{"prefix": metrics.Prefix(defaultPluginName)}},
		"name":        s.name,
		"version":     buildinfo.Version(),
		"title":       tool.Name,
		"description": "License and policy violations from OWASP Dependency-Track, of the version of each service that runs, and its vulnerabilities for the security plugin",
		"provides":    []string{uiCapability, facts.Capability, findings.Capability},
		"requires":    []string{"catalog.v1", "permission.v1"},
		"optional":    []string{running.Deployments, running.Registry},
		"whenDown":    map[string]string{"catalog.v1": "refuse", "permission.v1": "refuse", running.Deployments: "stale", running.Registry: "stale"},
		"mount":       "/" + s.name,
		"public":      []string{"/assets/"}, // the tab's module, which the catalog loads without a session
		"api":         map[string]any{"openapi": "/openapi.yml"},
		"permissions": []map[string]any{
			{"name": s.permRead(), "resource": "catalog-entity", "description": "See which components of an entity break a license or other policy, and how many vulnerabilities it has, not which"},
		},
		// What it may make the catalog do when it reads for a person.
		"delegation": map[string][]string{"catalog.v1": {permissions.CatalogEntityRead}, running.Deployments: {}, running.Registry: {}},
		"events": map[string]any{
			"publishes":  []map[string]any{toolprojects.Event(s.name, tool)},
			"subscribes": []string{catalog.EntityChanged, toolprojects.Changed(s.name), running.DeploymentChanged},
			"provides":   []string{facts.Changed, findings.Changed}, // the contracts' own
		},
		"configSchema": configSchema(),
	}
}
