package main

import (
	"bytes"
	"cmp"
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
	"strings"
	"sync"
	"sync/atomic"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/buildinfo"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/catalog"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/entitymatch"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/events"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/facts"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/health"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/logs"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/metrics"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/permissions"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/route"
	openapiroute "kigumi.sadman.xyz/kigumi-plugins/sdk/go/route/openapi"
)

// defaultPluginName is the plugin's name unless core configures another
// (KIGUMI_PLUGIN_NAME), which lets one binary run as several plugins.
const defaultPluginName = "deployments"

const (
	defaultPrefix = "/deployments"
	maxBodyBytes  = 1 << 20
	capability    = "catalog-entity-ui.v1"
	// tabID is the Deployments tab's id, so part of its address.
	tabID = "deployments"
)

// defaultTab is the entities with the Deployments tab unless config says:
// instances, with what is live there and went before, and the components
// and resources they are instances of, with a grid of their instances (or
// their own deployments, for one in a single environment).
func defaultTab() *entitymatch.Match {
	return &entitymatch.Match{Kinds: []string{"instance", "component", "resource"}}
}

// settings is what the current config makes.
type settings struct {
	tab      *entitymatch.Match  // the entities with the Deployments tab
	answers  [2]extensionsAnswer // the catalog-entity-ui.v1 answer, for a catalog without and with not
	withheld sync.Once           // logs that the tab is withheld from a catalog without not
}

// extensionsAnswer is an answer to the catalog's extensions call.
type extensionsAnswer struct {
	body     []byte
	etag     string
	withheld bool // the tab is left out: its match has not, which the catalog does not apply
}

// extensionsFor is the catalog-entity-ui.v1 answer: the Deployments tab on
// the entities tab selects, plain markup the page draws with its kit (kit
// mode), hidden when no deploy tool says anything of the entity
// (presence). withNot says the catalog applies not; one that does not gets
// no tab when tab has a not, which it would ignore.
func extensionsFor(tab *entitymatch.Match, withNot bool) extensionsAnswer {
	items := []any{}
	ans := extensionsAnswer{}
	if !withNot && len(tab.Not) > 0 {
		ans.withheld = true
	} else {
		items = append(items, map[string]any{
			"id":        tabID,
			"title":     "Deployments",
			"placement": "tab",
			"module":    "/assets/tab.js",
			"element":   "deployments-tab",
			"match":     tab,
			"kit":       true,
			"presence":  true,
			"badge":     statusBadgeID,
		})
	}
	ans.body = mustJSON(map[string]any{"items": items})
	sum := sha256.Sum256(ans.body)
	ans.etag = `"` + hex.EncodeToString(sum[:8]) + `"`
	return ans
}

// hasTab says the entityTab match m takes e as the catalog applies it, so
// that the tab the catalog shows and what this plugin answers on it agree:
// what only the catalog knows, such as within, is asked of it as the
// plugin (catalog.Client.Selects). One the catalog cannot answer takes
// nothing.
func (s *server) hasTab(ctx context.Context, m *entitymatch.Match, e *catalogEntity) bool {
	ok, err := s.catalog().Selects(ctx, *m, e.forMatch())
	if err != nil {
		slog.WarnContext(ctx, "cannot ask the catalog whether an entity has the tab", "entity", e.Kind+":"+e.Metadata.Name, "err", err)
	}
	return ok
}

func (s *server) catalog() *catalog.Client {
	return &catalog.Client{Core: s.core, Token: s.coreToken, HTTP: s.client}
}

// forMatch is e as an entity selector looks at it. Of spec it has the type
// and lifecycle only, so a match on fields sees nothing else.
func (e *catalogEntity) forMatch() entitymatch.Entity {
	m := entitymatch.Entity{
		APIVersion: e.APIVersion, Kind: e.Kind, Namespace: e.Metadata.Namespace, Name: e.Metadata.Name,
		Type: e.Spec.Type, Lifecycle: e.Spec.Lifecycle, Tags: e.Metadata.Tags, Labels: e.Metadata.Labels, Annotations: e.Metadata.Annotations,
		Spec:     map[string]any{"type": e.Spec.Type, "lifecycle": e.Spec.Lifecycle},
		Metadata: map[string]any{"name": e.Metadata.Name, "namespace": e.Metadata.Namespace, "title": e.Metadata.Title},
	}
	for _, r := range e.Relations {
		m.Relations = append(m.Relations, entitymatch.Relation{Type: r.Type, Target: r.TargetRef})
	}
	return m
}

func mustJSON(v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return b
}

type server struct {
	health   health.Conditions // its answer to GET /_kigumi/health
	name     string            // the configured plugin name
	token    [sha256.Size]byte // sha256 of the bearer token, compared in constant time
	mux      *http.ServeMux
	settings atomic.Pointer[settings] // nil until configured

	// core is core's local URL for catalog.v1 calls; coreToken our token.
	core      string
	coreToken string
	client    *http.Client

	// facts is what facts.go reads for scorecards; events tells them of
	// changes.
	facts  *facts.PerEntity
	places memo[*place]
	tierOf memo[string]
	events *events.Publisher
}

func newServer(token string) *server {
	s := &server{name: defaultPluginName, token: sha256.Sum256([]byte(token)), coreToken: token, client: &http.Client{Timeout: catalogTimeout, Transport: logs.Transport(nil)}}
	s.mux = http.NewServeMux()
	s.mux.HandleFunc("GET /_kigumi/manifest", s.handleManifest)
	s.mux.HandleFunc("GET /_kigumi/health", s.handleHealth)
	s.mux.Handle("GET /_kigumi/metrics", metrics.Handler())
	s.mux.HandleFunc("PUT /_kigumi/config", health.TakeConfig(s.handleConfig))
	s.mux.HandleFunc("GET /_kigumi/cap/"+capability+"/extensions", s.handleExtensions)
	s.mux.HandleFunc("GET /_kigumi/cap/"+capability+"/presence", s.handlePresence)
	s.mux.HandleFunc("GET /_kigumi/cap/"+badgeCapability+"/badges", s.handleBadges)
	s.initFacts()
	s.mux.HandleFunc("/_kigumi/", func(w http.ResponseWriter, r *http.Request) {
		writeError(w, http.StatusNotFound, "not_found", "no such endpoint")
	})
	s.mux.HandleFunc("/", s.serveUI)
	return s
}

// ServeHTTP checks the bearer token on every request before routing.
func (s *server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !s.tokenOK(r) {
		w.Header().Set("WWW-Authenticate", "Bearer")
		writeError(w, http.StatusUnauthorized, "unauthorized", "missing or invalid plugin token")
		return
	}
	route.Hand(s.mux, apiRoutes, mountPrefix).ServeHTTP(w, r)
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
		EntityTab *struct {
			Match *entitymatch.Match `json:"match"`
		} `json:"entityTab"`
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
	st := &settings{tab: defaultTab()}
	if in.EntityTab != nil {
		if in.EntityTab.Match == nil {
			return errors.New("invalid config: entityTab: a match is required")
		}
		if err := cmp.Or(in.EntityTab.Match.Check(), in.EntityTab.Match.CheckKindRefs()); err != nil {
			return fmt.Errorf("invalid config: entityTab.match.%w", err)
		}
		st.tab = in.EntityTab.Match
	}
	for i, withNot := range []bool{false, true} {
		st.answers[i] = extensionsFor(st.tab, withNot)
	}
	s.settings.Store(st)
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

func (s *server) handleHealth(w http.ResponseWriter, r *http.Request) {
	s.health.SetConfigured(s.settings.Load() != nil)
	s.health.Write(w)
}

// handleExtensions answers with no extensions until the plugin is configured.
func (s *server) handleExtensions(w http.ResponseWriter, r *http.Request) {
	st := s.settings.Load()
	if st == nil {
		writeJSON(w, http.StatusOK, map[string]any{"items": []any{}})
		return
	}
	ans := st.answers[0]
	if entitymatch.Supports(r, "not") {
		ans = st.answers[1]
	}
	if ans.withheld {
		st.withheld.Do(func() {
			slog.WarnContext(r.Context(), "Deployments tab left out: entityTab.match has not, which the catalog does not apply; upgrade the catalog")
		})
	}
	h := w.Header()
	h.Set("Vary", entitymatch.Header)
	h.Set("ETag", ans.etag)
	if r.Header.Get("If-None-Match") == ans.etag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	h.Set("Content-Type", "application/json")
	w.Write(ans.body)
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
		"version":     buildinfo.Version(),
		"description": "A Deployments tab on catalog instances, with what each deploy tool says is live there and went before, and a grid of the instances on the components and resources they are instances of",
		"title":       "Deployments",
		"provides":    []string{capability, badgeCapability, facts.Capability},
		"badges":      []map[string]string{{"id": statusBadgeID, "scope": "entity", "title": "Deploying, failed or degraded"}},
		"requires":    []string{"catalog.v1"},
		"optional":    []string{sourceCapability},
		"whenDown":    map[string]string{"catalog.v1": "refuse", "deployment-source.v1": "hide"},
		// What it may make the provider do when it calls for a person; core
		// withholds the contracts' other permissions.
		"delegation": map[string][]string{"catalog.v1": {permissions.CatalogEntityRead}, sourceCapability: {permissions.DeploymentSourceHistoryRead}},
		"events":     map[string]any{"subscribes": []string{deploymentChanged, catalog.EntityChanged}, "provides": []string{facts.Changed}},
		"mount":      defaultPrefix,
		"public":     []string{"/assets/"}, // the tab's module, which the catalog loads without a session
		"api":        map[string]any{"openapi": "/openapi.yml"},
		"configSchema": map[string]any{
			"type":                 "object",
			"additionalProperties": false,
			"properties": map[string]any{
				"entityTab": map[string]any{
					"description":          "The Deployments tab on catalog entity pages; unset, instances, components and resources",
					"type":                 "object",
					"additionalProperties": false,
					"required":             []string{"match"},
					"properties": map[string]any{
						"match": entitymatch.Schema("The entities that get the Deployments tab, such as instances and components"),
					},
				},
			},
		},
	}
}

// apiRoutes names the API's requests for core's metrics, by the API
// document's paths.
var apiRoutes = openapiroute.MustPaths(openapiDoc)
