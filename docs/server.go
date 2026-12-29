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
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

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
const defaultPluginName = "docs"

const (
	defaultPrefix = "/docs"
	maxBodyBytes  = 1 << 20
	callTimeout   = 30 * time.Second

	extensionCapability = "catalog-entity-ui.v1"

	defaultRefresh = 5 * time.Minute
	minRefresh     = time.Second
)

var nameRE = regexp.MustCompile(`^[a-z0-9]([a-z0-9._-]{0,62}[a-z0-9])?$`)

// docKind is the kind of the entities whose pages this plugin shows.
const docKind = "Documentation"

// hasTab says the entityTab match m takes e as the catalog applies it, so
// that the tab the catalog shows and what this plugin answers on it agree:
// what only the catalog knows, such as within, is asked of it as the
// plugin (catalog.Client.Selects). One the catalog cannot answer takes
// nothing.
func (s *server) hasTab(ctx context.Context, m *entitymatch.Match, e *entity) bool {
	cat := &catalog.Client{Core: s.core, Token: s.coreToken, HTTP: s.client}
	ok, err := cat.Selects(ctx, *m, e.forMatch())
	if err != nil {
		slog.WarnContext(ctx, "cannot ask the catalog whether an entity has the tab", "entity", e.Kind+":"+e.Metadata.Name, "err", err)
	}
	return ok
}

// settings is what the current config makes.
type settings struct {
	featured []string            // namespaces whose docs are featured
	tab      *entitymatch.Match  // the entities with the tab; nil, none
	refresh  time.Duration       // how often the index looks for changed docs
	pagesMax int64               // what the sites kept rendered take in all
	answers  [2]extensionsAnswer // the catalog-entity-ui.v1 answer, for a catalog without and with not
	withheld sync.Once           // logs that the Docs tab is withheld from a catalog without not
}

// extensionsAnswer is an answer to the catalog's extensions call.
type extensionsAnswer struct {
	body     []byte
	etag     string
	withheld bool // the Docs tab is left out: its match has not, which the catalog does not apply
}

type server struct {
	metrics  *docsMetrics      // see metrics.go
	name     string            // the configured plugin name
	token    [sha256.Size]byte // sha256 of the bearer token, compared in constant time
	mux      *http.ServeMux
	settings atomic.Pointer[settings]

	// core is core's local URL for capability calls; coreToken our token.
	core      string
	coreToken string
	client    *http.Client

	provs    providerCache
	sites    siteCache
	index    searchIndex
	diagrams *diagramStore
	// health is what /_kigumi/health answers: Configured gates traffic,
	// SearchIndexed, which runIndex sets, is for admins.
	health health.Conditions
	// reindex has runIndex look at the docs at once (reindexSoon).
	reindex chan struct{}

	// facts is what facts.go counted for scorecards; events, nil without
	// core, tells them of changes.
	facts  atomic.Pointer[factState]
	events *events.Publisher
}

func newServer(token string) *server {
	s := &server{name: defaultPluginName, token: sha256.Sum256([]byte(token)), coreToken: token, client: &http.Client{Timeout: callTimeout, Transport: logs.Transport(nil)}}
	s.sites.entries = map[string]*siteEntry{}
	s.sites.fresh = treeFresh
	s.diagrams = newDiagramStore()
	s.health.ReadyWhen(health.Configured)
	s.reindex = make(chan struct{}, 1)
	s.mux = http.NewServeMux()
	s.mux.HandleFunc("GET /_kigumi/manifest", s.handleManifest)
	s.mux.HandleFunc("GET /_kigumi/health", s.handleHealth)
	s.initMetrics()
	s.mux.HandleFunc("PUT /_kigumi/config", health.TakeConfig(s.handleConfig))
	s.mux.HandleFunc("GET /_kigumi/cap/"+extensionCapability+"/extensions", s.handleExtensions)
	s.mux.HandleFunc("GET /_kigumi/cap/"+extensionCapability+"/presence", s.handlePresence)
	(&facts.Source{Facts: s.offeredFacts, Read: s.readFacts}).Routes(s.mux)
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
		Featured *struct {
			Namespaces []string `json:"namespaces"`
		} `json:"featured"`
		EntityTab *struct {
			Match *entitymatch.Match `json:"match"`
		} `json:"entityTab"`
		Index *struct {
			Refresh *string `json:"refresh"`
			MaxSize *string `json:"maxSize"`
		} `json:"index"`
		Pages *struct {
			MaxSize *string `json:"maxSize"`
		} `json:"pages"`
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
	st := &settings{refresh: defaultRefresh, pagesMax: defaultPagesMax}
	indexMax := int64(defaultIndexMax)
	if in.Index != nil && in.Index.MaxSize != nil {
		n, err := parseSize(*in.Index.MaxSize)
		if err != nil {
			return fmt.Errorf("invalid config: index.maxSize %w", err)
		}
		indexMax = n
	}
	if in.Pages != nil && in.Pages.MaxSize != nil {
		n, err := parseSize(*in.Pages.MaxSize)
		if err != nil {
			return fmt.Errorf("invalid config: pages.maxSize %w", err)
		}
		st.pagesMax = n
	}
	if in.Index != nil && in.Index.Refresh != nil {
		d, err := time.ParseDuration(*in.Index.Refresh)
		if err != nil || d < minRefresh {
			return fmt.Errorf("invalid config: index.refresh %q: want a Go duration of at least 1s, such as 5m", *in.Index.Refresh)
		}
		st.refresh = d
	}
	if in.Featured != nil {
		for i, ns := range in.Featured.Namespaces {
			if !nameRE.MatchString(ns) {
				return fmt.Errorf("invalid config: featured.namespaces[%d]: %q is not a namespace", i, ns)
			}
		}
		st.featured = append([]string{}, in.Featured.Namespaces...)
	}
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
	s.index.setMax(indexMax)
	s.sites.setMax(st.pagesMax)
	return nil
}

// sizeRE is a size as kigumi.yml has them: 256MB, 1GiB. Units are powers of
// 1024.
var sizeRE = regexp.MustCompile(`^([1-9][0-9]{0,5})([MG])i?B$`)

// parseSize reads a size of 1MB or more.
func parseSize(s string) (int64, error) {
	m := sizeRE.FindStringSubmatch(s)
	if m == nil {
		return 0, fmt.Errorf("%q: want a size of at least 1MB, such as 256MB or 1GB", s)
	}
	n, _ := strconv.ParseInt(m[1], 10, 64)
	if m[2] == "G" {
		return n << 30, nil
	}
	return n << 20, nil
}

// extensionsFor is the catalog-entity-ui.v1 answer, tabs drawn with the
// page's kit: Pages on every Documentation entity, with the doc's own pages,
// and Docs on the entities tab selects, with the docs that document them. An
// entity gets one of them. withNot says the catalog applies not, which
// leaves Documentation out of Docs. A catalog that does not gets Docs
// without Documentation in its kinds, or, when tab has no kinds, Docs on
// Documentation too, in place of Pages; and no Docs when tab has a not of
// the admin's, which it would ignore.
func extensionsFor(tab *entitymatch.Match, withNot bool) extensionsAnswer {
	docsTab := func(id, title string, m *entitymatch.Match) map[string]any {
		return map[string]any{
			"id":        id,
			"title":     title,
			"presence":  id == "docs",
			"placement": "tab",
			"module":    "/-/assets/tab.js",
			"element":   "docs-tab",
			"match":     m,
			"kit":       true,
		}
	}
	var docs *entitymatch.Match
	ans := extensionsAnswer{}
	if tab != nil {
		m := *tab
		m.Kinds = slices.DeleteFunc(slices.Clone(tab.Kinds), func(k string) bool { return strings.EqualFold(k, docKind) })
		switch {
		case len(tab.Kinds) > 0 && len(m.Kinds) == 0: // Documentation alone: Pages has it
		case !withNot && len(m.Not) > 0:
			ans.withheld = true
		case withNot && len(m.Kinds) == 0:
			m = m.Exclude(entitymatch.Match{Kinds: []string{docKind}})
			docs = &m
		default:
			docs = &m
		}
	}
	items := []any{}
	if withNot || docs == nil || len(docs.Kinds) > 0 {
		items = append(items, docsTab("pages", "Pages", &entitymatch.Match{Kinds: []string{docKind}}))
	}
	if docs != nil {
		items = append(items, docsTab("docs", "Docs", docs))
	}
	b, err := json.Marshal(map[string]any{"items": items})
	if err != nil {
		panic(err)
	}
	sum := sha256.Sum256(b)
	ans.body, ans.etag = b, `"`+hex.EncodeToString(sum[:8])+`"`
	return ans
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
			slog.WarnContext(r.Context(), "Docs tab left out: entityTab.match has not, which the catalog does not apply; upgrade the catalog")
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
		"description": "Documentation: the pages of catalog Documentation entities, on a Docs page and on the entities they document",
		"provides":    []string{extensionCapability, facts.Capability},
		"requires":    []string{"catalog.v1", "docs-source.v1"},
		// What it may make the provider do when it calls for a person; core
		// withholds the contracts' other permissions.
		"delegation": map[string][]string{"catalog.v1": {permissions.CatalogEntityRead}},
		"events":     map[string]any{"subscribes": []string{catalog.EntityChanged}, "provides": []string{facts.Changed}},
		"optional":   []string{diagramCapability},
		"whenDown":   map[string]string{"catalog.v1": "refuse", "docs-source.v1": "refuse", "diagram.v1": "hide"},
		"public":     []string{"/-/assets/"}, // the tab, loaded by sandboxed frames
		"mount":      defaultPrefix,
		"api":        map[string]any{"openapi": "/openapi.yml"},
		"ui":         map[string]any{"entry": "/", "nav": map[string]any{"label": "Docs", "icon": "book", "order": 20}},
		"configSchema": map[string]any{
			"type":                 "object",
			"additionalProperties": false,
			"properties": map[string]any{
				"featured": map[string]any{
					"description":          "Docs shown first on the Docs page",
					"type":                 "object",
					"additionalProperties": false,
					"properties": map[string]any{
						"namespaces": map[string]any{"type": "array", "items": map[string]any{"type": "string", "pattern": nameRE.String()}, "description": "Namespaces whose docs come first on the Docs page, such as your platform's own"},
					},
				},
				"index": map[string]any{
					"description":          "The search index",
					"type":                 "object",
					"additionalProperties": false,
					"properties": map[string]any{
						"refresh": map[string]any{"type": "string", "default": "5m", "description": "How often search looks for changed docs and indexes them again, as a Go duration of at least 1s"},
						"maxSize": map[string]any{"type": "string", "pattern": sizeRE.String(), "default": "256MB", "description": "Memory the search index may take. Docs past it are not searchable"},
					},
				},
				"pages": map[string]any{
					"description":          "The rendered pages kept in memory",
					"type":                 "object",
					"additionalProperties": false,
					"properties": map[string]any{
						"maxSize": map[string]any{"type": "string", "pattern": sizeRE.String(), "default": "256MB", "description": "Memory the rendered docs may take. Past it, those not opened for longest are dropped, and rendered again when opened"},
					},
				},
				"entityTab": map[string]any{
					"description":          "The Docs tab on catalog entity pages; unset, no tab. Documentation entities always get a Pages tab instead",
					"type":                 "object",
					"additionalProperties": false,
					"required":             []string{"match"},
					"properties": map[string]any{
						"match": entitymatch.Schema("The entities that get the Docs tab; Documentation entities get Pages instead"),
					},
				},
			},
		},
	}
}

// apiRoutes names the API's requests for core's metrics, by the API
// document's paths.
var apiRoutes = openapiroute.MustPaths(openapiDoc)
