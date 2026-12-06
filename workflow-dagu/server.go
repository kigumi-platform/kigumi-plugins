package main

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/authz"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/catalog"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/entitymatch"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/entitytemplate"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/events"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/health"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/logs"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/metrics"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/route"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/workflowruns"
)

// defaultPluginName is the plugin's name unless core configures another
// (KIGUMI_PLUGIN_NAME), which lets one binary run as several plugins.
const defaultPluginName = "workflow-dagu"

const (
	pluginVersion = "0.1.0"
	maxBodyBytes  = 1 << 20

	defaultRefresh        = 15 * time.Second
	defaultRunningRefresh = 5 * time.Second
	capability            = "workflow.v1"
	maxLabels             = 10
	daguTimeout           = 10 * time.Second

	// startedByLabel names who started a run; it is not the operator's to set.
	startedByLabel = "started-by"
	// workflowLabel names the Workflow a run was started from, as
	// namespace/name, so a retry or rerun can resolve its entity fields again
	// for a retry or rerun; it is not the operator's to set either.
	workflowLabel = "kigumi-workflow"
)

// Dagu's own rules for label keys (at most 63 characters); values are
// checked when an entity's labels are built (see labels.go).
var labelKeyRE = regexp.MustCompile(`^[a-z0-9][a-z0-9_.-]{0,62}$`)

// config is the plugin's configuration from kigumi.yml.
type config struct {
	// URL is where the plugin reaches Dagu's API; ExternalURL is where users
	// reach Dagu, for links to runs, URL when not set.
	URL         string `json:"url"`
	ExternalURL string `json:"externalUrl"`
	// TokenFile holds a Dagu API key, read on each call so it can be rotated
	// in place. It starts runs, reads them and acts on them, so it needs
	// Dagu's operator role, and developer to delete a run.
	TokenFile string `json:"tokenFile"`
	// Labels are the Dagu labels every run gets, each a template of the
	// Workflow entity's fields (see labels.go). They replace a Workflow's
	// own labels of the same key.
	Labels map[string]string `json:"labels"`
	// EntityLabels are the labels the runs of an entity that is not a Workflow are found by, each a
	// template of that entity's fields. A run started for an entity, with
	// all of them, is linked there.
	EntityLabels map[string]string `json:"entityLabels"`
	// KindLabels are the labels of the entities of a kind, lowercase, in
	// place of EntityLabels.
	KindLabels map[string]map[string]string `json:"kindLabels"`
	// LabelsAnnotation is the annotation by which an entity the rule for
	// its kind does not fit gives its own label values (labels.go);
	// kigumi/labels.<plugin name> when not set.
	LabelsAnnotation string `json:"labelsAnnotation"`
	// Match selects the entities whose runs are shown here, as an extension
	// match of catalog-entity-ui.v1. Components when not set.
	Match *entitymatch.Match `json:"match"`
	// Refresh is how often a caller may poll again for runs, and
	// RunningRefresh how often while one is queued, waiting or running; 0
	// leaves the hint out. Go durations: "15s", "5m".
	Refresh        *string `json:"refresh"`
	RunningRefresh *string `json:"runningRefresh"`
	// Notify is how runs are told of through notify.v1 (see watch.go).
	Notify notifyConfig `json:"notify"`

	labels       []label            // Labels, read and sorted by key
	entityLabels []label            // EntityLabels, the same
	kindLabels   map[string][]label // KindLabels, the same
	// labelsAnnotation is LabelsAnnotation, or its default once applied.
	labelsAnnotation string
	match            entitymatch.Match // Match, or its default
	refresh          refresh
}

// refresh holds Refresh and RunningRefresh in seconds, as workflow.v1 has
// them.
type refresh struct {
	Idle    int `json:"idle"`
	Running int `json:"running"`
}

// hint is the refresh a run answer carries, nil when either interval is 0:
// workflow.v1 has no hint for an engine that is not to be polled.
func (c *config) hint() *refresh {
	if c.refresh.Idle == 0 || c.refresh.Running == 0 {
		return nil
	}
	r := c.refresh
	return &r
}

// readConfig checks raw and reads its templates.
func readConfig(raw []byte) (*config, error) {
	if t := bytes.TrimSpace(raw); len(t) == 0 || t[0] != '{' {
		return nil, errors.New("invalid config: a JSON object is required")
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var c config
	if err := dec.Decode(&c); err != nil {
		return nil, fmt.Errorf("invalid config: %w", err)
	}
	if dec.More() {
		return nil, errors.New("invalid config: trailing data")
	}
	var err error
	if c.URL, err = baseURL("url", c.URL); err != nil {
		return nil, err
	}
	if c.ExternalURL == "" {
		c.ExternalURL = c.URL
	} else if c.ExternalURL, err = baseURL("externalUrl", c.ExternalURL); err != nil {
		return nil, err
	}
	if len(c.Labels) > maxLabels {
		return nil, fmt.Errorf("invalid config: labels: at most %d", maxLabels)
	}
	for key, tmpl := range c.Labels {
		l, err := readLabel(key, tmpl, entitytemplate.Values, entitytemplate.Entities)
		if err != nil {
			return nil, fmt.Errorf("invalid config: labels: %v", err)
		}
		if p := refProblem(l.tmpl, []string{"workflow"}, nil); p != "" {
			return nil, fmt.Errorf("invalid config: labels: %s: %s", key, p)
		}
		c.labels = append(c.labels, l)
	}
	sort.Slice(c.labels, func(i, j int) bool { return c.labels[i].key < c.labels[j].key })
	if c.entityLabels, err = readEntityLabels("entityLabels", c.EntityLabels); err != nil {
		return nil, err
	}
	c.kindLabels = map[string][]label{}
	for kind, labels := range c.KindLabels {
		switch {
		case kind != strings.ToLower(kind):
			return nil, fmt.Errorf("invalid config: kindLabels: %q: a lowercase kind is required", kind)
		case kind == "workflow":
			return nil, errors.New("invalid config: kindLabels.workflow: a Workflow's runs are its DAG's")
		}
		if c.kindLabels[kind], err = readEntityLabels("kindLabels."+kind, labels); err != nil {
			return nil, err
		}
		if err := refLabels("kindLabels."+kind, c.kindLabels[kind], []string{kind}); err != nil {
			return nil, err
		}
		if len(c.kindLabels[kind]) == 0 {
			return nil, fmt.Errorf("invalid config: kindLabels.%s: at least one label is required", kind)
		}
	}
	if c.labelsAnnotation = c.LabelsAnnotation; c.labelsAnnotation != "" && (!labelsAnnotationRE.MatchString(c.labelsAnnotation) ||
		strings.HasPrefix(c.labelsAnnotation, "kigumi/") && !strings.HasPrefix(c.labelsAnnotation, "kigumi/labels.")) {
		return nil, errors.New("invalid config: labelsAnnotation: an annotation key such as kigumi/labels.workflow-dagu or acme.com/dagu-labels; of kigumi's own keys only kigumi/labels.<name>")
	}
	if c.refresh.Idle, err = seconds("refresh", c.Refresh, defaultRefresh); err != nil {
		return nil, err
	}
	if c.refresh.Running, err = seconds("runningRefresh", c.RunningRefresh, defaultRunningRefresh); err != nil {
		return nil, err
	}
	c.match = entitymatch.Match{Kinds: []string{"component"}}
	if c.Match != nil {
		c.match = *c.Match
	}
	if err := cmp.Or(c.match.Check(), c.match.CheckKindRefs()); err != nil {
		return nil, fmt.Errorf("invalid config: match.%w", err)
	}
	if err := refLabels("entityLabels", c.entityLabels, c.match.Kinds); err != nil {
		return nil, err
	}
	if err := c.Notify.read(); err != nil {
		return nil, err
	}
	return &c, nil
}

// readEntityLabels reads the label templates of the config key name, which
// find another entity's runs: they read the entity's fields only, as no
// form's values are there to read when runs are looked up.
func readEntityLabels(name string, templates map[string]string) ([]label, error) {
	if len(templates) > maxLabels {
		return nil, fmt.Errorf("invalid config: %s: at most %d", name, maxLabels)
	}
	var out []label
	for key, tmpl := range templates {
		l, err := readLabel(key, tmpl)
		if err != nil {
			return nil, fmt.Errorf("invalid config: %s: %v", name, err)
		}
		out = append(out, l)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].key < out[j].key })
	return out, nil
}

// refLabels refuses a label of labels, read on entities of kinds (nil for
// any), whose template takes an entity ref with no pipe to take a part of it
// (refProblem).
func refLabels(name string, labels []label, kinds []string) error {
	for _, l := range labels {
		if p := refProblem(l.tmpl, kinds, nil); p != "" {
			return fmt.Errorf("invalid config: %s: %s: %s", name, l.key, p)
		}
	}
	return nil
}

// seconds reads a refresh interval: 0, or from a second to an hour.
func seconds(field string, s *string, def time.Duration) (int, error) {
	d := def
	if s != nil {
		var err error
		if d, err = time.ParseDuration(*s); err != nil || d != 0 && (d < time.Second || d > time.Hour) {
			return 0, fmt.Errorf("invalid config: %s: want 0s, or a duration from 1s to 1h such as \"15s\" or \"5m\"", field)
		}
	}
	return int(d / time.Second), nil
}

// baseURL checks an http(s) URL without query or fragment and drops its
// trailing slash.
func baseURL(field, s string) (string, error) {
	u, err := url.Parse(s)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", fmt.Errorf("invalid config: %s: an http or https URL without query or fragment is required", field)
	}
	return strings.TrimRight(s, "/"), nil
}

type server struct {
	health health.Conditions // its answer to GET /_kigumi/health; DaguReachable set by each call to Dagu
	name   string            // the configured plugin name
	token  [sha256.Size]byte // sha256 of the bearer token, compared in constant time
	mux    *http.ServeMux
	cfg    atomic.Pointer[config]

	// core is core's local URL for capability calls; coreToken our token.
	core      string
	coreToken string
	client    *http.Client
	daguDown  atomic.Bool // the last call to Dagu failed (observeDagu)
	// daguFailed is when and how it failed, nil while it answers.
	daguFailed atomic.Pointer[daguFailure]
	// authz asks permission.v1 through core; Core is set with core.
	authz authz.Client
	// catalog lists entities through core; Core is set with core.
	catalog catalog.Client
	// watcher tells of finished runs; nil without a data directory.
	watcher *watcher
	// workflows are the catalog's Workflows this plugin runs, for the
	// watcher.
	workflows catalog.Cache[[]entity]
	// started is when the plugin started: until catalogWait after it, runs
	// wait for the catalog to read every source.
	started time.Time
	now     func() time.Time
	// status reports what Dagu does with each Workflow; nil without core
	// (see status.go).
	status *catalog.StatusReporter
	// skips remembers which aborted runs Dagu skipped (skips.go).
	skips skips
	// unknownStatus remembers the Dagu statuses already warned about.
	unknownStatus sync.Map
	// pauses are the schedules paused through kigumi; nil without a data
	// directory (see pauses.go).
	pauses *pauses
	// live follows runs to publish that they changed (see live.go);
	// events publishes them, nil without core.
	live   *live
	events *events.Publisher
	// statusKick and watchKick have the status reported, and finished
	// runs told of, at once.
	statusKick, watchKick chan struct{}
	// statusTrace is the traceparent of the latest kickStatus, for the
	// next pass's span.
	statusTrace atomic.Pointer[string]
	// suspended is whether each DAG's schedule was paused at the last
	// report, to tell of a change made in Dagu.
	mu        sync.Mutex
	suspended map[string]bool
}

func newServer(token string) *server {
	s := &server{name: defaultPluginName, token: sha256.Sum256([]byte(token)), coreToken: token, client: &http.Client{Timeout: daguTimeout, Transport: logs.Transport(nil)}, started: time.Now(), now: time.Now,
		live: newLive(), statusKick: make(chan struct{}, 1), watchKick: make(chan struct{}, 1), suspended: map[string]bool{}}
	s.health.ReadyWhen(health.Configured) // serves with Dagu away, saying so
	s.health.SetConfigured(false)         // first in the list, as in every plugin
	s.health.SetStatus("DaguReachable", health.Unknown, "NotAskedYet", "Dagu has not been called yet")
	s.authz.Token = token
	s.catalog = catalog.Client{Token: token, HTTP: s.client}
	s.workflows = catalog.Cache[[]entity]{What: "workflows", TTL: workflowsTTL, Fetch: s.fetchWorkflows, Now: func() time.Time { return s.now() }}
	s.mux = http.NewServeMux()
	s.mux.HandleFunc("GET /_kigumi/manifest", s.handleManifest)
	s.mux.HandleFunc("GET /_kigumi/health", s.handleHealth)
	s.mux.Handle("GET /_kigumi/metrics", metrics.Handler())
	s.mux.HandleFunc("PUT /_kigumi/config", s.handleConfig)
	s.mux.HandleFunc("GET /_kigumi/cap/"+capability+"/workflows/{namespace}/{name}", s.handleDescribe)
	s.mux.HandleFunc("POST /_kigumi/cap/"+capability+"/workflows/{namespace}/{name}/runs", s.handleStart)
	s.mux.HandleFunc("PUT /_kigumi/cap/"+capability+"/workflows/{namespace}/{name}/triggers/{id}/suspended", s.handleSuspend)
	s.mux.HandleFunc("GET /_kigumi/cap/"+capability+"/runs", s.handleRuns)
	s.mux.HandleFunc("GET /_kigumi/cap/"+capability+"/runs/{id}", s.handleRun)
	s.mux.HandleFunc("GET /_kigumi/cap/"+capability+"/runs/{id}/log", s.handleRunLog)
	s.mux.HandleFunc("GET /_kigumi/cap/"+capability+"/runs/{id}/log/file", s.handleRunLogFile)
	s.mux.HandleFunc("GET /_kigumi/cap/"+capability+"/runs/{id}/steps/{step}/outputs", s.handleStepOutputs)
	s.mux.HandleFunc("POST /_kigumi/cap/"+capability+"/runs/{id}/actions", s.handleRunAction)
	s.mux.HandleFunc("GET /_kigumi/cap/"+validatorCapability+"/kinds", s.handleValidatedKinds)
	s.mux.HandleFunc("POST /_kigumi/cap/"+validatorCapability+"/validate", s.handleValidate)
	s.mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		writeError(w, http.StatusNotFound, "not_found", "no such endpoint")
	})
	return s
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

// applyConfig checks raw and makes it the current config.
func (s *server) applyConfig(raw []byte) error {
	c, err := readConfig(raw)
	if err != nil {
		return err
	}
	if c.labelsAnnotation == "" {
		c.labelsAnnotation = "kigumi/labels." + s.name
	}
	s.cfg.Store(c)
	s.authz.Reset()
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
	s.health.SetConfigured(s.cfg.Load() != nil)
	s.health.Write(w)
}

// observeDagu sets DaguReachable from a call to Dagu: its answer's status
// code, or the error when there was none. Dagu away is for admins: the
// plugin still serves, and says so on each Workflow (its Ready).
func (s *server) observeDagu(ctx context.Context, code int, err error) {
	if ctx.Err() == nil {
		// Reached or not, as the Workflows' Ready says: when that changes,
		// they are reported at once, not at the next round.
		down := err != nil || code == http.StatusUnauthorized || code == http.StatusForbidden || code >= 500
		if down {
			why := err
			if why == nil {
				why = fmt.Errorf("Dagu answered HTTP %d", code)
			}
			s.daguFailed.Store(&daguFailure{at: s.now(), err: why})
		} else {
			s.daguFailed.Store(nil)
		}
		if s.daguDown.Swap(down) != down {
			s.kickStatus(ctx)
		}
	}
	switch {
	case ctx.Err() != nil:
		// The caller gave up: nothing learned about Dagu.
	case err != nil:
		s.health.Set("DaguReachable", false, "Unreachable", "Dagu cannot be reached: "+err.Error())
	case code == http.StatusUnauthorized || code == http.StatusForbidden:
		s.health.Set("DaguReachable", false, "Refused", fmt.Sprintf("Dagu refused the plugin's token (HTTP %d): check tokenFile", code))
	case code >= 500:
		s.health.Set("DaguReachable", false, "Failing", fmt.Sprintf("Dagu answered HTTP %d", code))
	default:
		s.health.Set("DaguReachable", true, "Answered", "")
	}
}

// daguFailure is the latest call to Dagu that failed.
type daguFailure struct {
	at  time.Time
	err error
}

// labelsSchema is the schema of a set of Dagu run labels, described by desc.
func labelsSchema(desc string) map[string]any {
	return map[string]any{
		"description":          desc,
		"type":                 "object",
		"minProperties":        1,
		"maxProperties":        maxLabels,
		"propertyNames":        map[string]any{"pattern": labelKeyRE.String()},
		"additionalProperties": map[string]any{"type": "string", "minLength": 1},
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
		"description": "Starts catalog Workflows in Dagu, whose fields come from the DAG's params, and shows and acts on the runs of catalog entities",
		"title":       "Dagu",
		"provides":    []string{capability, validatorCapability},
		"requires":    []string{"catalog.v1"},
		"events": map[string]any{
			"subscribes": []string{catalog.EntityChanged},
			"provides":   []string{workflowruns.RunChanged}, // workflow.v1's own, for plugins
			"publishes": []map[string]any{
				{"type": s.runChangedType(), "visibility": "browser",
					"description": "A run of a Workflow was queued, started, waited, finished or was deleted; subject is the Workflow, or the entity the run was started for. Browsers ask for the runs again"},
				{"type": s.triggerChangedType(), "visibility": "browser",
					"description": "A Workflow's schedule was paused or resumed, in kigumi or in Dagu; subject is the Workflow. Browsers ask for it again"},
			},
		},
		"optional":      []string{"permission.v1", extensionCapability, "notify.v1", "entity-status.v1"},
		"notifications": topics,
		"permissions": []map[string]string{
			{"name": permRunStart, "description": "Start a run of a catalog Workflow. A run starting is checked again with context labels, target, fields and entities (see README)", "resource": "catalog-entity"},
			{"name": permTriggerManage, "description": "Pause and resume the schedule of a catalog Workflow's DAG", "resource": "catalog-entity"},
			{"name": workflowruns.PermRunRead, "description": "See the Dagu runs of a catalog entity", "resource": "catalog-entity"},
			{"name": workflowruns.PermLogRead, "description": "Read the logs of a Dagu run of a catalog entity", "resource": "catalog-entity"},
			{"name": workflowruns.PermRunStop, "description": "Stop a running Dagu run of a catalog entity, or cancel a queued one; checked with the run's context (see README)", "resource": "catalog-entity"},
			{"name": workflowruns.PermRunDelete, "description": "Delete a finished Dagu run of a catalog entity; checked with the run's context (see README)", "resource": "catalog-entity"},
		},
		"configSchema": map[string]any{
			"type":                 "object",
			"additionalProperties": false,
			"required":             []string{"url"},
			"properties": map[string]any{
				"url":          map[string]any{"type": "string", "pattern": "^https?://", "description": "Dagu's base URL, as kigumi reaches it"},
				"externalUrl":  map[string]any{"type": "string", "pattern": "^https?://", "description": "Dagu's address for users, when it differs from url; default url"},
				"tokenFile":    map[string]any{"type": "string", "minLength": 1, "description": "File with a Dagu API key, for starting, reading and acting on runs (operator role, developer to delete a run); read on every call, so it can be rotated in place"},
				"labels":       labelsSchema("Labels added to every run, 1 to 10"),
				"entityLabels": labelsSchema("The labels another entity's runs are found by, each a template such as \"{name}\" of the entity's fields; also what links a new run to the entity's page"),
				"kindLabels": map[string]any{
					"description":          "Labels for entities of one kind, by lowercase kind, in place of entityLabels; not workflow, whose runs are its DAG's",
					"type":                 "object",
					"additionalProperties": labelsSchema("Labels the runs of entities of this kind are found by"),
				},
				"labelsAnnotation": map[string]any{"type": "string", "minLength": 1, "maxLength": 253,
					"description": "The annotation by which an entity the labels of its kind do not fit gives its own values, as key=value pairs, such as service=legacy-receipts; default kigumi/labels.<plugin name>"},
				"match":          entitymatch.Schema("The entities whose runs are shown; components when not set. A Workflow's runs are shown when it matches too"),
				"refresh":        map[string]any{"type": "string", "minLength": 1, "description": "How often a caller may poll again for runs, as a Go duration, default 15s; 0s leaves the hint out"},
				"runningRefresh": map[string]any{"type": "string", "minLength": 1, "description": "The same while a run is queued, waiting or running, default 5s; 0s leaves the hint out"},
				"notify": map[string]any{
					"type":                 "object",
					"additionalProperties": false,
					"description":          "Notifications of finished runs, through notify.v1",
					"properties": map[string]any{
						"interval": map[string]any{"type": "string", "minLength": 2, "description": "How often Dagu is asked for finished runs, 5s to 10m; default 30s"},
						"lookback": map[string]any{"type": "string", "minLength": 2, "description": "Runs that started longer ago than this, 1h to 168h, are not told of; default 24h"},
						"starter":  map[string]any{"type": "boolean", "description": "Tell who started a run in kigumi how it went; default true"},
					},
				},
			},
		},
	}
}
