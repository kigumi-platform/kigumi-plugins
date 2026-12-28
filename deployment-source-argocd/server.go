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

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/authz"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/buildinfo"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/catalog"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/controller"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/events"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/health"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/logs"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/metrics"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/permissions"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/route"
)

// defaultPluginName is the plugin's name unless core configures another
// (KIGUMI_PLUGIN_NAME).
const defaultPluginName = "deployment-source-argocd"

const (
	maxBodyBytes   = 1 << 20
	capability     = "deployment-source.v1"
	permHistory    = permissions.DeploymentSourceHistoryRead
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
	status       *catalog.StatusReporter

	m struct {
		reg      *metrics.Registry
		up       *prometheus.GaugeVec
		apps     *prometheus.GaugeVec
		watching *prometheus.GaugeVec
		synced   *prometheus.GaugeVec
		entities *prometheus.GaugeVec
	}
}

func newServer(token string) *server {
	s := &server{name: defaultPluginName, token: sha256.Sum256([]byte(token)), coreToken: token,
		client: &http.Client{Timeout: 2 * catalogTimeout, Transport: logs.Transport(nil)}, now: time.Now}
	s.index.reset()
	// Only its config gates traffic; the other conditions are for admins.
	s.health.ReadyWhen(health.Configured)
	s.health.SetSeverity(condApplications, health.SeverityWarning)
	s.health.SetSeverity(condWatching, health.SeverityWarning)
	r := metrics.New(defaultPluginName)
	s.m.reg = r
	s.m.up = r.Gauge("server_up", "Whether the Argo CD answers, 1 or 0.", "server")
	s.m.apps = r.Gauge("applications", "Applications read from the Argo CD.", "server")
	s.m.watching = r.Gauge("server_watching", "Whether changes are heard from the Argo CD as they happen, 1 or 0.", "server")
	s.m.synced = r.Gauge("last_sync_timestamp_seconds", "When the applications were last checked to be all there and as in the Argo CD.", "server")
	s.m.entities = r.Gauge("entities", "Entities the rules select, by how finding their application went.", "result")
	s.mux = http.NewServeMux()
	s.mux.HandleFunc("GET /_kigumi/manifest", s.handleManifest)
	s.mux.HandleFunc("GET /_kigumi/health", s.handleHealth)
	s.mux.Handle("GET /_kigumi/metrics", r.Handler())
	s.mux.HandleFunc("PUT /_kigumi/config", health.TakeConfig(s.handleConfig))
	s.mux.HandleFunc("GET /_kigumi/cap/"+capability+"/deployments", s.handleDeployments)
	s.mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		writeError(w, http.StatusNotFound, "not_found", "no such endpoint")
	})
	return s
}

func (s *server) catalog() *catalog.Client {
	return &catalog.Client{Core: s.core, Token: s.coreToken, HTTP: s.client}
}

// permissions is made at the first request, when core's address is known.
func (s *server) permissions() *authz.Client {
	s.authzOnce.Do(func() { s.authz = &authz.Client{Core: s.core, Token: s.coreToken} })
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
		srv.now, srv.changed, srv.loaded = s.now, s.appChanged, s.serverLoaded
	}
	old := s.settings.Swap(st)
	if old != nil {
		old.end()
		for _, id := range old.order {
			if st.servers[id] == nil {
				for _, g := range []*prometheus.GaugeVec{s.m.up, s.m.apps, s.m.watching, s.m.synced} {
					g.DeleteLabelValues(id)
				}
			}
		}
	}
	s.index.reset()
	for _, srv := range st.servers {
		if u := srv.client.base; strings.HasPrefix(u, "http://") {
			slog.Warn("the token is sent without TLS; use an https address unless the network between is trusted", "argocd", srv.id)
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

// handleHealth is ready once configured: an Argo CD that is away is for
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
		"description": "Deployments from Argo CD: what each entity's Application has live, its health, whether it is in sync, and its history",
		"title":       "Argo CD",
		"provides":    []string{capability},
		"requires":    []string{"catalog.v1"},
		"optional":    []string{"permission.v1"},
		"whenDown":    map[string]string{"catalog.v1": "refuse", "permission.v1": "refuse"},
		// What it may make the provider do when it calls for a person; core
		// withholds the contracts' other permissions.
		"delegation": map[string][]string{"catalog.v1": {permissions.CatalogEntityRead}},
		"events": map[string]any{
			"subscribes": []string{catalog.EntityChanged},
			"provides":   []string{deploymentChanged}, // deployment-source.v1's own, for the tabs
		},
		"configSchema": configSchema(),
	}
}
