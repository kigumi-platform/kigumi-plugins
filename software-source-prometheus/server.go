package main

import (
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
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/software"
)

// defaultPluginName is the plugin's name unless core configures another
// (KIGUMI_PLUGIN_NAME).
const defaultPluginName = "software-source-prometheus"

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
	status       *catalog.StatusReporter

	m struct {
		reg      *metrics.Registry
		up       *prometheus.GaugeVec
		series   *prometheus.GaugeVec
		read     *prometheus.GaugeVec
		entities *prometheus.GaugeVec
	}
}

func newServer(token string) *server {
	s := &server{name: defaultPluginName, token: sha256.Sum256([]byte(token)), coreToken: token,
		client: &http.Client{Timeout: 2 * catalogTimeout, Transport: logs.Transport(nil)}, now: time.Now}
	s.index.reset()
	// Only its config gates traffic; the other conditions are for admins.
	s.health.ReadyWhen(health.Configured)
	s.health.SetSeverity(condQueries, health.SeverityWarning)
	s.health.SetSeverity(condWatching, health.SeverityWarning)
	r := metrics.New(defaultPluginName)
	s.m.reg = r
	s.m.up = r.Gauge("server_up", "Whether the Prometheus answers, 1 or 0.", "server")
	s.m.series = r.Gauge("series", "Series with a version that the Prometheus has, by software.", "server", "software")
	s.m.read = r.Gauge("last_read_timestamp_seconds", "When all of the Prometheus' versions were last read.", "server")
	s.m.entities = r.Gauge("entities", "Entities the rules select, by how finding their metrics went.", "result")
	s.mux = http.NewServeMux()
	s.mux.HandleFunc("GET /_kigumi/manifest", s.handleManifest)
	s.mux.HandleFunc("GET /_kigumi/health", s.handleHealth)
	s.mux.Handle("GET /_kigumi/metrics", r.Handler())
	s.mux.HandleFunc("PUT /_kigumi/config", health.TakeConfig(s.handleConfig))
	s.mux.HandleFunc("POST /_kigumi/cap/"+software.Capability+"/software/query", func(w http.ResponseWriter, r *http.Request) {
		s.source().ServeHTTP(w, r)
	})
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

// source serves the contract, which checks the caller's permission.
func (s *server) source() http.Handler {
	mux := http.NewServeMux()
	(&software.Source{Authz: s.permissions(), Catalog: s.catalog(), Entities: s.software}).Routes(mux)
	return mux
}

// software tells which versions the entities run. One that no rule selects
// is in neither list.
func (s *server) software(ctx context.Context, refs []string) (*software.Answer, error) {
	st := s.settings.Load()
	if st == nil {
		return nil, errors.New("not configured yet")
	}
	out := &software.Answer{}
	for _, ref := range refs {
		full, err := s.catalog().ReadAsPlugin(ctx, ref)
		if isGone(err) {
			s.index.hadNone(ref) // the plugin may not read it
			continue
		}
		if err != nil {
			return nil, err
		}
		r, err := s.ruleFor(ctx, st, full)
		if err != nil {
			return nil, err
		}
		if r == nil {
			s.index.hadNone(ref)
			continue
		}
		e, err := entityOf(full)
		if err != nil {
			return nil, err
		}
		t, why := s.target(st, r, e)
		if t == nil {
			s.index.hadNone(ref)
			out.Failures = append(out.Failures, software.Failure{Entity: ref, Reason: software.NoSoftware, Message: why})
			continue
		}
		parts, at, f := t.parts(s.now())
		switch {
		case f != nil:
			if f.Reason == software.Pending {
				s.index.mu.Lock()
				s.index.pending[ref] = true
				s.index.mu.Unlock()
			}
			f.Entity = ref
			out.Failures = append(out.Failures, *f)
		case len(parts) == 0:
			s.index.hadNone(ref)
			out.Failures = append(out.Failures, software.Failure{Entity: ref, Reason: software.NoSoftware, Message: t.server.title + " has no version for it."})
		default:
			out.Items = append(out.Items, software.Contents{Entity: ref, Software: parts, Method: software.Metrics, Tool: t.server.title, ObservedAt: at})
		}
	}
	return out, nil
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
		srv.now, srv.changed = s.now, s.serverRead
	}
	old := s.settings.Swap(st)
	if old != nil {
		old.end()
		for _, id := range old.order {
			if st.servers[id] == nil {
				for _, g := range []*prometheus.GaugeVec{s.m.up, s.m.series, s.m.read} {
					g.DeletePartialMatch(prometheus.Labels{"server": id})
				}
			}
		}
	}
	s.index.reset()
	for _, srv := range st.servers {
		if u := srv.client.base; strings.HasPrefix(u, "http://") && srv.client.token != "" {
			slog.Warn("the token is sent without TLS; use an https address unless the network between is trusted", "prometheus", srv.id)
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

// handleHealth is ready once configured: a Prometheus that is away is for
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
		"description": "Which versions of databases, clusters and other software run, as their Prometheus metrics tell",
		"title":       "Prometheus",
		"provides":    []string{software.Capability},
		"requires":    []string{"catalog.v1"},
		"optional":    []string{"permission.v1"},
		"whenDown":    map[string]string{"catalog.v1": "refuse", "permission.v1": "refuse"},
		// What it may make the provider do when it calls for a person; core
		// withholds the contracts' other permissions.
		"delegation": map[string][]string{"catalog.v1": {permissions.CatalogEntityRead}},
		"events": map[string]any{
			"subscribes": []string{catalog.EntityChanged},
			"provides":   []string{software.Changed}, // software-source.v1's own
		},
		"configSchema": configSchema(),
	}
}
