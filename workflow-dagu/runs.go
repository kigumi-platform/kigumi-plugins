package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/authz"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/workflowruns"
)

// The run operations of workflow.v1: the runs of an entity, one run with its
// steps, its logs and outputs, and what a user may do to it. A run is always
// seen through an entity, which the user must be able to read and hold
// workflow.run.read on, and the run must be one of that entity's, found by
// the entity's labels; any other run is not found, so a permission on one
// entity never reaches another's runs.

const (
	maxDaguAnswer = 8 << 20
	defaultLimit  = 20
	maxLimit      = 100
	maxCursor     = 1024

	// Limits of workflow.v1's schemas, which answers are cut to.
	maxTitle     = 500
	maxLabelPair = 1000
	maxStatus    = 100
	maxText      = 65536
	maxError     = 16384
	maxStepDesc  = 2000
	maxMapItems  = 100
	maxSteps     = 500
	maxHandlers  = 50
	maxDetails   = 50
	maxDepends   = 500
)

var (
	// refRE is a full entity ref, kind:namespace/name.
	refRE = regexp.MustCompile(`^([a-z][a-z0-9]*):([a-z0-9][a-z0-9._-]*)/([A-Za-z0-9][A-Za-z0-9._-]*)$`)
	// cursorRE is what Dagu's opaque page cursors are made of.
	cursorRE = regexp.MustCompile(`^[A-Za-z0-9_=+/-]+$`)
	// partRE is what a DAG's name and a run's id in Dagu are made of, and
	// so each half of a run's id here, "<dag>~<run id>".
	partRE = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,128}$`)
	// stepRE bounds a step's name, which is put in Dagu's paths, path-escaped.
	stepRE = regexp.MustCompile(`^[^/\x00-\x1f\x7f]{1,256}$`)
)

// runID is the id of run id of DAG dag: both halves are in it, so one id
// names the run in a single path segment.
func runID(dag, id string) string { return dag + "~" + id }

// parseRunID splits a run's id. Anything but two halves of the right form
// joined by a single ~ is not a run id here.
func parseRunID(s string) (dag, id string, ok bool) {
	dag, id, ok = strings.Cut(s, "~")
	return dag, id, ok && partRE.MatchString(dag) && partRE.MatchString(id)
}

// daguStatus is what a Dagu status means in workflow.v1: for a run, for a
// step, and the engine's word for display when it is not the same as the
// status's. It is the one table of them.
type daguStatus struct {
	run, step, label string
}

// daguStatuses are the statuses Dagu names a run or step with (statusLabel),
// by that name. Dagu's partially succeeded, rejected and aborted are told as
// failed and cancelled, with its word as the status's label. A word without
// a run status, such as skipped, is not one of a run.
var daguStatuses = map[string]daguStatus{
	"not_started":         {workflowruns.StatusQueued, workflowruns.StepNotStarted, "not started"},
	"queued":              {workflowruns.StatusQueued, workflowruns.StatusQueued, ""},
	"running":             {workflowruns.StatusRunning, workflowruns.StatusRunning, ""},
	"retrying":            {workflowruns.StatusRunning, workflowruns.StatusRunning, "retrying"},
	"waiting":             {workflowruns.StatusWaiting, workflowruns.StatusWaiting, ""},
	"succeeded":           {workflowruns.StatusSucceeded, workflowruns.StatusSucceeded, ""},
	"partially_succeeded": {workflowruns.StatusFailed, workflowruns.StatusFailed, "partially succeeded"},
	"failed":              {workflowruns.StatusFailed, workflowruns.StatusFailed, ""},
	"rejected":            {workflowruns.StatusCancelled, workflowruns.StatusCancelled, "rejected"},
	"aborted":             {workflowruns.StatusCancelled, workflowruns.StatusCancelled, "aborted"},
	"cancelled":           {workflowruns.StatusCancelled, workflowruns.StatusCancelled, ""},
	"skipped":             {"", workflowruns.StepSkipped, ""},
}

// word is Dagu's status word as the table has it: lowercase, with
// underscores.
func word(daguWord string) string {
	return strings.ReplaceAll(strings.ToLower(strings.TrimSpace(daguWord)), " ", "_")
}

// runStatus maps the status Dagu gave a run. A word this plugin does not
// know is failed, never succeeded, with the word as its label, and is
// logged once.
func (s *server) runStatus(daguWord string) (status, label string) {
	w := word(daguWord)
	if d, ok := daguStatuses[w]; ok && d.run != "" {
		return d.run, d.label
	}
	s.warnStatus("run", daguWord)
	return workflowruns.StatusFailed, clip(strings.TrimSpace(daguWord), maxStatus)
}

// stepStatus maps the status Dagu gave a step. A step with none has not
// been reached.
func (s *server) stepStatus(daguWord string) string {
	w := word(daguWord)
	if w == "" {
		return workflowruns.StepNotStarted
	}
	if d, ok := daguStatuses[w]; ok {
		return d.step
	}
	s.warnStatus("step", daguWord)
	return workflowruns.StatusFailed
}

func (s *server) warnStatus(what, daguWord string) {
	if _, seen := s.unknownStatus.LoadOrStore(daguWord, true); !seen {
		slog.Warn("Dagu gave a status this plugin does not know; it shows as failed", "kind", what, "status", daguWord)
	}
}

// daguTriggers map what Dagu says started a run to workflow.v1's trigger;
// anything else Dagu says is other, and nothing is left out.
var daguTriggers = map[string]string{
	"manual":    "manual",
	"scheduler": "schedule",
	"catchup":   "schedule",
	"retry":     "retry",
	"rerun":     "rerun",
	"webhook":   "api",
	"api":       "api",
}

func triggerOf(daguTrigger string) string {
	switch t := strings.ToLower(strings.TrimSpace(daguTrigger)); {
	case t == "":
		return ""
	case daguTriggers[t] != "":
		return daguTriggers[t]
	}
	return "other"
}

// activeWords are the statuses of a run that has not finished.
var activeWords = []string{"running", "queued", "waiting", "not_started", "retrying"}

// retryableWords are the statuses of a run that failed in some way, which
// retry runs again in place.
var retryableWords = []string{"failed", "aborted", "partially_succeeded", "rejected"}

// stateAllows is whether a run with Dagu status word w is in a state where
// action makes sense: stop while it runs or waits, cancel while it is
// queued, retry once it failed in some way, and run again or delete once it
// has finished.
func stateAllows(w, action string) bool {
	switch action {
	case workflowruns.ActionStop:
		return w == "running" || w == "waiting"
	case workflowruns.ActionCancel:
		return w == "queued"
	case workflowruns.ActionRetry:
		return slices.Contains(retryableWords, w)
	}
	return !slices.Contains(activeWords, w)
}

// offered is the actions the user may take on a run with Dagu status word
// daguWord now: those whose permission they hold and its state allows, in
// the contract's order.
func offered(daguWord string, perms map[string]bool) []string {
	w := word(daguWord)
	out := []string{}
	for _, a := range workflowruns.Actions {
		if perm, _ := workflowruns.Permission(a); perms[perm] && stateAllows(w, a) {
			out = append(out, a)
		}
	}
	return out
}

// runInfo is workflow.v1's RunInfo.
type runInfo struct {
	ID          string            `json:"id"`
	Status      string            `json:"status"`
	StatusLabel string            `json:"statusLabel,omitempty"`
	Title       string            `json:"title"`
	Workflow    string            `json:"workflow,omitempty"`
	Entity      string            `json:"entity,omitempty"`
	Params      map[string]string `json:"params,omitempty"`
	QueuedAt    string            `json:"queuedAt,omitempty"`
	StartedAt   string            `json:"startedAt,omitempty"`
	FinishedAt  string            `json:"finishedAt,omitempty"`
	StartedBy   string            `json:"startedBy,omitempty"`
	Trigger     string            `json:"trigger,omitempty"`
	Labels      map[string]string `json:"labels,omitempty"`
	Href        string            `json:"href,omitempty"`
	Actions     []string          `json:"actions"`
	Waits       []wait            `json:"waits,omitempty"`
}

// dagRun is a run as Dagu lists it, and the start of how it details it.
type dagRun struct {
	Name        string   `json:"name"`
	DAGRunID    string   `json:"dagRunId"`
	StatusLabel string   `json:"statusLabel"`
	QueuedAt    string   `json:"queuedAt"`
	StartedAt   string   `json:"startedAt"`
	FinishedAt  string   `json:"finishedAt"`
	TriggerType string   `json:"triggerType"`
	Labels      []string `json:"labels"`
	Params      string   `json:"params"` // when the list has them; else the run's details do
}

// info tells of r as workflow.v1 does, or false for a run whose name or id
// is not one this plugin can address.
func (s *server) info(ctx context.Context, c *config, r *dagRun, perms map[string]bool) (runInfo, bool) {
	if !partRE.MatchString(r.Name) || !partRE.MatchString(r.DAGRunID) {
		return runInfo{}, false
	}
	status, label := s.runStatus(r.StatusLabel)
	if skipped, _ := s.skips.get(runID(r.Name, r.DAGRunID)); skipped && word(r.StatusLabel) == "aborted" {
		label = skippedLabel
	}
	labels := labelMap(r.Labels)
	info := runInfo{
		ID: runID(r.Name, r.DAGRunID), Status: status, StatusLabel: label,
		// The Workflow's title would take a catalog read for every run, so
		// the run's title is the DAG's name.
		Title:    clip(r.Name, maxTitle),
		QueuedAt: dagTime(r.QueuedAt), StartedAt: dagTime(r.StartedAt), FinishedAt: dagTime(r.FinishedAt),
		Trigger: triggerOf(r.TriggerType),
		Href:    c.ExternalURL + "/dag-runs/" + url.PathEscape(r.Name) + "/" + url.PathEscape(r.DAGRunID),
		Actions: offered(r.StatusLabel, perms),
	}
	if len(labels) > 0 {
		info.Labels = labels
	}
	if labels[triggerLabel] != "" {
		info.Trigger = string(workflowruns.TriggerRepository) // a Workflow trigger's, which Dagu calls manual
	}
	if ns, name, ok := strings.Cut(labels[workflowLabel], "/"); ok && nameRE.MatchString(ns) && nameRE.MatchString(name) {
		info.Workflow = "workflow:" + ns + "/" + name
	} else if ws := s.workflowsOf(ctx, r.Name); len(ws) == 1 {
		// One the engine started itself, such as on a schedule: the
		// Workflow's when it is the only one that runs the DAG.
		info.Workflow = "workflow:" + namespace(&ws[0]) + "/" + ws[0].Metadata.Name
	}
	info.Entity = labelRef(labels[entityLabel])
	if ns, name, ok := strings.Cut(labels[startedByLabel], "/"); ok && nameRE.MatchString(ns) && nameRE.MatchString(name) {
		info.StartedBy = "user:" + ns + "/" + name
	}
	return info, true
}

// dagTime is a time Dagu sent, or "" for what it sends for one that has not
// come ("" or "-"), or that is not a time.
func dagTime(s string) string {
	if _, err := time.Parse(time.RFC3339, s); err != nil {
		return ""
	}
	return s
}

// labelMap turns Dagu's key=value labels into key to value, cut to what
// workflow.v1 takes; a label without = has the value "".
func labelMap(labels []string) map[string]string {
	m := make(map[string]string, len(labels))
	for _, l := range labels {
		if len(m) >= maxMapItems {
			break
		}
		k, v, _ := strings.Cut(l, "=")
		m[k] = clip(v, maxLabelPair)
	}
	return m
}

// clip cuts s to n characters.
func clip(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n])
}

// runScope is what every run operation starts from: the entity the run is
// seen through, as the user reads it and in full, and who asks.
type runScope struct {
	cfg      *config
	identity string
	ref      string
	e        *entity
	raw      json.RawMessage // the entity as the user reads it
	res      *authz.Resource
}

// authzCheck is perm on the entity, with the context of the action if any.
func authzCheck(sc *runScope, perm string, cx map[string]any) authz.Check {
	return authz.Check{Permission: perm, Resource: sc.res, Context: cx}
}

// caller checks what every run operation needs: a config and a user. On
// failure it has answered.
func (s *server) caller(w http.ResponseWriter, r *http.Request) (*config, string, bool) {
	c := s.cfg.Load()
	if c == nil {
		writeError(w, http.StatusServiceUnavailable, "not_configured", "the plugin has no config yet")
		return nil, "", false
	}
	identity := r.Header.Get("X-Kigumi-Identity")
	if identity == "" {
		writeError(w, http.StatusUnauthorized, "unauthenticated", "the call must be made for a user")
		return nil, "", false
	}
	return c, identity, true
}

// openScope reads the entity ref names as the user: one they may not read is
// not found. On failure it has answered.
func (s *server) openScope(w http.ResponseWriter, r *http.Request, c *config, identity, ref string) (*runScope, bool) {
	m := refRE.FindStringSubmatch(ref)
	if m == nil {
		writeError(w, http.StatusBadRequest, "bad_entity", "entity must be kind:namespace/name")
		return nil, false
	}
	e, raw, code, err := s.readEntity(r.Context(), identity, m[1], m[2], m[3])
	if err != nil {
		writeError(w, code, errorCode(code), err.Error())
		return nil, false
	}
	return &runScope{c, identity, m[0], e, raw, &authz.Resource{Type: "catalog-entity", Ref: m[0]}}, true
}

// readEntity reads an entity for the user: one they may not read is not
// found. It answers it as they read it.
func (s *server) readEntity(ctx context.Context, identity, kind, ns, name string) (*entity, json.RawMessage, int, error) {
	return s.entityOf(ctx, identity, kind+":"+ns+"/"+name)
}

// permit asks, in one call, whether the user holds each of perms on the
// entity. Permissions are all held when nobody provides permission.v1. On
// failure it has answered 503: a check that cannot be made denies.
func (s *server) permit(w http.ResponseWriter, r *http.Request, sc *runScope, perms ...string) (map[string]bool, bool) {
	checks := make([]authz.Check, len(perms))
	for i, p := range perms {
		checks[i] = authz.Check{Permission: p, Resource: sc.res}
	}
	allow, enforced, err := s.authz.Authorize(r.Context(), sc.identity, checks)
	if err != nil {
		slog.WarnContext(r.Context(), "permission check failed", "err", err)
		writeError(w, http.StatusServiceUnavailable, "permission_unavailable", "permissions cannot be checked")
		return nil, false
	}
	held := make(map[string]bool, len(perms))
	for i, p := range perms {
		held[p] = !enforced || allow[i]
	}
	return held, true
}

// require is permit with one permission the user must hold: otherwise it
// answers 403.
func (s *server) require(w http.ResponseWriter, r *http.Request, sc *runScope, need string, more ...string) (map[string]bool, bool) {
	held, ok := s.permit(w, r, sc, append([]string{need}, more...)...)
	if !ok {
		return nil, false
	}
	if !held[need] {
		writeError(w, http.StatusForbidden, "forbidden", "you do not hold "+need+" on this entity")
		return nil, false
	}
	return held, true
}

// query is the Dagu query that finds the entity's runs: ok is false when it
// has none here, and nothing may be asked, never every run.
//
// A Workflow of this engine has the runs of its DAG, spec.workflow, found by
// Dagu's name filter: not by labels, which a Workflow in another namespace,
// or one that runs another DAG, could share. Any other entity's runs are
// found by kindLabels for its kind or else entityLabels. Only an entity that
// match selects has runs here: a template such as "{name}" finds the runs of
// whatever entity has that name, so without match a group named like a
// component would show that component's runs.
func (s *server) runQuery(ctx context.Context, sc *runScope) (q url.Values, ok bool, err error) {
	engine, c, e := s.name, sc.cfg, sc.e
	if !s.selects(ctx, &c.match, e) {
		return nil, false, nil
	}
	if strings.EqualFold(e.Kind, "workflow") {
		eng, _ := e.Spec["engine"].(string)
		dag, _ := e.Spec["workflow"].(string)
		if eng != engine || !partRE.MatchString(dag) {
			return nil, false, nil
		}
		return url.Values{"name": {dag}}, true, nil
	}
	pairs, ok, err := c.findPairs(e)
	if !ok || err != nil {
		return nil, false, err
	}
	return url.Values{"labels": {strings.Join(pairs, ",")}}, true, nil
}

// findLabels are the labels the runs of an entity of kind, not a Workflow,
// are found by: kindLabels for it, else entityLabels.
func (c *config) findLabels(kind string) []label {
	if l := c.kindLabels[strings.ToLower(kind)]; l != nil {
		return l
	}
	return c.entityLabels
}

// isWorkflow is whether the entity is a Workflow, which is not what its
// runs are for.
func (sc *runScope) isWorkflow() bool { return strings.EqualFold(sc.e.Kind, "workflow") }

// runList is workflow.v1's RunList.
type runList struct {
	Items      []runInfo `json:"items"`
	NextCursor string    `json:"nextCursor,omitempty"`
	Refresh    *refresh  `json:"refresh,omitempty"`
}

// handleRuns serves listRuns: the entity's runs, newest first.
func (s *server) handleRuns(w http.ResponseWriter, r *http.Request) {
	c, identity, ok := s.caller(w, r)
	if !ok {
		return
	}
	q := r.URL.Query()
	limit := defaultLimit
	if l := q.Get("limit"); l != "" {
		n, err := strconv.Atoi(l)
		if err != nil || n < 1 || n > maxLimit {
			writeError(w, http.StatusBadRequest, "bad_limit", fmt.Sprintf("limit must be 1 to %d", maxLimit))
			return
		}
		limit = n
	}
	cursor := q.Get("cursor")
	if cursor != "" && (len(cursor) > maxCursor || !cursorRE.MatchString(cursor)) {
		writeError(w, http.StatusBadRequest, "bad_cursor", "malformed cursor")
		return
	}
	only, names, ok := runFilters(w, q)
	if !ok {
		return
	}
	statuses := q["status"]
	for _, st := range statuses {
		if _, known := daguStatusCodes[st]; !known || len(statuses) > len(daguStatusCodes) {
			writeError(w, http.StatusBadRequest, "bad_filter", "status must be queued, waiting, running, succeeded, failed or cancelled")
			return
		}
	}
	sc, ok := s.openScope(w, r, c, identity, q.Get("entity"))
	if !ok {
		return
	}
	// The actions are one check each of the permissions, for the whole list.
	perms, ok := s.require(w, r, sc, workflowruns.PermRunRead, workflowruns.PermRunStop, workflowruns.PermRunStart, workflowruns.PermRunDelete, permWaitUse)
	if !ok {
		return
	}
	q0, has, err := s.runQuery(r.Context(), sc)
	if err != nil {
		writeError(w, http.StatusUnprocessableEntity, "bad_label", err.Error())
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	ans := runList{Items: []runInfo{}, Refresh: c.hint()}
	if !has {
		writeJSON(w, http.StatusOK, ans)
		return
	}
	dq := maps.Clone(q0)
	if len(only) > 0 && dq.Get("name") == "" {
		// Only some Workflows' runs: those of their DAGs, which Dagu's name
		// filter narrows to when there is one; the runs are filtered again
		// below, as the filter matches part of a name.
		dags, known := s.dagsOf(r.Context(), only)
		if !known {
			// Not "no runs": whoever asks may keep the answer.
			writeError(w, http.StatusServiceUnavailable, "workflows_unavailable", "the catalog has not loaded every Workflow yet")
			return
		}
		if len(dags) == 0 {
			writeJSON(w, http.StatusOK, ans) // none this engine runs
			return
		}
		if len(dags) == 1 {
			dq.Set("name", dags[0])
		}
	}
	// Dagu filters by its status codes: each a run status is, ORed.
	for _, st := range statuses {
		for _, code := range daguStatusCodes[st] {
			dq.Add("status", code)
		}
	}
	dq.Set("limit", strconv.Itoa(limit))
	if cursor != "" {
		dq.Set("cursor", cursor)
	}
	// A Workflow's runs are listed from its DAG's own endpoint: the name
	// filter of the general list matches part of a name, so its pages would
	// hold runs of other DAGs.
	pinned := ""
	if sc.isWorkflow() {
		pinned = dq.Get("name")
	}
	var runs []dagRun
	var next string
	if pinned != "" {
		dq.Del("name")
		runs, next, err = s.daguListPath(r.Context(), c, "/api/v1/dag-runs/"+url.PathEscape(pinned), dq)
	} else {
		runs, next, err = s.daguList(r.Context(), c, dq)
	}
	if err != nil {
		slog.WarnContext(r.Context(), "cannot list Dagu runs", "err", err)
		writeError(w, http.StatusServiceUnavailable, "dagu_error", err.Error())
		return
	}
	s.learnSkips(r.Context(), c, runs)
	// Runs of another DAG are left out whatever Dagu answers.
	detailed := 0
	for i := range runs {
		if pinned != "" && runs[i].Name != pinned {
			continue
		}
		info, ok := s.info(r.Context(), c, &runs[i], perms)
		if !ok || len(only) > 0 && !slices.Contains(only, info.Workflow) || len(statuses) > 0 && !slices.Contains(statuses, info.Status) {
			continue
		}
		if len(names) > 0 {
			if info.Params, err = s.namedParams(r.Context(), c, &runs[i], names); err != nil {
				slog.WarnContext(r.Context(), "cannot read a Dagu run's params", "dag", runs[i].Name, "err", err)
				writeError(w, http.StatusServiceUnavailable, "dagu_error", err.Error())
				return
			}
		}
		// A waiting run's waits are in its details, which Dagu's list
		// leaves out: read for the first few of the page.
		if word(runs[i].StatusLabel) == "waiting" && detailed < waitingDetails {
			detailed++
			if nodes, params, err := s.runNodes(r.Context(), c, runs[i].Name, runs[i].DAGRunID); err == nil {
				info.Waits = waitsOf(nodes, params, s.canDecide(r.Context(), identity, sc, &runs[i], info.StartedBy, perms[permWaitUse]))
			}
		}
		ans.Items = append(ans.Items, info)
	}
	ans.NextCursor = next
	writeJSON(w, http.StatusOK, ans)
}

// daguStatusCodes are Dagu's codes of each run status, as its list's
// status filter takes them (Dagu 2.25: 0 not started, 1 running, 2 failed,
// 3 aborted, 4 succeeded, 5 queued, 6 partially succeeded, 7 waiting,
// 8 rejected), as daguStatuses maps their words.
var daguStatusCodes = map[string][]string{
	workflowruns.StatusQueued:    {"0", "5"},
	workflowruns.StatusRunning:   {"1"},
	workflowruns.StatusWaiting:   {"7"},
	workflowruns.StatusSucceeded: {"4"},
	workflowruns.StatusFailed:    {"2", "6"},
	workflowruns.StatusCancelled: {"3", "8"},
}

// The most Workflows and params a listRuns may name.
const (
	maxFilterWorkflows = 20
	maxFilterParams    = 10
)

// workflowRefRE is a Workflow's ref, workflow:namespace/name.
var workflowRefRE = regexp.MustCompile(`^workflow:[a-z0-9]([a-z0-9._-]{0,62}[a-z0-9])?/[a-z0-9]([a-z0-9._-]{0,62}[a-z0-9])?$`)

// runFilters reads listRuns' workflow and params. On failure it has
// answered.
func runFilters(w http.ResponseWriter, q url.Values) (only, names []string, ok bool) {
	only, names = q["workflow"], q["params"]
	if len(only) > maxFilterWorkflows || len(names) > maxFilterParams {
		writeError(w, http.StatusBadRequest, "bad_filter", fmt.Sprintf("at most %d workflows and %d params", maxFilterWorkflows, maxFilterParams))
		return nil, nil, false
	}
	for _, ref := range only {
		if !workflowRefRE.MatchString(ref) {
			writeError(w, http.StatusBadRequest, "bad_filter", "workflow must be a Workflow's ref, such as workflow:default/deploy")
			return nil, nil, false
		}
	}
	for _, n := range names {
		if len(n) > 64 || !paramNameRE.MatchString(n) {
			writeError(w, http.StatusBadRequest, "bad_filter", "params must be field names, such as VERSION")
			return nil, nil, false
		}
	}
	return only, names, true
}

// dagsOf are the DAGs of those of the Workflows refs this plugin runs. known
// is false while one of refs may be missing because the catalog has not read
// every source yet.
func (s *server) dagsOf(ctx context.Context, refs []string) (dags []string, known bool) {
	all, complete := s.workflows.Load(ctx)
	missing := map[string]bool{}
	for _, ref := range refs {
		missing[ref] = true
	}
	for _, e := range all {
		ref := "workflow:" + namespace(&e) + "/" + e.Metadata.Name
		if !slices.Contains(refs, ref) {
			continue
		}
		delete(missing, ref)
		if dag, _ := e.Spec["workflow"].(string); partRE.MatchString(dag) && !slices.Contains(dags, dag) {
			dags = append(dags, dag)
		}
	}
	return dags, complete || len(missing) == 0
}

// namedParams are the params names of run, read from its details when
// Dagu's list does not have them; nil when it has none of them.
func (s *server) namedParams(ctx context.Context, c *config, run *dagRun, names []string) (map[string]string, error) {
	raw := run.Params
	if raw == "" {
		var d struct {
			Details struct {
				Params string `json:"params"`
			} `json:"dagRunDetails"`
		}
		if err := s.daguRun(ctx, c, run.Name, run.DAGRunID, &d); err != nil {
			if errors.Is(err, errDaguNotFound) {
				return nil, nil // deleted meanwhile
			}
			return nil, err
		}
		raw = d.Details.Params
	}
	all := parseParams(raw)
	var out map[string]string
	for _, n := range names {
		if v, ok := all[n]; ok {
			if out == nil {
				out = map[string]string{}
			}
			out[n] = clip(strings.Trim(v, `"`), 1000)
		}
	}
	return out, nil
}

// daguList asks Dagu for runs with the query q.
func (s *server) daguList(ctx context.Context, c *config, q url.Values) ([]dagRun, string, error) {
	return s.daguListPath(ctx, c, "/api/v1/dag-runs", q)
}

// daguListPath is daguList for the list at path.
func (s *server) daguListPath(ctx context.Context, c *config, path string, q url.Values) ([]dagRun, string, error) {
	var out struct {
		DAGRuns    []dagRun `json:"dagRuns"`
		NextCursor string   `json:"nextCursor"`
	}
	if !q.Has("fromDate") {
		// Dagu lists only today's runs unless told from when.
		q = maps.Clone(q)
		q.Set("fromDate", "1")
	}
	if err := s.daguGet(ctx, c, path+"?"+q.Encode(), &out); err != nil {
		if errors.Is(err, errDaguNotFound) {
			err = errors.New("Dagu answered Not Found")
		}
		return nil, "", err
	}
	return out.DAGRuns, out.NextCursor, nil
}

// daguHasRun finds run id of dag among those the query q finds, with the
// labels Dagu has for it. A query that pins another DAG finds nothing, and
// Dagu is not asked.
func (s *server) daguHasRun(ctx context.Context, c *config, q url.Values, dag, id string) (*dagRun, bool, error) {
	if pinned := q.Get("name"); pinned != "" && pinned != dag {
		return nil, false, nil
	}
	lq := maps.Clone(q)
	lq.Set("name", dag)
	lq.Set("dagRunId", id)
	lq.Set("limit", "50")
	runs, _, err := s.daguList(ctx, c, lq)
	if err != nil {
		return nil, false, err
	}
	for i := range runs {
		if runs[i].Name == dag && runs[i].DAGRunID == id {
			return &runs[i], true, nil
		}
	}
	return nil, false, nil
}

// ownRun checks that the run the request names is one of the scope's
// entity's, which it must be found among by the entity's labels or, for a Workflow, its DAG: otherwise
// the run is not found, whoever asks. Dagu's list leaves a run out for a
// moment as it goes on after an approval, as daguRun tells, so it is asked
// again before that. On failure it has answered.
func (s *server) ownRun(w http.ResponseWriter, r *http.Request, sc *runScope, dag, id string) (*dagRun, bool) {
	q, has, err := s.runQuery(r.Context(), sc)
	if err != nil {
		writeError(w, http.StatusUnprocessableEntity, "bad_label", err.Error())
		return nil, false
	}
	var run *dagRun
	if has {
		mine := q.Get("name") == "" || q.Get("name") == dag // else it can't be there
		for try := 1; ; try++ {
			run, has, err = s.daguHasRun(r.Context(), sc.cfg, q, dag, id)
			if err != nil || has || !mine || try == daguRunTries {
				break
			}
			select {
			case <-r.Context().Done():
				return nil, false
			case <-time.After(daguRunWait):
			}
		}
		if err != nil {
			slog.WarnContext(r.Context(), "cannot look up the Dagu run", "dag", dag, "err", err)
			writeError(w, http.StatusServiceUnavailable, "dagu_error", err.Error())
			return nil, false
		}
	}
	if !has {
		writeError(w, http.StatusNotFound, "not_found", "no such run of this entity")
		return nil, false
	}
	return run, true
}

// runPath is where Dagu has the run.
func runPath(dag, id string) string {
	return "/api/v1/dag-runs/" + url.PathEscape(dag) + "/" + url.PathEscape(id)
}

// step is workflow.v1's Step.
type step struct {
	ID          string       `json:"id"`
	Name        string       `json:"name"`
	Status      string       `json:"status"`
	Description string       `json:"description,omitempty"`
	StartedAt   string       `json:"startedAt,omitempty"`
	FinishedAt  string       `json:"finishedAt,omitempty"`
	RetryCount  int          `json:"retryCount,omitempty"`
	Error       string       `json:"error,omitempty"`
	Depends     []string     `json:"depends,omitempty"`
	Outputs     bool         `json:"outputs,omitempty"`
	Detail      []stepDetail `json:"detail,omitempty"`
}

// stepDetail is workflow.v1's StepDetail.
type stepDetail struct {
	Label  string `json:"label"`
	Value  string `json:"value"`
	Format string `json:"format,omitempty"`
}

// daguNode is a node as Dagu answers it, the part read here. Paths on
// Dagu's host (logs, working directories) and executor settings are not
// read, so they are not passed on.
type daguNode struct {
	Step struct {
		Name        string `json:"name"`
		ID          string `json:"id"`
		Description string `json:"description"`
		Commands    []struct {
			Command string   `json:"command"`
			Args    []string `json:"args"`
		} `json:"commands"`
		Script          string                  `json:"script"`
		Output          string                  `json:"output"`
		Outputs         []struct{ Name string } `json:"outputs"`
		Call            string                  `json:"call"`
		Params          string                  `json:"params"`
		Depends         []string                `json:"depends"`
		InferredDepends []string                `json:"inferredDepends"`
		Preconditions   []struct {
			Condition string `json:"condition"`
			Eval      string `json:"eval"`
			Expected  string `json:"expected"`
		} `json:"preconditions"`
		TimeoutSec int           `json:"timeoutSec"`
		Approval   *daguApproval `json:"approval"`
	} `json:"step"`
	StatusLabel string `json:"statusLabel"`
	StartedAt   string `json:"startedAt"`
	FinishedAt  string `json:"finishedAt"`
	RetryCount  int    `json:"retryCount"`
	Error       string `json:"error"`
	// An approval gate's decision, once made.
	ApprovedAt      string            `json:"approvedAt"`
	ApprovalInputs  map[string]string `json:"approvalInputs"`
	RejectedAt      string            `json:"rejectedAt"`
	RejectionReason string            `json:"rejectionReason"`
	SubRuns         []struct {
		DAGRunID string `json:"dagRunId"`
		DAGName  string `json:"dagName"`
	} `json:"subRuns"`
}

// step tells of the node as workflow.v1 does. names maps the ids a DAG gives
// its steps to their names, which are what a step is addressed by here.
func (s *server) step(n *daguNode, names map[string]string) step {
	st := &n.Step
	out := step{
		ID: st.Name, Name: clip(st.Name, 500), Status: s.stepStatus(n.StatusLabel),
		Description: clip(st.Description, maxStepDesc),
		StartedAt:   dagTime(n.StartedAt), FinishedAt: dagTime(n.FinishedAt),
		RetryCount: max(0, n.RetryCount), Error: clip(n.Error, maxError),
		Outputs: len(st.Outputs) > 0 || st.Output != "",
	}
	seen := map[string]bool{}
	for _, d := range append(slices.Clone(st.Depends), st.InferredDepends...) {
		if name, ok := names[d]; ok {
			d = name
		}
		if !seen[d] && len(out.Depends) < maxDepends {
			seen[d] = true
			out.Depends = append(out.Depends, clip(d, 256))
		}
	}
	add := func(label, value, format string) {
		if value != "" && len(out.Detail) < maxDetails {
			out.Detail = append(out.Detail, stepDetail{label, clip(value, maxText), format})
		}
	}
	// A sub-run cannot be got as a run here, so it is told by name and id.
	for _, r := range n.SubRuns {
		if partRE.MatchString(r.DAGName) && partRE.MatchString(r.DAGRunID) {
			add("Sub-run", r.DAGName+" "+r.DAGRunID, "text")
		}
	}
	if st.ID != "" && st.ID != st.Name {
		add("Step id", st.ID, "text")
	}
	for _, c := range st.Commands {
		add("Command", shellLine(c.Command, c.Args), "code")
	}
	add("Script", st.Script, "code")
	add("Output variable", st.Output, "text")
	add("Calls", st.Call, "text")
	add("Call parameters", st.Params, "code")
	for _, c := range st.Preconditions {
		switch {
		case c.Expected != "" && c.Eval != "":
			add("Precondition", c.Eval+" == "+c.Expected, "text")
		case c.Expected != "":
			add("Precondition", c.Condition+" == "+c.Expected, "text")
		default:
			add("Precondition", c.Condition, "text")
		}
	}
	if st.TimeoutSec > 0 {
		add("Timeout", strconv.Itoa(st.TimeoutSec)+"s", "text")
	}
	return out
}

// shellLine writes a command line for reading, not for running: arguments
// with a space or a quote are quoted.
func shellLine(command string, args []string) string {
	parts := []string{command}
	for _, a := range args {
		if a == "" || strings.ContainsAny(a, " \t\n'\"\\$`") {
			a = "'" + strings.ReplaceAll(a, "'", `'\''`) + "'"
		}
		parts = append(parts, a)
	}
	return strings.Join(parts, " ")
}

// runDetail is workflow.v1's RunDetail.
type runDetail struct {
	runInfo
	Params    map[string]string `json:"params,omitempty"`
	Error     string            `json:"error,omitempty"`
	Approvals []approval        `json:"approvals,omitempty"`
	Logs      *runLogs          `json:"logs,omitempty"`
	Steps     []step            `json:"steps,omitempty"`
	Handlers  []step            `json:"handlers,omitempty"`
	Outputs   map[string]string `json:"outputs,omitempty"`
	Refresh   *refresh          `json:"refresh,omitempty"`
}

// runLogs says what logs the user may read and Dagu has.
type runLogs struct {
	Run   bool `json:"run"`
	Steps bool `json:"steps"`
}

// handleRun serves getRun: one of the entity's runs with its steps.
func (s *server) handleRun(w http.ResponseWriter, r *http.Request) {
	c, identity, ok := s.caller(w, r)
	if !ok {
		return
	}
	dag, id, ok := runOf(w, r)
	if !ok {
		return
	}
	sc, ok := s.openScope(w, r, c, identity, r.URL.Query().Get("entity"))
	if !ok {
		return
	}
	perms, ok := s.require(w, r, sc, workflowruns.PermRunRead, workflowruns.PermLogRead, workflowruns.PermRunStop, workflowruns.PermRunStart, workflowruns.PermRunDelete, permWaitUse)
	if !ok {
		return
	}
	if _, ok := s.ownRun(w, r, sc, dag, id); !ok {
		return
	}
	var raw struct {
		Details struct {
			dagRun
			Params        string             `json:"params"`
			Error         string             `json:"error"`
			Preconditions []daguPrecondition `json:"preconditions"`
			Nodes         []daguNode         `json:"nodes"`
			OnInit        *daguNode          `json:"onInit"`
			OnSuccess     *daguNode          `json:"onSuccess"`
			OnFailure     *daguNode          `json:"onFailure"`
			OnAbort       *daguNode          `json:"onAbort"`
			OnExit        *daguNode          `json:"onExit"`
			OnWait        *daguNode          `json:"onWait"`
		} `json:"dagRunDetails"`
	}
	base := runPath(dag, id)
	if err := s.daguRun(r.Context(), c, dag, id, &raw); err != nil {
		daguFailed(w, r, err)
		return
	}
	d := &raw.Details
	skipped := word(d.StatusLabel) == "aborted" && unmet(d.Preconditions) != ""
	if word(d.StatusLabel) == "aborted" {
		s.skips.put(runID(dag, id), skipped)
	}
	if skipped && d.Error == "" {
		d.Error = "Skipped, as a precondition said: " + unmet(d.Preconditions)
	}
	info, ok := s.info(r.Context(), c, &d.dagRun, perms)
	if !ok {
		// Dagu answered another run than the one asked for.
		writeError(w, http.StatusServiceUnavailable, "dagu_error", "malformed answer from Dagu")
		return
	}
	ans := runDetail{runInfo: info, Params: parseParams(d.Params), Error: clip(d.Error, maxError), Refresh: c.hint()}
	held := perms[permWaitUse]
	if len(waitsOf(d.Nodes, ans.Params, false)) > 0 {
		held = s.canDecide(r.Context(), identity, sc, &d.dagRun, info.StartedBy, held)
	}
	ans.Waits = waitsOf(d.Nodes, ans.Params, held)
	ans.Approvals = approvalsOf(d.Nodes)
	// What to review is a step's output: only for who may read them.
	if perms[workflowruns.PermLogRead] {
		for i := range ans.Waits {
			ans.Waits[i].Review = s.reviewOf(r.Context(), c, dag, id, ans.Waits[i].Step)
		}
	}
	names := map[string]string{}
	for i := range d.Nodes {
		if st := &d.Nodes[i].Step; st.ID != "" {
			names[st.ID] = st.Name
		}
	}
	for i := range d.Nodes {
		if len(ans.Steps) < maxSteps {
			ans.Steps = append(ans.Steps, s.step(&d.Nodes[i], names))
		}
	}
	// The handlers in the order they are told of, not a map's.
	for _, h := range []struct {
		title string
		n     *daguNode
	}{{"On init", d.OnInit}, {"On success", d.OnSuccess}, {"On failure", d.OnFailure}, {"On abort", d.OnAbort}, {"On exit", d.OnExit}, {"On wait", d.OnWait}} {
		if h.n != nil && h.n.Step.Name != "" && len(ans.Handlers) < maxHandlers {
			st := s.step(h.n, names)
			st.Detail = append([]stepDetail{{"Handler", h.title, "text"}}, st.Detail...)
			ans.Handlers = append(ans.Handlers, st)
		}
	}
	if perms[workflowruns.PermLogRead] {
		// Only a step that started has a log: a run skipped, or stopped
		// while queued, has none.
		started := slices.ContainsFunc(ans.Steps, func(st step) bool { return st.StartedAt != "" })
		ans.Logs = &runLogs{Run: true, Steps: started}
	}
	// Outputs are a bonus: a run without them, or a Dagu that cannot say,
	// still shows.
	var outs struct {
		Outputs map[string]any `json:"outputs"`
	}
	if s.daguGet(r.Context(), c, base+"/outputs", &outs) == nil {
		keys := make([]string, 0, len(outs.Outputs))
		for k := range outs.Outputs {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys[:min(len(keys), maxMapItems)] {
			if ans.Outputs == nil {
				ans.Outputs = map[string]string{}
			}
			ans.Outputs[k] = clip(text(outs.Outputs[k]), maxText)
		}
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, ans)
}

// text is a value Dagu reports as text: as it is when it is, else as JSON.
func text(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	b, err := json.Marshal(v)
	if err != nil {
		return ""
	}
	return string(b)
}

// paramNameRE is what a Dagu param's name is made of.
var paramNameRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// parseParams reads Dagu's params of a run, NAME=value pairs joined by
// spaces. A value with a space cannot be told from the next pair, so they
// are read only when every word is a NAME=value pair of a name seen once;
// otherwise the whole line is the one param "params", for display. No
// params are none. KIGUMI_SECRETS is left out: reading a run doesn't show
// where secrets are, which takes secrets.secret.discover on their store.
func parseParams(s string) map[string]string {
	fields := strings.Fields(s)
	if n := len(fields); n > 0 {
		fields = slices.DeleteFunc(fields, func(f string) bool { return strings.HasPrefix(f, paramSecrets+"=") })
		if len(fields) < n {
			s = strings.Join(fields, " ")
		}
	}
	if len(fields) == 0 {
		return nil
	}
	out := map[string]string{}
	for _, f := range fields {
		k, v, ok := strings.Cut(f, "=")
		if _, dup := out[k]; !ok || !paramNameRE.MatchString(k) || dup || len(out) >= maxMapItems {
			return map[string]string{"params": clip(s, maxText)}
		}
		out[k] = clip(v, maxText)
	}
	return out
}

// runOf reads the run id of the request's path: one that is not a run id
// here is not found, the same answer as a run that is not there. On failure
// it has answered.
func runOf(w http.ResponseWriter, r *http.Request) (dag, id string, ok bool) {
	dag, id, ok = parseRunID(r.PathValue("id"))
	if !ok {
		writeError(w, http.StatusNotFound, "not_found", "no such run of this entity")
	}
	return dag, id, ok
}

// handleStepOutputs serves getStepOutputs: the values one step of the run
// published.
func (s *server) handleStepOutputs(w http.ResponseWriter, r *http.Request) {
	c, identity, ok := s.caller(w, r)
	if !ok {
		return
	}
	dag, id, ok := runOf(w, r)
	if !ok {
		return
	}
	name := r.PathValue("step")
	if !stepRE.MatchString(name) {
		writeError(w, http.StatusBadRequest, "bad_step", "malformed step name")
		return
	}
	sc, ok := s.openScope(w, r, c, identity, r.URL.Query().Get("entity"))
	if !ok {
		return
	}
	// Outputs are read as logs are, and reading the run is needed too.
	held, ok := s.require(w, r, sc, workflowruns.PermRunRead, workflowruns.PermLogRead)
	if !ok {
		return
	}
	if !held[workflowruns.PermLogRead] {
		writeError(w, http.StatusForbidden, "forbidden", "you do not hold "+workflowruns.PermLogRead+" on this entity")
		return
	}
	if _, ok := s.ownRun(w, r, sc, dag, id); !ok {
		return
	}
	type value struct {
		Name  string `json:"name"`
		Value string `json:"value"`
	}
	var raw struct {
		Outputs        []value `json:"outputs"`
		OutputVariable *value  `json:"outputVariable"`
	}
	if err := s.daguGet(r.Context(), c, runPath(dag, id)+"/steps/"+url.PathEscape(name)+"/outputs", &raw); err != nil {
		daguFailed(w, r, err)
		return
	}
	outs := map[string]string{}
	all := raw.Outputs
	if v := raw.OutputVariable; v != nil && v.Name != "" {
		all = append([]value{*v}, all...)
	}
	for _, v := range all {
		if _, dup := outs[v.Name]; !dup && len(outs) < maxMapItems {
			outs[v.Name] = clip(v.Value, maxText)
		}
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{"outputs": outs})
}

// errDaguNotFound is a 404 from Dagu.
var errDaguNotFound = errors.New("Dagu has no such run or step")

// daguFailed answers a failed read from Dagu: Dagu's not found as such.
func daguFailed(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, errDaguNotFound) {
		writeError(w, http.StatusNotFound, "not_found", err.Error())
		return
	}
	slog.WarnContext(r.Context(), "cannot read from Dagu", "err", err)
	writeError(w, http.StatusServiceUnavailable, "dagu_error", err.Error())
}

// daguGet reads path from Dagu into v.
func (s *server) daguGet(ctx context.Context, c *config, path string, v any) error {
	body, err := s.daguRead(ctx, c, path, "application/json")
	if err != nil {
		return err
	}
	defer body.Close()
	if err := json.NewDecoder(io.LimitReader(body, maxDaguAnswer)).Decode(v); err != nil {
		return errors.New("malformed answer from Dagu")
	}
	return nil
}

// daguRun reads the details of a run Dagu's list has. As a run goes on after
// an approval, Dagu starts a new attempt of it, and until that has a status
// its details are not found: they are asked for again for a moment.
func (s *server) daguRun(ctx context.Context, c *config, dag, id string, v any) error {
	for try := 1; ; try++ {
		err := s.daguGet(ctx, c, runPath(dag, id), v)
		if !errors.Is(err, errDaguNotFound) || try == daguRunTries {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(daguRunWait):
		}
	}
}

// How often, and how far apart, daguRun asks.
const (
	daguRunTries = 5
	daguRunWait  = 100 * time.Millisecond
)

// daguRead asks Dagu for path with the configured key, and returns the body
// of an OK answer, which the caller closes.
func (s *server) daguRead(ctx context.Context, c *config, path, accept string) (io.ReadCloser, error) {
	resp, err := s.daguCall(ctx, c, http.MethodGet, path, accept, nil)
	if err != nil {
		return nil, err
	}
	switch {
	case resp.StatusCode == http.StatusOK:
		return resp.Body, nil
	case resp.StatusCode == http.StatusNotFound:
		resp.Body.Close()
		return nil, errDaguNotFound
	}
	defer resp.Body.Close()
	return nil, refusal(resp.StatusCode)
}

// refusal is the error for a status Dagu answered a call with that is not
// what the call wanted.
func refusal(status int) error {
	if status == http.StatusUnauthorized || status == http.StatusForbidden {
		return errors.New("Dagu refused the plugin's key")
	}
	return errors.New("Dagu answered " + http.StatusText(status))
}

// daguCall calls Dagu with the key in the token file, read on each call so
// it can be rotated in place. The caller closes the body.
func (s *server) daguCall(ctx context.Context, c *config, method, path, accept string, body io.Reader) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, c.URL+path, body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", accept)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.TokenFile != "" {
		tok, err := os.ReadFile(c.TokenFile)
		if err != nil {
			return nil, errors.New("cannot read the Dagu token file")
		}
		req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(string(tok)))
	}
	resp, err := s.client.Do(req)
	if err != nil {
		s.observeDagu(ctx, 0, err)
		return nil, errors.New("Dagu is unreachable")
	}
	s.observeDagu(ctx, resp.StatusCode, nil)
	return resp, nil
}
