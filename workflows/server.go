package main

import (
	"bytes"
	"cmp"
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
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/audit"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/authz"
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
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/store"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/workflowruns"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/workflowsecrets"
)

// defaultPluginName is the plugin's name unless core configures another
// (KIGUMI_PLUGIN_NAME), which lets one binary run as several plugins.
const defaultPluginName = "workflows"

const (
	defaultPrefix = "/workflows"
	maxBodyBytes  = 1 << 20
	callTimeout   = 15 * time.Second

	extensionCapability = "catalog-entity-ui.v1"

	// runsTabID is the runs tab's id, so part of its address.
	runsTabID = "runs"
	// runsCardID is the card's; presence is answered for both.
	runsCardID = "runs-card"
	// triggersTabID is the Triggers tab's id, on Workflows: what starts
	// their runs, the runs waiting for approval and what triggers decided.
	triggersTabID = "triggers"
)

// triggersMatch is where the Triggers tab shows: on every Workflow, so its
// page says what starts its runs, or that only people do.
var triggersMatch = &entitymatch.Match{Kinds: []string{"workflow"}}

// defaultRunsMatch is where the runs card and tab show unless config says.
func defaultRunsMatch() *entitymatch.Match {
	return &entitymatch.Match{Kinds: []string{"component", "workflow"}}
}

// typeRE is what a configured category's type looks like.
var typeRE = regexp.MustCompile(`^[a-z0-9][a-z0-9_.-]{0,62}$`)

// category names a spec.type on the list. The config's order is the list's.
type category struct {
	Type  string `json:"type"`
	Title string `json:"title"`
}

// settings is what the current config makes.
type settings struct {
	categories []category
	tab        *entitymatch.Match  // the entities with the Workflows tab; nil, none
	runs       *entitymatch.Match  // the entities with the runs card and tab
	answers    [2]extensionsAnswer // the catalog-entity-ui.v1 answer, for a catalog without and with not
	withheld   sync.Once           // logs that the tab is withheld from a catalog without not
}

// extensionsAnswer is an answer to the catalog's extensions call.
type extensionsAnswer struct {
	body     []byte
	etag     string
	withheld bool // an extension is left out: its match has not, which the catalog does not apply
}

type server struct {
	health     health.Conditions // its answer to GET /_kigumi/health
	name       string            // the configured plugin name
	token      [sha256.Size]byte // sha256 of the bearer token, compared in constant time
	mux        *http.ServeMux
	configured atomic.Bool
	settings   atomic.Pointer[settings]

	// core is core's local URL for capability calls; coreToken our token.
	core      string
	coreToken string
	client    *http.Client
	db        *store.DB
	// triggersDone is closed once the evaluator stopped.
	triggersDone chan struct{}
	// authz asks permission.v1 through core, for the entity fields that say
	// requires; Core is set with core.
	authz authz.Client
	// streamClient has no overall timeout, for a log file that is long; its
	// request ends with the caller's.
	streamClient *http.Client

	// engineTimeout is how long an engine has to list runs; presenceTimeout
	// the same for the catalog's presence call, which waits less.
	engineTimeout   time.Duration
	presenceTimeout time.Duration

	// status reports the gate's answers as Workflows' Admitted condition;
	// nil without core.
	status *catalog.StatusReporter
	now    func() time.Time

	// metrics are served at /_kigumi/metrics and listed in the README.
	metrics     *metrics.Registry
	gateAnswers *prometheus.CounterVec
	gateErrors  *prometheus.CounterVec

	// facts is what facts.go reads for scorecards; events tells them of
	// changes.
	facts  *facts.PerEntity
	events *events.Publisher

	// evaluator starts the runs of Workflows' triggers; nil
	// without core.
	evaluator        *evaluator
	triggerDecisions *prometheus.CounterVec
	triggerMissed    prometheus.Counter
	triggerLag       prometheus.Observer
	triggerStatuses  *prometheus.CounterVec
	// baseURL is kigumi's address for people (KIGUMI_BASE_URL), for links
	// in commit statuses; "" leaves them out.
	baseURL string
	// audit records approvals of forks' pull requests.
	audit *audit.Recorder
}

func newServer(token string, db *store.DB) *server {
	s := &server{db: db, name: defaultPluginName, token: sha256.Sum256([]byte(token)), coreToken: token, triggersDone: make(chan struct{}), client: &http.Client{Timeout: callTimeout, Transport: logs.Transport(nil)},
		streamClient: &http.Client{Transport: logs.Transport(nil)}, engineTimeout: engineTimeout, presenceTimeout: presenceTimeout, now: time.Now}
	s.authz.Token = token
	s.metrics = metrics.New(defaultPluginName)
	s.gateAnswers = s.metrics.Counter("gate_answers_total", "Run gate answers, by reason: StartedInKigumi, Allowed, Suspended or Denied.", "reason")
	s.gateErrors = s.metrics.Counter("gate_errors_total", "Run gate checks that failed, by the dependency that failed: catalog, engine or permission.", "cause")
	s.triggerDecisions = s.metrics.Counter("trigger_decisions_total", "What Workflows' triggers decided about repository changes, runs that ended and delivery events, by reason: Started, or why not (see the README).", "reason")
	for _, r := range reasons {
		s.triggerDecisions.WithLabelValues(r)
	}
	s.triggerStatuses = s.metrics.Counter("trigger_statuses_total", "Commit statuses of triggers' runs reported to the git host, by result: reported or failed.", "result")
	for _, r := range []string{"reported", "failed"} {
		s.triggerStatuses.WithLabelValues(r)
	}
	s.triggerMissed = s.metrics.Counter("trigger_events_missed_total", "Times changes or delivery events were missed: their plugin no longer kept those after the last one read.").WithLabelValues()
	s.triggerLag = s.metrics.Histogram("trigger_lag_seconds", "Seconds from a change or delivery event being published to the triggers deciding about it.", []float64{.1, .5, 1, 5, 15, 60, 300, 1800}).WithLabelValues()
	for _, r := range []string{gateStartedInKigumi, gateAllowed, gateSuspended, gateDenied} {
		s.gateAnswers.WithLabelValues(r) // served as 0 before the first answer
	}
	for _, c := range []string{"catalog", "engine", "permission"} {
		s.gateErrors.WithLabelValues(c)
	}
	// Repository triggers being away is the Workflows' teams' news, on
	// their Workflows; the plugin serves without them.
	s.health.ReadyWhen(health.Configured)
	s.mux = http.NewServeMux()
	s.mux.Handle("GET /_kigumi/metrics", s.metrics.Handler())
	s.mux.HandleFunc("GET /_kigumi/manifest", s.handleManifest)
	s.mux.HandleFunc("GET /_kigumi/health", s.handleHealth)
	s.mux.HandleFunc("PUT /_kigumi/config", health.TakeConfig(s.handleConfig))
	s.mux.HandleFunc("GET /_kigumi/cap/"+extensionCapability+"/extensions", s.handleExtensions)
	s.mux.HandleFunc("GET /_kigumi/cap/"+extensionCapability+"/presence", s.handlePresence)
	s.mux.HandleFunc("GET /_kigumi/cap/"+badgeCapability+"/badges", s.handleBadges)
	s.mux.HandleFunc("GET /_kigumi/cap/"+pickerCapability+"/pickers", s.handlePickers)
	s.mux.HandleFunc("GET /_kigumi/cap/"+pickerCapability+"/pickers/{id}", s.handleSuggest)
	s.mux.HandleFunc("GET /_kigumi/cap/"+pickerCapability+"/pickers/{id}/values", s.handleLookup)
	s.mux.HandleFunc("GET /_kigumi/cap/"+validatorCapability+"/kinds", s.handleValidatedKinds)
	s.mux.HandleFunc("POST /_kigumi/cap/"+validatorCapability+"/validate", s.handleValidate)
	s.initFacts()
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
		Categories []category `json:"categories"`
		EntityTab  *struct {
			Match *entitymatch.Match `json:"match"`
		} `json:"entityTab"`
		Runs *struct {
			Match *entitymatch.Match `json:"match"`
		} `json:"runs"`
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
	seen := map[string]bool{}
	for i, c := range in.Categories {
		switch {
		case !typeRE.MatchString(c.Type):
			return fmt.Errorf("invalid config: categories[%d]: %q is not a type (lowercase letters, digits, '_', '.', '-', at most 63 characters)", i, c.Type)
		case strings.TrimSpace(c.Title) == "":
			return fmt.Errorf("invalid config: categories[%d]: a title is required", i)
		case seen[c.Type]:
			return fmt.Errorf("invalid config: categories[%d]: %s comes twice", i, c.Type)
		}
		seen[c.Type] = true
	}
	st := &settings{categories: append([]category{}, in.Categories...)}
	if in.EntityTab != nil {
		if in.EntityTab.Match == nil {
			return errors.New("invalid config: entityTab: a match is required")
		}
		if err := cmp.Or(in.EntityTab.Match.Check(), in.EntityTab.Match.CheckKindRefs()); err != nil {
			return fmt.Errorf("invalid config: entityTab.match.%w", err)
		}
		st.tab = in.EntityTab.Match
	}
	st.runs = defaultRunsMatch()
	if in.Runs != nil {
		if in.Runs.Match == nil {
			return errors.New("invalid config: runs: a match is required")
		}
		if err := cmp.Or(in.Runs.Match.Check(), in.Runs.Match.CheckKindRefs()); err != nil {
			return fmt.Errorf("invalid config: runs.match.%w", err)
		}
		st.runs = in.Runs.Match
	}
	for i, withNot := range []bool{false, true} {
		st.answers[i] = extensionsFor(st.tab, st.runs, withNot)
	}
	s.settings.Store(st)
	s.authz.Reset()
	s.configured.Store(true)
	return nil
}

// extensionsFor is the catalog-entity-ui.v1 answer: the Workflows tab on the
// entities tab selects, and the runs card and tab on those runs selects, all
// drawn with the page's kit. withNot says the catalog applies not; one that
// does not gets no extension whose match has a not, which it would ignore.
func extensionsFor(tab, runs *entitymatch.Match, withNot bool) extensionsAnswer {
	ans := extensionsAnswer{}
	items := []any{}
	add := func(m *entitymatch.Match, item map[string]any) {
		if m == nil {
			return
		}
		if !withNot && len(m.Not) > 0 {
			ans.withheld = true
			return
		}
		item["match"] = m
		item["kit"] = true
		item["presence"] = true
		items = append(items, item)
	}
	add(tab, map[string]any{"id": "workflows", "title": "Workflows", "placement": "tab", "module": "/assets/tab.js", "element": "workflows-tab"})
	add(runs, map[string]any{"id": runsCardID, "title": "Workflow runs", "placement": "card", "module": "/assets/runs.js", "element": "workflows-runs-card"})
	add(runs, map[string]any{"id": runsTabID, "title": "Runs", "placement": "tab", "module": "/assets/runs.js", "element": "workflows-runs-tab", "badge": runsBadgeID})
	add(triggersMatch, map[string]any{"id": triggersTabID, "title": "Triggers", "placement": "tab", "module": "/assets/triggers.js", "element": "workflows-triggers-tab", "badge": triggersBadgeID})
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
			slog.WarnContext(r.Context(), "a tab or card left out: its match has not, which the catalog does not apply; upgrade the catalog")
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
	s.health.SetConfigured(s.configured.Load())
	s.db.SetCondition(&s.health)
	s.health.Write(w)
}

func (s *server) handleManifest(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.manifest())
}

// manifest is the plugin manifest core fetches from /_kigumi/manifest.
func (s *server) manifest() map[string]any {
	return map[string]any{
		"apiVersion":  "kigumi/v1",
		"database":    true,
		"name":        s.name,
		"version":     buildinfo.Version(),
		"description": "Start catalog Workflows: a form page by page, a review, then a run in their engine; and see their runs, from every engine",
		"provides":    []string{extensionCapability, pickerCapability, validatorCapability, badgeCapability, facts.Capability},
		"badges":      []map[string]string{{"id": runsBadgeID, "scope": "entity", "title": "Runs in progress, or the latest failed"}},
		"requires":    []string{"catalog.v1", "workflow.v1"},
		// Workflows' triggers start runs on the changes the
		// scm plugin hears of; without it, they start nothing.
		// Workflows' image triggers, on the pushes the registry plugin
		// hears of, and event triggers, on the delivery events tools send.
		"events": map[string]any{"subscribes": append(slices.Concat(scmEvents, registryEvents, deliveryEvents), workflowruns.RunChanged, catalog.EntityChanged), "provides": []string{facts.Changed}},
		"audit":  map[string]any{"types": s.auditTypes()},
		// What it may make the provider do when it calls for a person; core
		// withholds the contracts' other permissions.
		"delegation": map[string][]string{"catalog.v1": {permissions.CatalogEntityRead, permissions.CatalogEntityDiscover}, "workflow.v1": {permissions.WorkflowRunRead, permissions.WorkflowLogRead, permissions.WorkflowRunStart, permissions.WorkflowRunStop, permissions.WorkflowRunDelete, permissions.WorkflowWaitUse},
			// A pull request's check, as the trigger's service account (reportStatus).
			"scm.v1": {permissions.ScmStatusCreate}},
		"optional": []string{"permission.v1", "entity-status.v1", pickerCapability, "scm.v1", "registry.v1", "cdevents.v1", "notify.v1", workflowsecrets.Capability},
		"whenDown": map[string]string{"catalog.v1": "refuse", "workflow.v1": "refuse", "permission.v1": "refuse", "entity-status.v1": "hide", "picker.v1": "hide", "scm.v1": "hide", "registry.v1": "hide", "cdevents.v1": "hide", "notify.v1": "hide", "secrets.v1": "refuse"},
		// To a Workflow's owners, of a fork's pull request waiting for approval.
		"notifications": notifyTopics,
		"permissions": []map[string]string{
			{"name": s.permFieldUse(), "description": "Use a catalog entity for an entity field whose requires names this permission, with context workflow, field and target (see README)", "resource": "catalog-entity"},
			{"name": s.permForkStart(), "description": "Approve the runs a Workflow's repository trigger starts for a pull request from a fork, after reading its change (forks: approve; see README)", "resource": "catalog-entity"},
			{"name": s.permGateUse(), "description": "Ask a Workflow's run gate whether a run may go on, by workflow.run.start asked about the caller, and where the Workflow's secrets are kept (see README)", "resource": "catalog-entity"},
		},
		"public":    []string{"/assets/"}, // the tab, loaded by sandboxed frames
		"telemetry": map[string]any{"metrics": map[string]any{"prefix": metrics.Prefix(defaultPluginName)}},
		"mount":     defaultPrefix,
		"api":       map[string]any{"openapi": "/openapi.yml"},
		"ui":        map[string]any{"entry": "/", "nav": map[string]any{"label": "Workflows", "icon": "rocket", "order": 30}},
		"configSchema": map[string]any{
			"type":                 "object",
			"additionalProperties": false,
			"properties": map[string]any{
				"categories": map[string]any{
					"description": "Sections of the Workflows page, in order; workflows of another type, or none, go under Other. Unset, each type gets its own section",
					"type":        "array",
					"items": map[string]any{
						"type":                 "object",
						"additionalProperties": false,
						"required":             []string{"type", "title"},
						"properties": map[string]any{
							"type":  map[string]any{"type": "string", "pattern": typeRE.String(), "description": "The Workflow spec.type the section lists, such as service"},
							"title": map[string]any{"type": "string", "minLength": 1, "description": "The heading of the section"},
						},
					},
				},
				"entityTab": map[string]any{
					"description":          "The Workflows tab on catalog entity pages: the workflows for that entity; unset, no tab",
					"type":                 "object",
					"additionalProperties": false,
					"required":             []string{"match"},
					"properties": map[string]any{
						"match": entitymatch.Schema("The entities that get the Workflows tab"),
					},
				},
				"runs": map[string]any{
					"description":          "The runs card on the Overview and the Runs tab of catalog entities, with the runs every workflow engine has for them; unset, on components and workflows",
					"type":                 "object",
					"additionalProperties": false,
					"required":             []string{"match"},
					"properties": map[string]any{
						"match": entitymatch.Schema("The entities that get the runs card and tab"),
					},
				},
			},
		},
	}
}

// apiRoutes names the API's requests for core's metrics, by the API
// document's paths.
var apiRoutes = openapiroute.MustPaths(openapiDoc)
