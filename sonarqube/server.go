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
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/audit"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/authz"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/buildinfo"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/catalog"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/controller"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/events"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/facts"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/findings"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/health"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/logs"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/metrics"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/permissions"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/route"
)

// defaultPluginName is the plugin's name unless core configures another
// (KIGUMI_PLUGIN_NAME).
const defaultPluginName = "sonarqube"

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

	// core is core's local URL; coreToken our token.
	core      string
	coreToken string
	client    *http.Client
	authz     *authz.Client // permissions() makes it
	authzOnce sync.Once
	index     index
	now       func() time.Time

	// Set by watch, nil until then.
	entities     *controller.Controller
	catalogWatch *catalog.Watcher
	events       *events.Publisher
	projectWatch *events.Informer
	status       *catalog.StatusReporter
	audit        *audit.Recorder
	refused      refusals
	// asked is set once another plugin asked for the findings, and so shows
	// them.
	asked atomic.Bool

	m struct {
		reg      *metrics.Registry
		up       *prometheus.GaugeVec
		projects *prometheus.GaugeVec
		read     *prometheus.GaugeVec
		expires  *prometheus.GaugeVec
		entities *prometheus.GaugeVec
		webhooks *prometheus.CounterVec
	}
}

// permRead is the plugin's own permission, and projectChanged its event.
func (s *server) permRead() string       { return s.name + ".project.read" }
func (s *server) projectChanged() string { return s.name + ".project.changed.v1" }

func newServer(token string) *server {
	s := &server{name: defaultPluginName, token: sha256.Sum256([]byte(token)), coreToken: token,
		client: &http.Client{Timeout: 2 * catalogTimeout, Transport: logs.Transport(nil)}, now: time.Now}
	s.index.reset()
	// Only its config gates traffic; the other conditions are for admins.
	s.health.ReadyWhen(health.Configured)
	s.health.SetSeverity(condToken, health.SeverityWarning)
	s.health.SetSeverity(condWatching, health.SeverityWarning)
	r := metrics.New(defaultPluginName)
	s.m.reg = r
	s.m.up = r.Gauge("server_up", "Whether the SonarQube answers, 1 or 0.", "server")
	s.m.projects = r.Gauge("projects", "Projects read from the SonarQube, of those that entities use.", "server")
	s.m.read = r.Gauge("last_read_timestamp_seconds", "When a project was last read from the SonarQube.", "server")
	s.m.expires = r.Gauge("token_expiry_timestamp_seconds", "When the token for the SonarQube expires. Left out when the SonarQube doesn't tell.", "server")
	s.m.entities = r.Gauge("entities", "Entities the rules select, by how finding their project went.", "result")
	s.m.webhooks = r.Counter("webhooks_total", "Webhooks received, by what became of them.", "server", "result")
	s.mux = http.NewServeMux()
	s.mux.HandleFunc("GET /_kigumi/manifest", s.handleManifest)
	s.mux.HandleFunc("GET /_kigumi/health", s.handleHealth)
	s.mux.Handle("GET /_kigumi/metrics", r.Handler())
	s.mux.HandleFunc("PUT /_kigumi/config", health.TakeConfig(s.handleConfig))
	// Made for each request: core's address is known later.
	s.mux.HandleFunc("POST /_kigumi/cap/"+findings.Capability+"/", func(w http.ResponseWriter, r *http.Request) {
		mux := http.NewServeMux()
		(&findings.Source{Authz: s.permissions(), Catalog: s.catalog(), Entities: s.readFindings, Webhook: s.handleHook}).Routes(mux)
		mux.ServeHTTP(w, r)
	})
	(&facts.Source{Facts: offeredFacts, Read: s.readFacts}).Routes(s.mux)
	s.mux.HandleFunc("GET /_kigumi/cap/"+uiCapability+"/extensions", s.handleExtensions)
	s.mux.HandleFunc("GET /_kigumi/cap/"+uiCapability+"/presence", s.handlePresence)
	s.mux.HandleFunc("/", s.serveUI)
	return s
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
// ready. The servers of the config before are read no more.
func (s *server) applyConfig(raw []byte) error {
	st, err := parseConfig(raw)
	if err != nil {
		return fmt.Errorf("invalid config: %w", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	st.stop = cancel
	for _, srv := range st.servers {
		srv.now, srv.read = s.now, s.projectRead
		srv.start()
	}
	old := s.settings.Swap(st)
	if old != nil {
		old.end()
		for _, id := range old.order {
			if st.servers[id] == nil {
				for _, g := range []*prometheus.GaugeVec{s.m.up, s.m.projects, s.m.read, s.m.expires} {
					g.DeleteLabelValues(id)
				}
			}
		}
	}
	s.index.reset()
	for _, srv := range st.servers {
		if u := srv.client.base; strings.HasPrefix(u, "http://") {
			slog.Warn("the token is sent without TLS; use an https address unless the network between is trusted", "sonarqube", srv.id)
		}
		st.stopped.Go(func() { srv.run(ctx) })
	}
	if s.entities != nil {
		s.entities.Enqueue(everything)
	}
	return nil
}

// end stops reading the servers and waits until none is.
func (st *settings) end() {
	st.stop()
	st.stopped.Wait()
}

// stop ends what the config started, as the plugin does.
func (s *server) stop() {
	if st := s.settings.Load(); st != nil {
		st.end()
	}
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

// handleHealth is ready once configured: a SonarQube that is away is for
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
		"title":       "SonarQube",
		"description": "Code quality from SonarQube, Server or Cloud: the quality gate, coverage and ratings of each entity's code, and its security problems",
		"provides":    []string{uiCapability, facts.Capability, findings.Capability},
		"requires":    []string{"catalog.v1", "permission.v1"},
		"whenDown":    map[string]string{"catalog.v1": "refuse", "permission.v1": "refuse"},
		"mount":       "/" + s.name,
		"public":      []string{"/assets/"}, // the tab's module, which the catalog loads without a session
		"api":         map[string]any{"openapi": "/openapi.yml"},
		"permissions": []map[string]any{
			{"name": s.permRead(), "resource": "catalog-entity", "description": "See an entity's code quality: its quality gate, test coverage, ratings and how many problems it has, not the problems themselves"},
		},
		// What it may make the catalog do when it reads for a person.
		"delegation": map[string][]string{"catalog.v1": {permissions.CatalogEntityRead}},
		"events": map[string]any{
			"publishes": []map[string]any{{"type": s.projectChanged(), "visibility": "plugins",
				"description": "A project in SonarQube was analyzed or changed; subject is the server's id and the project's key. The plugin's replicas tell each other"}},
			"subscribes": []string{catalog.EntityChanged, s.projectChanged()},
			"provides":   []string{facts.Changed, findings.Changed}, // the contracts' own
		},
		"configSchema": configSchema(),
	}
}
