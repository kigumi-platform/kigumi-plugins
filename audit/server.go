package main

import (
	"bytes"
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
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/audit"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/auditsink"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/authz"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/buildinfo"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/entitymatch"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/health"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/identity"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/logs"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/metrics"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/picker"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/route"
	openapiroute "kigumi.sadman.xyz/kigumi-plugins/sdk/go/route/openapi"
	records "kigumi.sadman.xyz/kigumi-plugins/sdk/go/store"
	specaudit "kigumi.sadman.xyz/kigumi/spec/audit"
)

// defaultPluginName is the plugin's name unless core configures another
// (KIGUMI_PLUGIN_NAME).
const defaultPluginName = "audit"

const (
	defaultPrefix  = "/audit"
	maxBodyBytes   = 1 << 20
	uiCapability   = "catalog-entity-ui.v1"
	sinkCapability = "audit-sink.v1"
	tabID          = "audit"
	// defaultRetentionDays is how long events are kept unless config says.
	defaultRetentionDays = 90
)

// The health conditions besides Configured.
const (
	condStore = "StoreWritable" // the last batch was written, gating nothing: core sends it again
	condChain = "ChainIntact"   // every event received links to the one before, and checkpoints verify
	// condRestrictions: every restriction the trail records is in the
	// store; one that is not, such as after the store was lost, leaves its
	// person's events unmasked.
	condRestrictions = "RestrictionsKept"
)

// defaultTab is the entities with the Audit tab unless config says: those
// events are about or done by.
func defaultTab() *entitymatch.Match {
	return &entitymatch.Match{Kinds: []string{"component", "api", "resource", "system", "domain", "workflow", "instance", "user", "group", "serviceaccount"}}
}

// settings is what the current config makes.
type settings struct {
	retention retention
	tab       *entitymatch.Match
}

type server struct {
	health    health.Conditions
	name      string
	token     [sha256.Size]byte
	coreToken string
	core      string
	mux       *http.ServeMux
	settings  atomic.Pointer[settings]
	masks     atomic.Pointer[maskSet] // the active restrictions, as reads apply them
	store     *store
	verifier  *identity.Verifier
	authz     *authz.Client
	audit     *audit.Recorder
	// chainProblems is how many problems the chains had at the last look,
	// and one more; 0 before the first.
	chainProblems atomic.Int64
	metrics       *metrics.Registry
	m             serverMetrics
	readsMu       sync.Mutex
	reads         map[string]time.Time // when a reader's query was last recorded, by reader and query
	now           func() time.Time
	httpClient    *http.Client
}

type serverMetrics struct {
	ingested *prometheus.CounterVec
	problems *prometheus.CounterVec
	pruned   *prometheus.CounterVec
	held     *prometheus.GaugeVec
	holds    *prometheus.GaugeVec
	events   *prometheus.GaugeVec
	bytes    *prometheus.GaugeVec
	queries  *prometheus.HistogramVec
}

func newServer(token string) *server {
	s := &server{name: defaultPluginName, token: sha256.Sum256([]byte(token)), coreToken: token,
		reads: map[string]time.Time{}, now: time.Now,
		httpClient: &http.Client{Timeout: 10 * time.Second, Transport: logs.Transport(nil)}}
	s.metrics = metrics.New(defaultPluginName)
	s.m = serverMetrics{
		ingested: s.metrics.Counter("events_received_total", "Events taken from core and kept", "instance"),
		problems: s.metrics.Counter("chain_problems_total", "Events received that do not link to the one before, or checkpoints that do not verify", "instance"),
		pruned:   s.metrics.Counter("events_pruned_total", "Events deleted for being past their retention"),
		held:     s.metrics.Gauge("events_held", "Events past their retention that legal holds keep"),
		holds:    s.metrics.Gauge("holds_active", "Legal holds placed and not released"),
		events:   s.metrics.Gauge("store_events", "Events in the store"),
		bytes:    s.metrics.Gauge("store_bytes", "Size of the store's database"),
		queries:  s.metrics.Histogram("query_duration_seconds", "How long reading events took", prometheus.DefBuckets, "op"),
	}
	s.health.ReadyWhen(health.Configured, records.StoreReady)
	s.health.SetSeverity(condStore, health.SeverityWarning) // core sends the batch again
	s.health.SetStatus(condStore, health.Unknown, "NothingReceived", "")
	s.health.SetStatus(condChain, health.Unknown, "NothingReceived", "")
	s.health.SetStatus(condRestrictions, health.Unknown, "NotChecked", "")
	s.mux = http.NewServeMux()
	s.mux.HandleFunc("GET /_kigumi/manifest", s.handleManifest)
	s.mux.HandleFunc("GET /_kigumi/health", s.handleHealth)
	s.mux.Handle("GET /_kigumi/metrics", s.metrics.Handler())
	s.mux.HandleFunc("PUT /_kigumi/config", health.TakeConfig(s.handleConfig))
	s.mux.HandleFunc("POST "+auditsink.EventsPath, s.handleBatch)
	s.mux.HandleFunc("GET /_kigumi/cap/"+uiCapability+"/extensions", s.handleExtensions)
	s.mux.HandleFunc("GET /_kigumi/cap/"+uiCapability+"/presence", s.handlePresence)
	s.mux.HandleFunc("GET /_kigumi/cap/"+picker.Capability+"/pickers", s.handlePickers)
	s.mux.HandleFunc("GET /_kigumi/cap/"+picker.Capability+"/pickers/{id}", s.handleSuggest)
	s.mux.HandleFunc("GET /_kigumi/cap/"+picker.Capability+"/pickers/{id}/values", s.handleLookup)
	s.mux.HandleFunc("/_kigumi/", func(w http.ResponseWriter, r *http.Request) {
		writeError(w, http.StatusNotFound, "not_found", "no such endpoint")
	})
	s.mux.HandleFunc("/", s.serveUI)
	return s
}

// connect sets where core is, for permission checks, identities and the
// audit trail.
func (s *server) connect(core string) {
	s.core = strings.TrimRight(core, "/")
	s.verifier = identity.NewVerifier(s.core, s.name, s.httpClient)
	s.authz = &authz.Client{Core: s.core, Token: s.coreToken, HTTP: s.httpClient, Required: true}
	s.audit = audit.New(s.core, s.coreToken, audit.WithHTTP(s.httpClient))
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

// writeStoreError answers that the store can't be used: 503 while it is
// away, which passes by itself, else 500 with what failed.
func writeStoreError(w http.ResponseWriter, r *http.Request, err error, what string) {
	if errors.Is(err, records.ErrUnavailable) {
		slog.WarnContext(r.Context(), what, "err", err)
		w.Header().Set("Retry-After", "5")
		writeError(w, http.StatusServiceUnavailable, "store_unavailable", "the audit store can't be read or changed right now; try again shortly")
		return
	}
	slog.ErrorContext(r.Context(), what, "err", err)
	writeError(w, http.StatusInternalServerError, "store_error", what)
}

func writeError(w http.ResponseWriter, code int, errCode, msg string) {
	writeJSON(w, code, map[string]any{"error": map[string]string{"code": errCode, "message": msg}})
}

// applyConfig checks raw and makes the server ready.
func (s *server) applyConfig(raw []byte) error {
	var in struct {
		RetentionDays *int `json:"retentionDays"`
		Retention     *struct {
			Days  *int            `json:"days"`
			Rules []retentionRule `json:"rules"`
		} `json:"retention"`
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
	st := &settings{retention: retention{days: defaultRetentionDays}, tab: defaultTab()}
	days := in.RetentionDays
	if in.Retention != nil {
		if days != nil && in.Retention.Days != nil {
			return errors.New("invalid config: retentionDays and retention.days say the same; set one")
		}
		if in.Retention.Days != nil {
			days = in.Retention.Days
		}
		if len(in.Retention.Rules) > maxRetentionRules {
			return fmt.Errorf("invalid config: retention.rules: at most %d", maxRetentionRules)
		}
		for i, r := range in.Retention.Rules {
			if err := r.check(); err != nil {
				return fmt.Errorf("invalid config: retention.rules[%d]: %w", i, err)
			}
		}
		st.retention.rules = in.Retention.Rules
	}
	if days != nil {
		if *days < 1 || *days > maxRetentionDays {
			return fmt.Errorf("invalid config: retention days are 1 to %d", maxRetentionDays)
		}
		st.retention.days = *days
	}
	if in.EntityTab != nil {
		if in.EntityTab.Match == nil {
			return errors.New("invalid config: entityTab: a match is required")
		}
		if err := in.EntityTab.Match.Check(); err != nil {
			return fmt.Errorf("invalid config: entityTab.match: %w", err)
		}
		st.tab = in.EntityTab.Match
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
	if s.store != nil {
		s.store.db.SetCondition(&s.health)
	}
	s.health.Write(w)
}

func (s *server) handleManifest(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.manifest())
}

// The plugin's own permissions, after its name.
func (s *server) permRead() string       { return s.name + ".event.read" }
func (s *server) permExport() string     { return s.name + ".export.create" }
func (s *server) permEntityRead() string { return s.name + ".entity.read" }

// The plugin's own audit types: reading and exporting the trail are
// recorded in it.
func (s *server) typeRead() string   { return s.name + ".events.read" }
func (s *server) typeExport() string { return s.name + ".events.export" }

// manifest is the plugin manifest core fetches from /_kigumi/manifest.
func (s *server) manifest() map[string]any {
	str := func(d string) map[string]any { return map[string]any{"type": "string", "description": d} }
	return map[string]any{
		"apiVersion":  "kigumi/v1",
		"database":    true,
		"name":        s.name,
		"version":     buildinfo.Version(),
		"title":       "Audit",
		"description": "Search core's audit trail of recent weeks, export it for auditors, and see what was done to each catalog entity and by each user",
		"provides":    []string{sinkCapability, uiCapability, picker.Capability},
		"requires":    []string{"permission.v1"},
		"whenDown":    map[string]string{"permission.v1": "refuse"},
		"permissions": []map[string]any{
			{"name": s.permRead(), "description": "Read every event of the audit trail on the Audit page; without it, people see only what they did themselves"},
			{"name": s.permExport(), "description": "Export events of the audit trail, and the signed bundles auditors verify with kigumi audit verify"},
			{"name": s.permEntityRead(), "resource": "catalog-entity", "description": "Read the Audit tab of a catalog entity: what was done to it, and by it or its members for a user, service account or group"},
			{"name": s.permRestrict(), "description": "Restrict and lift a person's events (GDPR Art. 18): the page, searches and exports hide them, nothing is deleted. Give it to whoever answers data protection requests"},
		},
		"audit": map[string]any{"types": []map[string]any{
			{"type": s.typeRead(), "class": "api_activity", "severity": "low", "activity": "read", "resource": "audit",
				"description": "Someone read events of the audit trail other than their own.",
				"when":        "The first time in 10 minutes someone reads with the same filters, on the Audit page, an Audit tab or kigumi audit.",
				"schema": map[string]any{"type": "object", "additionalProperties": false, "properties": map[string]any{
					"query":  str("The filters, as a query string."),
					"scope":  map[string]any{"type": "string", "enum": []string{"all", "entity"}, "description": "all: every event the filters pick; entity: those of the entity, through its Audit tab."},
					"entity": str("The entity whose events were read; the event's resource id too."),
				}}},
			{"type": s.typeExport(), "class": "api_activity", "severity": "medium", "activity": "read", "resource": "audit",
				"description": "Someone exported events of the audit trail.",
				"schema": map[string]any{"type": "object", "additionalProperties": false, "properties": map[string]any{
					"query":  str("The filters, as a query string."),
					"format": map[string]any{"type": "string", "enum": []string{"jsonl", "csv", "bundle", "ocsf"}, "description": "What was exported."},
					"scope":  map[string]any{"type": "string", "enum": []string{"all", "own"}, "description": "all: every event the filters pick; own: only what the exporter did themselves."},
				}}},
			{"type": s.typeRestrict(), "class": "config_change", "severity": "high", "activity": "create", "resource": "audit-restriction",
				"description": "Someone restricted a person's events (GDPR Art. 18): the page, searches and exports hide the person in their events up to the cutoff, naming them by a pseudonym. Nothing is deleted.",
				"schema": map[string]any{"type": "object", "additionalProperties": false, "required": []string{"id", "pseudonym", "cutoff", "reason"}, "properties": map[string]any{
					"id":        str("The restriction's id."),
					"pseudonym": str("The person's pseudonym: the restriction never names them."),
					"cutoff":    str("It covers the person's events up to this time."),
					"reason":    str("Why, as its placer wrote it, such as the request's ticket."),
					"events":    map[string]any{"type": "integer", "description": "How many events of the store it covered when placed."},
					"replaces":  str("The id of the lost restriction it was placed again for."),
				}}},
			{"type": s.typeLift(), "class": "config_change", "severity": "high", "activity": "update", "resource": "audit-restriction",
				"description": "Someone lifted a restriction: the person's events show again.",
				"schema": map[string]any{"type": "object", "additionalProperties": false, "required": []string{"id", "pseudonym", "reason"}, "properties": map[string]any{
					"id":        str("The restriction's id."),
					"pseudonym": str("The person's pseudonym."),
					"reason":    str("Why it is lifted."),
				}}},
		}},
		"telemetry": map[string]any{"metrics": map[string]any{"prefix": metrics.Prefix(defaultPluginName)}},
		"mount":     defaultPrefix,
		"public":    []string{"/assets/"}, // the tab's module, which the catalog loads
		"api":       map[string]any{"openapi": "/openapi.yml"},
		"ui":        map[string]any{"entry": "/", "nav": map[string]any{"label": "Audit", "icon": "clipboard-check", "order": 85}},
		"configSchema": map[string]any{
			"type":                 "object",
			"additionalProperties": false,
			"properties": map[string]any{
				"retentionDays": map[string]any{"type": "integer", "minimum": 1, "maximum": maxRetentionDays, "default": defaultRetentionDays,
					"description": "How many days of events the store keeps for searching; the audit sinks keep them for as long as you must. The same as retention.days; set one"},
				"retention": map[string]any{
					"description":          "How long the store keeps events: the first rule an event matches says how many days, else days. Legal holds keep the events they cover whatever it says",
					"type":                 "object",
					"additionalProperties": false,
					"properties": map[string]any{
						"days": map[string]any{"type": "integer", "minimum": 1, "maximum": maxRetentionDays, "default": defaultRetentionDays, "description": "Days to keep the events no rule matches"},
						"rules": map[string]any{"type": "array", "maxItems": maxRetentionRules, "description": "Rules, first match wins; each list set must match",
							"items": map[string]any{"type": "object", "additionalProperties": false, "required": []string{"days"}, "properties": map[string]any{
								"types":      map[string]any{"type": "array", "items": map[string]any{"type": "string", "pattern": typePattern.String()}, "description": "Event types, or prefixes ending in *, such as core.session.*"},
								"classes":    map[string]any{"type": "array", "items": map[string]any{"type": "string", "enum": specaudit.Classes}, "description": "Event classes, such as authentication"},
								"severities": map[string]any{"type": "array", "items": map[string]any{"type": "string", "enum": severities}, "description": "Severities, such as high"},
								"days":       map[string]any{"type": "integer", "minimum": 1, "maximum": maxRetentionDays, "description": "Days to keep the events it matches"},
							}}},
					},
				},
				"entityTab": map[string]any{
					"description":          "The Audit tab on catalog entity pages; unset, components, APIs, resources, systems, domains, workflows, instances, users, groups and service accounts",
					"type":                 "object",
					"additionalProperties": false,
					"required":             []string{"match"},
					"properties": map[string]any{
						"match": entitymatch.Schema("The entities that get the Audit tab"),
					},
				},
			},
		},
	}
}

// apiRoutes names the API's requests for core's metrics, by the API
// document's paths.
var apiRoutes = openapiroute.MustPaths(openapiDoc)

// handleBatch keeps a batch core sends: in the store, checked against the
// chain. An error has core send it again.
func (s *server) handleBatch(w http.ResponseWriter, r *http.Request) {
	if !auditsink.FromCore(r) {
		writeError(w, http.StatusForbidden, "forbidden", "only core sends audit events")
		return
	}
	b, err := auditsink.ReadBatch(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "not a batch of audit events: "+err.Error())
		return
	}
	if s.store == nil {
		writeError(w, http.StatusServiceUnavailable, "not_ready", "the store is not open")
		return
	}
	res, err := s.store.ingest(r.Context(), b)
	s.health.SetResult(condStore, err, "Written", "WriteFailed")
	if err != nil {
		slog.ErrorContext(r.Context(), "audit events not kept; core sends them again", "instance", b.Instance, "first", b.First, "last", b.Last, "err", err)
		writeError(w, http.StatusServiceUnavailable, "unavailable", "the events were not kept: "+err.Error())
		return
	}
	s.m.ingested.WithLabelValues(b.Instance).Add(float64(res.added))
	if len(res.problems) > 0 {
		s.m.problems.WithLabelValues(b.Instance).Add(float64(len(res.problems)))
		for _, p := range res.problems {
			slog.ErrorContext(r.Context(), "audit chain broken", "problem", p)
		}
		s.health.SetStatus(condChain, health.False, "Broken", fmt.Sprintf("%s; see the Audit page's status", res.problems[len(res.problems)-1]))
	} else if c, _ := s.health.Get(condChain); res.added > 0 && c.Status != health.False {
		s.health.SetStatus(condChain, health.True, "Intact", "")
	}
	w.WriteHeader(http.StatusNoContent)
}

// handleExtensions answers catalog-entity-ui.v1: the Audit tab.
func (s *server) handleExtensions(w http.ResponseWriter, r *http.Request) {
	st := s.settings.Load()
	items := []any{}
	if st != nil && (len(st.tab.Not) == 0 || entitymatch.Supports(r, "not")) {
		items = append(items, map[string]any{
			"id":        tabID,
			"title":     "Audit",
			"placement": "tab",
			"module":    "/assets/tab.js",
			"element":   "audit-tab",
			"match":     st.tab,
			"kit":       true,
			"presence":  true,
		})
	}
	body, _ := json.Marshal(map[string]any{"items": items})
	sum := sha256.Sum256(body)
	etag := `"` + hex.EncodeToString(sum[:8]) + `"`
	w.Header().Set("ETag", etag)
	if r.Header.Get("If-None-Match") == etag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Write(body)
}

// handlePresence answers whether the user may read the entity's Audit tab:
// for those who may not, there is none.
func (s *server) handlePresence(w http.ResponseWriter, r *http.Request) {
	identity := r.Header.Get("X-Kigumi-Identity")
	ref := r.URL.Query().Get("entity")
	if identity == "" || !refRE.MatchString(ref) {
		writeError(w, http.StatusBadRequest, "bad_request", "asked without a user, or entity is not kind:namespace/name")
		return
	}
	items := map[string]any{}
	if s.settings.Load() != nil {
		ok, err := s.mayReadEntity(r.Context(), identity, ref)
		if err != nil {
			writeError(w, http.StatusServiceUnavailable, "permission_unavailable", "permissions cannot be checked")
			return
		}
		items[tabID] = map[string]bool{"present": ok}
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

// run deletes old events, on one replica at a time, and measures the store,
// on each, until ctx ends.
func (s *server) run(ctx context.Context) {
	go s.audit.Run(ctx)
	go s.store.db.Lead(ctx, "prune", s.pruneHourly)
	tick := time.NewTicker(time.Minute)
	defer tick.Stop()
	lastHeld := time.Time{}
	for {
		if st := s.settings.Load(); st != nil && s.now().Sub(lastHeld) >= time.Hour {
			if held, err := s.store.held(ctx, s.now(), st.retention); err == nil {
				s.m.held.WithLabelValues().Set(float64(held))
				lastHeld = s.now()
			}
		}
		s.measure(ctx)
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// pruneHourly deletes the events past their retention, until ctx ends.
func (s *server) pruneHourly(ctx context.Context) {
	tick := time.NewTicker(time.Minute)
	defer tick.Stop()
	last := time.Time{}
	for {
		if st := s.settings.Load(); st != nil && s.now().Sub(last) >= time.Hour {
			now := s.now()
			n, err := s.store.prune(ctx, now, st.retention)
			s.m.pruned.WithLabelValues().Add(float64(n))
			switch {
			case err == nil:
				last = now
			case ctx.Err() == nil:
				slog.Error("old audit events not deleted", "err", err)
			}
			if n > 0 {
				slog.Info("old audit events deleted", "events", n)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// measure sets the gauges, and the conditions that depend on what other
// replicas stored.
func (s *server) measure(ctx context.Context) {
	s.countHolds(ctx)
	s.checkRestrictions(ctx)
	s.checkChains(ctx)
	if events, size, err := s.store.size(ctx); err == nil {
		s.m.events.WithLabelValues().Set(float64(events))
		s.m.bytes.WithLabelValues().Set(float64(size))
	}
}

// checkChains sets ChainIntact to false when another replica took events
// with problems since this one last looked.
func (s *server) checkChains(ctx context.Context) {
	n, err := s.store.problems(ctx)
	if err != nil {
		return
	}
	if seen := s.chainProblems.Swap(n + 1); seen > 0 && n+1 > seen {
		if c, _ := s.health.Get(condChain); c.Status != health.False {
			s.health.SetStatus(condChain, health.False, "Broken", "new events don't link or verify; see the Audit page's status")
		}
	}
}
