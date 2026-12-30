package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/prometheus/client_golang/prometheus"
	"io"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/authz"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/buildinfo"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/events"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/facts"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/health"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/identity"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/logs"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/metrics"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/route"
	openapiroute "kigumi.sadman.xyz/kigumi-plugins/sdk/go/route/openapi"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/store"
	"kigumi.sadman.xyz/kigumi/spec"
	catalogspec "kigumi.sadman.xyz/kigumi/spec/catalog"
	"log/slog"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// defaultPluginName is the plugin's name unless core configures another
// (KIGUMI_PLUGIN_NAME), which lets one binary run as several plugins.
const defaultPluginName = "catalog"

const (
	maxBodyBytes   = 1 << 20
	defaultRefresh = 10 * time.Second
	minRefresh     = time.Second
)

type config struct {
	Refresh time.Duration
	// Kinds are the kinds loaded: the built-in ones and those of
	// extraKindSchemas; Schema is the entity contract with their schemas.
	Kinds     *catalogspec.KindSet
	Schema    *catalogspec.Schema
	Styles    *kindStyles // how the kinds are drawn (config kindStyles)
	Layouts   []pageLayout
	Tones     []toneRule
	PageEmpty string   // entityPage.empty
	Badges    []string // entityPage.badges, of the header
	// ListDefaults are the entity list's filters when the query does not
	// name them (config entityList.defaults), by filter name.
	ListDefaults map[string]string
	// PickerCreateHref is where the entity picker's "Create new" link goes
	// (config pickerCreateHref); "" for no link.
	PickerCreateHref string
	// GlobalNamespaces are the namespaces whose rules may fill in who may
	// see an entity, spec.owner and metadata.access (config
	// globalNamespaces; see defaults.go).
	GlobalNamespaces []string
	// WarnDepth is how deep an entity may be nested before it has a
	// warning (config hierarchy.warnDepth).
	WarnDepth int
}

// Nesting deeper than this is likely a mistake; within follows any depth.
const (
	defaultWarnDepth = 32
	maxWarnDepth     = 10000
)

type server struct {
	name  string            // the configured plugin name
	token [sha256.Size]byte // sha256 of the bearer token, compared in constant time
	api   *http.ServeMux
	// newTicker is replaceable so tests can drive polling without sleeping.
	newTicker func(time.Duration) (<-chan time.Time, func())
	// ticked, when set, is called after each poll a tick started, so a
	// test that ticks knows when that poll is done.
	ticked func()

	idx          atomic.Pointer[index]             // nil until configured and the first poll done
	layouts      atomic.Pointer[[]pageLayout]      // entity page layouts (config entityPage)
	tones        atomic.Pointer[[]toneRule]        // entity page tones (config entityPage)
	headBadges   atomic.Pointer[[]string]          // entityPage.badges
	pageEmpty    atomic.Pointer[string]            // entityPage.empty: hide or show extensions with nothing for an entity
	listDefaults atomic.Pointer[map[string]string] // entity list default filters (config entityList)
	createHref   atomic.Pointer[string]            // the entity picker's createHref (config pickerCreateHref)
	styles       atomic.Pointer[kindStyles]        // how the kinds are drawn (config kindStyles)
	health       health.Conditions
	events       *events.Publisher         // nil without core: no change events
	statuses     *statusStore              // what plugins observe about entities (see status.go)
	toldMu       sync.Mutex                // a loop of the config before may still end
	toldFacts    map[string]factCounts     // what scorecards were told of (tellFacts)
	teller       *teller                   // with PostgreSQL, which replicas share (see teller.go)
	refreshNow   chan struct{}             // holds one: read the sources now
	configured   atomic.Bool               // it has a config; idx may be nil while it loads for the first time
	sourcesReady atomic.Bool               // discovery has answered once; index.complete says whether every source has
	validated    atomic.Pointer[validated] // what entity validators last said (see validators.go)
	kick         chan struct{}             // asks the validate loop to run

	// core is core's local URL for capability calls; empty means permissions
	// cannot be enforced (see permissions).
	core      string
	coreToken string
	client    *http.Client
	now       func() time.Time // replaceable for tests
	permsOnce sync.Once
	perms     *authz.Client
	decisions *decisions

	// sourceCore is core's local URL for listing and calling catalog-source.v1
	// providers (see sources.go). It is the same URL as core; tests set them
	// apart to read sources without enforcing permissions.
	sourceCore   string
	sourceClient *http.Client

	// verifier checks the identity token when a search needs to know who
	// the user is; it is made for the core and name it was first needed with.
	idMu         sync.Mutex
	verifier     *identity.Verifier
	verifierCore string
	verifierName string
	counts       atomic.Pointer[countsCache] // problems per entity (see query.go)

	// stars are the users' starred entities (see stars.go); nil without a
	// data directory, when nobody has any.
	stars *starStore

	extensions extensionCache // catalog-entity-ui.v1 answers (see extensions.go)
	presence   presenceCache  // catalog-entity-ui.v1 presence answers (see presence.go)

	// metrics and what it counts: see metrics.go.
	metrics                          *metrics.Registry
	searchSeconds                    *prometheus.HistogramVec
	searchResults                    *prometheus.HistogramVec
	lookupValues                     *prometheus.CounterVec
	entities, problemCount, complete *prometheus.GaugeVec
	fetches, validatorRuns           *prometheus.CounterVec
	fetchSeconds                     *prometheus.HistogramVec
	sourceUp, sourceSynced           *prometheus.GaugeVec

	mu     sync.Mutex
	cur    *poller
	cancel context.CancelFunc // stops the current poll loop
	wg     sync.WaitGroup
}

func newServer(token string) *server {
	s := &server{name: defaultPluginName, token: sha256.Sum256([]byte(token)), newTicker: realTicker, coreToken: token, now: time.Now,
		client: &http.Client{Timeout: authorizeTimeout, Transport: logs.Transport(nil)}, sourceClient: &http.Client{Timeout: sourceTimeout, Transport: logs.Transport(nil)}}
	s.health.ReadyWhen(health.Configured, "SourcesListed")
	s.health.SetSeverity(store.StoreReady, health.SeverityWarning) // only the stars and statuses need it
	s.health.SetSeverity("KindStyles", health.SeverityWarning)     // icons alike, nothing broken
	s.statuses = newStatusStore(nil)
	s.refreshNow = make(chan struct{}, 1)
	s.decisions = newDecisions()
	s.api = http.NewServeMux()
	s.api.HandleFunc("GET /_kigumi/manifest", s.handleManifest)
	s.api.HandleFunc("GET /_kigumi/health", s.handleHealth)
	s.api.HandleFunc("PUT /_kigumi/config", health.TakeConfig(s.handleConfig))
	s.initMetrics()
	s.api.HandleFunc("GET /_kigumi/cap/catalog.v1/entities", s.handleEntities)
	s.api.HandleFunc("POST /_kigumi/cap/catalog.v1/entities/query", s.handleQuery)
	s.api.HandleFunc("GET /_kigumi/cap/catalog.v1/entities/{kind}/{namespace}/{name}", s.handleEntity)
	s.api.HandleFunc("GET /_kigumi/cap/catalog.v1/ancestors", s.handleAncestors)
	s.api.HandleFunc("GET /_kigumi/cap/catalog.v1/outline", s.handleOutline)
	s.api.HandleFunc("GET /_kigumi/cap/catalog.v1/problems", s.handleProblems)
	s.api.HandleFunc("POST /_kigumi/cap/catalog.v1/check", s.handleCheck)
	s.api.HandleFunc("POST /_kigumi/cap/catalog.v1/repositories/lookup", s.handleRepositoryLookup)
	s.api.HandleFunc("GET /_kigumi/cap/catalog.v1/kinds", s.handleKinds)
	(&facts.Source{Facts: s.offeredFacts, Read: s.readFacts}).Routes(s.api)
	s.api.HandleFunc("GET /_kigumi/cap/"+statusCapability+"/entities/{kind}/{namespace}/{name}", s.handleListStatus)
	s.api.HandleFunc("PUT /_kigumi/cap/"+statusCapability+"/entities/{kind}/{namespace}/{name}", s.handleSetStatus)
	s.api.HandleFunc("DELETE /_kigumi/cap/"+statusCapability+"/entities/{kind}/{namespace}/{name}", s.handleClearStatus)
	s.api.HandleFunc("GET /_kigumi/cap/catalog.v1/schema", s.handleSchema)
	s.api.HandleFunc("GET /_kigumi/cap/picker.v1/pickers", s.handlePickers)
	s.api.HandleFunc("GET /_kigumi/cap/picker.v1/pickers/{id}", s.handleSuggest)
	s.api.HandleFunc("GET /_kigumi/cap/picker.v1/pickers/{id}/values", s.handleLookup)
	s.api.HandleFunc("/_kigumi/", func(w http.ResponseWriter, r *http.Request) {
		writeError(w, http.StatusNotFound, "not_found", "no such endpoint")
	})
	return s
}

func realTicker(d time.Duration) (<-chan time.Time, func()) {
	t := time.NewTicker(d)
	return t.C, t.Stop
}

// Close stops the poll loop and waits for it.
func (s *server) Close() {
	s.mu.Lock()
	if s.cancel != nil {
		s.cancel()
	}
	s.mu.Unlock()
	s.wg.Wait()
}

// index returns the current snapshot, or nil before configuration.
func (s *server) index() *index { return s.idx.Load() }

// ServeHTTP checks the bearer token on every request before routing.
func (s *server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !s.tokenOK(r) {
		w.Header().Set("WWW-Authenticate", "Bearer")
		writeError(w, http.StatusUnauthorized, "unauthorized", "missing or invalid plugin token")
		return
	}
	r = r.WithContext(withAsked(r.Context()))
	switch {
	case strings.HasPrefix(r.URL.Path, "/_kigumi/"):
		route.Named(s.api).ServeHTTP(w, r)
	case strings.HasPrefix(r.URL.Path, "/api/"):
		route.Page(w, r, mountPrefix(r), apiRoutes)
		s.serveAPI(w, r)
	default:
		route.Page(w, r, mountPrefix(r), apiRoutes)
		s.serveUI(w, r)
	}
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

// ---- config ----

// namespaceRE is a namespace, as catalog-validation's globalNamespaces take
// it; maxGlobal bounds how many.
var namespaceRE = regexp.MustCompile(`^[a-z0-9]([a-z0-9._-]{0,62}[a-z0-9])?$`)

const maxGlobal = 50

// createHrefRE is what picker.v1 takes of a createHref: a path, not a
// protocol-relative one, or an http(s) URL.
var createHrefRE = regexp.MustCompile(`^(/[^/\\]|/$|https?://)`)

func parseConfig(raw []byte) (*config, error) {
	var in struct {
		Refresh          *string                  `json:"refresh"`
		ExtraKindSchemas []string                 `json:"extraKindSchemas"`
		KindStyles       map[string]styleOverride `json:"kindStyles"`
		PickerCreateHref *string                  `json:"pickerCreateHref"`
		GlobalNamespaces []string                 `json:"globalNamespaces"`
		Hierarchy        *struct {
			WarnDepth *int `json:"warnDepth"`
		} `json:"hierarchy"`
		EntityPage *struct {
			Layouts []pageLayout `json:"layouts"`
			Tones   []toneRule   `json:"tones"`
			Empty   string       `json:"empty"`
			Badges  []string     `json:"badges"`
		} `json:"entityPage"`
		EntityList *struct {
			Defaults map[string]string `json:"defaults"`
		} `json:"entityList"`
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		return nil, fmt.Errorf("invalid config: %w", err)
	}
	if dec.More() {
		return nil, errors.New("invalid config: trailing data")
	}
	c := &config{Refresh: defaultRefresh, ListDefaults: map[string]string{}, WarnDepth: defaultWarnDepth}
	if in.Hierarchy != nil && in.Hierarchy.WarnDepth != nil {
		if d := *in.Hierarchy.WarnDepth; d < 1 || d > maxWarnDepth {
			return nil, fmt.Errorf("invalid config: hierarchy.warnDepth: %d is not from 1 to %d", d, maxWarnDepth)
		}
		c.WarnDepth = *in.Hierarchy.WarnDepth
	}
	if in.Refresh != nil {
		d, err := time.ParseDuration(*in.Refresh)
		if err != nil || d < minRefresh {
			return nil, fmt.Errorf("invalid refresh %q: want a Go duration of at least 1s, such as 10s", *in.Refresh)
		}
		c.Refresh = d
	}
	if h := in.PickerCreateHref; h != nil {
		if *h != "" && !createHrefRE.MatchString(*h) || len(*h) > 2048 {
			return nil, fmt.Errorf("invalid pickerCreateHref %q: want a path such as /catalog/new, or an http(s) URL", *h)
		}
		c.PickerCreateHref = *h
	}
	if len(in.GlobalNamespaces) > maxGlobal {
		return nil, fmt.Errorf("invalid config: globalNamespaces: at most %d", maxGlobal)
	}
	for i, ns := range in.GlobalNamespaces {
		if !namespaceRE.MatchString(ns) {
			return nil, fmt.Errorf("invalid config: globalNamespaces[%d]: %q is not a namespace", i, ns)
		}
		// Everyone writes entities to default, so a rule there would bind the
		// whole catalog and could fill owner and access: global namespaces
		// are for those who run kigumi only.
		if ns == "default" {
			return nil, fmt.Errorf("invalid config: globalNamespaces[%d]: default cannot be global: anyone who may add an entity there could set rules for every namespace; use a namespace only those who run kigumi may write to, such as kigumi-system", i)
		}
	}
	c.GlobalNamespaces = in.GlobalNamespaces
	kinds, err := readKinds(in.ExtraKindSchemas)
	if err != nil {
		return nil, fmt.Errorf("invalid extraKindSchemas: %w", err)
	}
	if c.Kinds, err = catalogspec.NewKindSet(kinds...); err != nil {
		return nil, fmt.Errorf("invalid extraKindSchemas: %w", err)
	}
	if c.Schema, err = c.Kinds.Compile(); err != nil {
		return nil, fmt.Errorf("invalid extraKindSchemas: %w", err)
	}
	if c.Styles, err = newKindStyles(c.Kinds, in.KindStyles); err != nil {
		return nil, fmt.Errorf("invalid %w", err)
	}
	if in.EntityPage != nil {
		if err := checkLayouts(in.EntityPage.Layouts, c.Kinds); err != nil {
			return nil, fmt.Errorf("invalid %w", err)
		}
		if err := checkTones(in.EntityPage.Tones, c.Kinds); err != nil {
			return nil, fmt.Errorf("invalid %w", err)
		}
		if e := in.EntityPage.Empty; e != "" && !slices.Contains(empties, e) {
			return nil, fmt.Errorf("invalid entityPage.empty: must be hide or show, got %q", e)
		}
		if err := checkHeadBadges("entityPage", in.EntityPage.Badges); err != nil {
			return nil, fmt.Errorf("invalid %w", err)
		}
		c.Layouts, c.Tones, c.PageEmpty, c.Badges = in.EntityPage.Layouts, in.EntityPage.Tones, in.EntityPage.Empty, in.EntityPage.Badges
	}
	if in.EntityList != nil && in.EntityList.Defaults != nil {
		if err := checkListDefaults(in.EntityList.Defaults); err != nil {
			return nil, fmt.Errorf("invalid %w", err)
		}
		c.ListDefaults = in.EntityList.Defaults
	}
	return c, nil
}

// applyConfig validates raw and starts polling the sources with it: once
// straight away, then every refresh. A config replaces any earlier one (whose
// index keeps being served until the new one has polled once); an invalid one
// changes nothing.
func (s *server) applyConfig(raw []byte) error {
	c, err := parseConfig(raw)
	if err != nil {
		return err
	}
	p := &poller{cfg: c}
	s.layouts.Store(&c.Layouts)
	s.listDefaults.Store(&c.ListDefaults)
	s.createHref.Store(&c.PickerCreateHref)
	s.tones.Store(&c.Tones)
	s.pageEmpty.Store(&c.PageEmpty)
	s.headBadges.Store(&c.Badges)
	s.styles.Store(c.Styles)
	if len(c.Styles.clashes) > 0 {
		s.health.Set("KindStyles", false, "Clashes", strings.Join(c.Styles.clashes, "; "))
	} else {
		s.health.Set("KindStyles", true, "Distinct", "Every kind of another group has its own icon, and every group its own tone")
	}
	if s.core != "" {
		s.decisions.reset()
		s.permissions().Reset() // ask core again whether permission.v1 is provided
	}

	ctx, cancel := context.WithCancel(context.Background())
	s.mu.Lock()
	if s.cancel != nil {
		s.cancel()
	}
	s.cur, s.cancel = p, cancel
	s.configured.Store(true)
	ticks, stop := s.newTicker(c.Refresh)
	if s.kick == nil {
		s.kick = make(chan struct{}, 1)
	}
	s.wg.Add(2)
	go func() {
		defer s.wg.Done()
		s.validateLoop(ctx, s.kick)
	}()
	s.mu.Unlock()

	go func() {
		defer s.wg.Done()
		defer stop()
		// A defaults provider still starting is asked again soon, not at
		// the next refresh.
		var soon <-chan time.Time
		if s.poll(ctx, p) {
			soon = time.After(defaultsSoon)
		}
		for {
			ticked := false
			select {
			case <-ctx.Done():
				return
			case <-ticks:
				ticked = true
			case <-soon:
			case <-s.refreshNow:
			}
			soon = nil
			if s.poll(ctx, p) {
				soon = time.After(defaultsSoon)
			}
			if ticked && s.ticked != nil {
				s.ticked()
			}
		}
	}()
	return nil
}

// poll runs one round for p and publishes its result while p is still the
// current poller. It reports whether to poll again soon.
func (s *server) poll(ctx context.Context, p *poller) (soon bool) {
	idx, listed, soon := s.round(ctx, p)
	if idx != nil {
		idx.follow(s.index())
	}
	s.mu.Lock()
	if s.cur != p || ctx.Err() != nil {
		s.mu.Unlock()
		return false
	}
	var old *index
	if idx != nil {
		old = s.idx.Swap(idx)
		kickValidation(s.kick)
	}
	if listed {
		s.sourcesReady.Store(true)
	}
	s.mu.Unlock()
	// Out of the lock, on the poller's goroutine: its rounds run one after
	// another, so the events keep the order of the swaps.
	if idx != nil {
		if err := s.statuses.prune(ctx, idx, time.Now()); err != nil {
			slog.WarnContext(ctx, "cannot remove the statuses of entities that are gone; trying again later", "err", err)
		}
		s.publishChanges(old, idx)
		s.countIndex(idx)
	}
	return soon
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

// handleHealth answers ready once configured and discovery has answered;
// Complete and Loaded tell admins what is missing or broken without
// holding traffic back.
func (s *server) handleHealth(w http.ResponseWriter, r *http.Request) {
	idx := s.index()
	s.health.SetConfigured(s.configured.Load())
	if s.stars != nil {
		s.stars.db.SetCondition(&s.health)
	}
	if idx != nil && s.sourcesReady.Load() {
		s.health.Set("SourcesListed", true, "Listed", "")
	} else {
		s.health.Set("SourcesListed", false, "WaitingForSources", "Waiting for catalog sources")
	}
	if idx != nil {
		if idx.complete {
			s.health.Set("Complete", true, "AllAnswered", "All sources and defaults providers have reported")
		} else {
			s.health.Set("Complete", false, "SourcesMissing", "Some sources or defaults providers haven't reported yet, so entities may be missing")
		}
		errs := 0
		for _, p := range idx.problems {
			if p.Severity == "error" {
				errs++
			}
		}
		if errs == 0 {
			s.health.Set("Loaded", true, "Loaded", fmt.Sprintf("%d entities, %d warnings", len(idx.entities), len(idx.problems)))
		} else {
			s.health.Set("Loaded", false, "LoadErrors", fmt.Sprintf("%d entities; %d documents failed to load (see problems)", len(idx.entities), errs))
		}
	}
	s.health.Write(w)
}

func (s *server) handleManifest(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.manifest())
}

// manifest is the plugin manifest core fetches from /_kigumi/manifest.
func (s *server) manifest() map[string]any {
	return map[string]any{
		"apiVersion":  "kigumi/v1",
		"name":        s.name,
		"version":     buildinfo.Version(),
		"description": "Software catalog merged from every catalog-source.v1 provider, with a read-only UI",
		"provides":    []string{"catalog.v1", pickerCapability, statusCapability, facts.Capability},
		"requires":    []string{"catalog-source.v1"},
		"optional":    []string{"permission.v1", extensionCapability, validatorCapability, defaultsCapability},
		"whenDown":    map[string]string{"catalog-source.v1": "stale", "permission.v1": "refuse", "catalog-entity-ui.v1": "stale", "entity-validator.v1": "hide", "entity-defaults.v1": "stale"},
		"mount":       "/catalog",
		"public":      []string{"/assets/"}, // the extension loader and frame script, loaded by sandboxed frames
		"database":    true,
		"telemetry":   map[string]any{"metrics": map[string]any{"prefix": metrics.Prefix(defaultPluginName)}},
		"events":      map[string]any{"publishes": []map[string]any{s.entityChangedType()}, "provides": []string{facts.Changed}},
		"ui":          map[string]any{"entry": "/", "nav": map[string]any{"label": "Catalog", "icon": "list", "order": 10}},
		"api":         map[string]any{"openapi": "/openapi.yml"},
		"configSchema": map[string]any{
			"type":                 "object",
			"additionalProperties": false,
			"properties": map[string]any{
				"refresh":          map[string]any{"type": "string", "default": "10s", "description": "How often to poll the sources, as a Go duration of at least 1s"},
				"extraKindSchemas": map[string]any{"type": "array", "items": map[string]any{"type": "string", "minLength": 1}, "default": []string{}, "description": "Schemas of kinds that are not built in, each a group's (x-kigumi-kind and x-kigumi-api-version), such as permission-rbac's Policy in rbac.kigumi: files or directories of *.yaml, *.yml and *.json files, relative to kigumi's working directory. Their kinds load with their ref fields' relations, and the check operation checks their entities against them"},
				"kindStyles": map[string]any{"type": "object", "default": map[string]any{},
					"description": "How kinds of other groups are drawn, by kind ref (policy.rbac.kigumi) or group (rbac.kigumi), a kind's setting before its group's: tone, one of " + strings.Join(groupTones, ", ") + ", for the colour, and icon, one of kigumi's icons, such as shield. A group's kinds share its tone, given out by the catalog when unset, and show the icon their schema names (x-kigumi-icon); a built-in kind keeps its own",
					"additionalProperties": map[string]any{"type": "object", "additionalProperties": false, "minProperties": 1, "properties": map[string]any{
						"tone": map[string]any{"type": "string", "enum": groupTones, "description": "The colour of the kind's or group's entities"},
						"icon": map[string]any{"type": "string", "enum": spec.Icons, "description": "The icon of the kind's entities, or of the group's that name none"},
					}}},
				"pickerCreateHref": map[string]any{"type": "string", "pattern": createHrefRE.String(), "maxLength": 2048, "description": "Where the entity picker's Create new link goes, a path such as /catalog/new or an http(s) URL, shown when nothing it suggests is what was typed; unset, no link"},
				"globalNamespaces": map[string]any{"type": "array", "maxItems": maxGlobal, "items": map[string]any{"type": "string", "pattern": namespaceRE.String()}, "default": []string{},
					"description": "Namespaces whose rules apply to the whole catalog and alone may fill in who may see or own what, metadata.access and owner and membership ref fields such as spec.owner, through an entity-defaults.v1 provider, such as kigumi-system; give write access to them only to those who run kigumi. Not default, which everyone writes to. A fill of owner or access from a rule anywhere else is refused"},
				"hierarchy": map[string]any{"type": "object", "additionalProperties": false, "description": "How entities nest: domains in domains, systems in domains and systems, components in systems and components, groups in groups", "properties": map[string]any{
					"warnDepth": map[string]any{"type": "integer", "minimum": 1, "maximum": maxWarnDepth, "default": defaultWarnDepth,
						"description": "How many levels deep an entity may be nested, through subdomainOf, domain, subsystemOf, system, subcomponentOf and a group's parent, before it has a warning on the Problems page. Only a warning: a selector's within follows any depth"},
				}},
				"entityPage": entityPageSchema,
				"entityList": entityListSchema,
			},
		},
	}
}

// apiRoutes names the API's requests for core's metrics, by the API
// document's paths.
var apiRoutes = openapiroute.MustPaths(openapiDoc)
