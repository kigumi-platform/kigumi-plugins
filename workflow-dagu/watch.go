package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/catalog"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/core"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/store"
)

// Notifications about runs: the watcher asks Dagu, every notify.interval,
// for the runs that finished, and tells through notify.v1 who started each
// in kigumi and the teams of the Workflows that run its DAG.

// The topics this plugin sends notifications on, declared in its manifest.
const (
	topicFailed    = "run-failed"
	topicRecovered = "run-recovered"
	topicSucceeded = "run-succeeded"
	topicCancelled = "run-cancelled"
	topicWaiting   = "run-waiting"
)

var topics = []map[string]any{
	{"id": topicFailed, "title": "Workflow run failed", "description": "A workflow run you started, or of your team's workflows, failed"},
	{"id": topicRecovered, "title": "Workflow works again", "description": "A workflow of your team's succeeded after its last run failed"},
	{"id": topicSucceeded, "title": "Workflow run succeeded", "description": "A workflow run you started, or of your team's workflows, succeeded"},
	{"id": topicCancelled, "title": "Workflow run cancelled", "description": "A workflow run you started, or of your team's workflows, was stopped"},
	{"id": topicWaiting, "title": "Workflow run waits for approval", "description": "A run of your team's workflows waits at a step for someone to approve or reject it"},
	{"id": topicTrigger, "title": "Workflow paused or resumed", "description": "One of your team's workflows was paused or resumed in Dagu"},
}

const (
	// annotationNotify names who hears of a Workflow's runs, groups or
	// users, comma-separated; spec.owner when it is not set.
	annotationNotify = "kigumi/notify"
	// annotationNotifyOn is which runs they hear of: failed, recovered,
	// succeeded, cancelled, or finished for all; failed and recovered when
	// it is not set.
	annotationNotifyOn = "kigumi/notify-on"

	notifyPath   = "/_kigumi/cap/notify.v1/notifications"
	firstWatch   = 10 * time.Second
	workflowsTTL = time.Minute
	// catalogWait is how long after the plugin starts runs wait for the
	// catalog to read every source before they are told.
	catalogWait    = 2 * time.Minute
	maxRunPages    = 10
	runsPerPage    = 500
	maxNotifyLabel = 200
)

// outcomes of a finished run, as notify-on names them.
const (
	outcomeFailed    = "failed"
	outcomeRecovered = "recovered"
	outcomeSucceeded = "succeeded"
	outcomeCancelled = "cancelled"
	// outcomeSkipped is a run that did not start, which tells nobody.
	outcomeSkipped  = "skipped"
	outcomeFinished = "finished" // notify-on only: every outcome
)

var defaultNotifyOn = []string{outcomeFailed, outcomeRecovered}

// notifyConfig is the config's notify section.
type notifyConfig struct {
	// Interval is how often Dagu is asked for runs that finished.
	Interval string `json:"interval"`
	// Lookback is how far back a run may have started and still be told
	// when it finishes; longer runs are not.
	Lookback string `json:"lookback"`
	// Starter is whether who started a run in kigumi hears how it went.
	Starter *bool `json:"starter"`

	interval, lookback time.Duration
}

func (n *notifyConfig) read() error {
	var err error
	if n.interval, err = duration("notify.interval", n.Interval, 30*time.Second, 5*time.Second, 10*time.Minute); err != nil {
		return err
	}
	n.lookback, err = duration("notify.lookback", n.Lookback, 24*time.Hour, time.Hour, 7*24*time.Hour)
	return err
}

func (n *notifyConfig) starter() bool { return n.Starter == nil || *n.Starter }

func duration(field, s string, dflt, min, max time.Duration) (time.Duration, error) {
	if s == "" {
		return dflt, nil
	}
	d, err := time.ParseDuration(s)
	if err != nil || d < min || d > max {
		return 0, fmt.Errorf("invalid config: %s: a duration from %s to %s is required", field, min, max)
	}
	return d, nil
}

// watchState is what the watcher keeps between checks.
type watchState struct {
	// Since is when watching began: runs that finished before are not
	// told, so a first start does not tell of old runs.
	Since time.Time
	// Seen are the runs ("<dag>/<id>") told or passed over, by when they
	// finished, kept lookback.
	Seen map[string]time.Time
	// Last is each DAG's latest outcome, to tell when it recovers.
	Last map[string]string
	// Waits are the waits told ("<dag>/<id>/<step>@<since>"), kept while
	// they wait: a step pushed back and waiting again is told again.
	Waits map[string]bool
}

// watcher keeps the state, in memory and in the database.
type watcher struct {
	kept *store.Mirror

	mu    sync.Mutex
	state watchState
}

// How each part of the state is named in the table.
const (
	keptSince = "since"
	keptSeen  = "seen:"
	keptLast  = "last:"
	keptWait  = "wait:"
)

// load reads what is kept; the first time, watching begins now.
func (w *watcher) load(ctx context.Context, now time.Time) error {
	all, err := w.kept.Load(ctx)
	if err != nil {
		return err
	}
	st := watchState{Since: now.UTC(), Seen: map[string]time.Time{}, Last: map[string]string{}, Waits: map[string]bool{}}
	for k, v := range all {
		if k == keptSince {
			if st.Since, err = time.Parse(time.RFC3339Nano, v); err != nil {
				return fmt.Errorf("since when runs are watched: %w", err)
			}
		} else if run, ok := strings.CutPrefix(k, keptSeen); ok {
			at, err := time.Parse(time.RFC3339Nano, v)
			if err != nil {
				return fmt.Errorf("when run %s finished: %w", run, err)
			}
			st.Seen[run] = at
		} else if dag, ok := strings.CutPrefix(k, keptLast); ok {
			st.Last[dag] = v
		} else if wait, ok := strings.CutPrefix(k, keptWait); ok {
			st.Waits[wait] = true
		}
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	w.state = st
	return w.save(ctx)
}

// save keeps what changed; w.mu is held.
func (w *watcher) save(ctx context.Context) error {
	all := map[string]string{keptSince: w.state.Since.UTC().Format(time.RFC3339Nano)}
	for run, at := range w.state.Seen {
		all[keptSeen+run] = at.UTC().Format(time.RFC3339Nano)
	}
	for dag, outcome := range w.state.Last {
		all[keptLast+dag] = outcome
	}
	for wait := range w.state.Waits {
		all[keptWait+wait] = ""
	}
	return w.kept.Save(ctx, all)
}

// daguRun is what the watcher reads of a run Dagu lists.
type daguRun struct {
	Name        string   `json:"name"`
	ID          string   `json:"dagRunId"`
	Status      string   `json:"statusLabel"`
	StartedAt   string   `json:"startedAt"`
	FinishedAt  string   `json:"finishedAt"`
	TriggerType string   `json:"triggerType"`
	Labels      []string `json:"labels"`

	started, finished time.Time
	skipped           bool // an aborted run Dagu skipped (skips.go)
}

// finishedStatuses are Dagu's codes of runs that ended: failed, aborted,
// succeeded, partially succeeded and rejected.
var finishedStatuses = []string{"2", "3", "4", "6", "8"}

// outcome is what a finished run's status means to people.
func (r *daguRun) outcome() string {
	if r.skipped {
		return outcomeSkipped
	}
	switch r.Status {
	case "succeeded":
		return outcomeSucceeded
	case "aborted", "rejected":
		return outcomeCancelled
	}
	return outcomeFailed
}

// watch checks for finished runs until ctx ends.
func (s *server) watch(ctx context.Context) {
	t := time.NewTimer(firstWatch)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-s.watchKick:
			t.Stop()
		}
		if err := s.watchOnce(ctx); err != nil {
			slog.Warn("cannot check for finished workflow runs", "err", err)
		}
		interval := 30 * time.Second
		if c := s.cfg.Load(); c != nil {
			interval = c.Notify.interval
		}
		t.Reset(interval)
	}
}

// watchOnce tells of every run that finished since the last check, oldest
// first. A run that cannot be told now, such as while the catalog may not
// have read its Workflow yet, is tried at the next check.
func (s *server) watchOnce(ctx context.Context) error {
	c := s.cfg.Load()
	if c == nil || s.watcher == nil {
		return nil
	}
	// Without notify.v1, runs are passed over as they finish, so
	// installing it later does not tell of old ones. One that is down is
	// not that: its runs are told of once it is back.
	notifiers, err := s.providers(ctx, "notify.v1", "")
	if err != nil {
		return fmt.Errorf("whether notifications are installed: %w", err)
	}
	tell := len(notifiers) > 0
	now := s.now()
	runs, err := s.finishedRuns(ctx, c, now.Add(-c.Notify.lookback))
	if err != nil {
		return err
	}
	w := s.watcher
	w.mu.Lock()
	defer w.mu.Unlock()
	// Whether the catalog's Workflows are complete, read for the first run
	// told: until they are, a run's Workflow may be missing, and its teams
	// not told, or the wrong ones. Runs wait catalogWait after the plugin
	// starts, then are told with the Workflows the catalog has.
	asked, complete := false, false
	for i := range runs {
		r := &runs[i]
		key := r.Name + "/" + r.ID
		if _, ok := w.state.Seen[key]; ok {
			continue
		}
		if r.Status == "aborted" {
			skipped, err := s.skippedRun(ctx, c, r.Name, r.ID)
			if err != nil {
				slog.Warn("cannot tell whether a workflow run was skipped", "dag", r.Name, "run", r.ID, "err", err)
				break // in order: this one and those after it at the next check
			}
			r.skipped = skipped
		}
		outcome := r.outcome()
		if tell && outcome != outcomeSkipped && !r.finished.Before(w.state.Since) {
			told := outcome
			if outcome == outcomeSucceeded && w.state.Last[r.Name] == outcomeFailed {
				told = outcomeRecovered
			}
			if !asked {
				_, complete = s.workflows.Load(ctx)
				asked = true
				if !complete && !s.now().Before(s.started.Add(catalogWait)) {
					slog.Warn("the catalog has not read every source yet; telling of workflow runs with the workflows it has")
				}
			}
			if !complete && s.now().Before(s.started.Add(catalogWait)) {
				slog.Info("waiting for the catalog to read every source before telling of workflow runs")
				break // in order: this one and those after it at the next check
			}
			if err := s.tellRun(ctx, c, r, told); err != nil {
				slog.Warn("cannot tell of a workflow run", "dag", r.Name, "run", r.ID, "err", err)
				break // in order: this one and those after it at the next check
			}
		}
		w.state.Seen[key] = r.finished
		s.reportRun(ctx, r)
		if outcome != outcomeCancelled && outcome != outcomeSkipped {
			w.state.Last[r.Name] = outcome
		}
	}
	for key, at := range w.state.Seen {
		if at.Before(now.Add(-c.Notify.lookback - time.Hour)) {
			delete(w.state.Seen, key)
		}
	}
	if tell && s.workflowsKnown(ctx) {
		s.tellWaits(ctx, c, now, w)
	}
	// What was told is kept though the plugin is stopping.
	keep, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	return w.save(keep)
}

// finishedRuns asks Dagu for the runs that started since from and ended,
// oldest finished first.
func (s *server) finishedRuns(ctx context.Context, c *config, from time.Time) ([]daguRun, error) {
	runs, err := s.listRuns(ctx, c, from, finishedStatuses)
	if err != nil {
		return nil, err
	}
	out := slices.DeleteFunc(runs, func(r daguRun) bool { return r.started.IsZero() || r.finished.IsZero() })
	slices.SortStableFunc(out, func(a, b daguRun) int { return a.finished.Compare(b.finished) })
	return out, nil
}

// listRuns asks Dagu for the runs that started since from, of statuses
// (Dagu's codes; nil for all), with their times read: finished is zero for
// a run not finished.
func (s *server) listRuns(ctx context.Context, c *config, from time.Time, statuses []string) ([]daguRun, error) {
	var out []daguRun
	cursor := ""
	for range maxRunPages {
		q := url.Values{"fromDate": {strconv.FormatInt(from.Unix(), 10)}, "limit": {strconv.Itoa(runsPerPage)}}
		if statuses != nil {
			q["status"] = statuses
		}
		if cursor != "" {
			q.Set("cursor", cursor)
		}
		var page struct {
			DAGRuns    []daguRun `json:"dagRuns"`
			NextCursor string    `json:"nextCursor"`
		}
		code, msg, err := s.dagu(ctx, c, http.MethodGet, "/api/v1/dag-runs?"+q.Encode(), nil, &page)
		switch {
		case err != nil:
			return nil, fmt.Errorf("Dagu is unreachable: %w", err)
		case code != http.StatusOK:
			return nil, fmt.Errorf("Dagu answered %d: %s", code, msg)
		}
		for _, r := range page.DAGRuns {
			r.started, _ = time.Parse(time.RFC3339, r.StartedAt)
			r.finished, _ = time.Parse(time.RFC3339, r.FinishedAt)
			if r.Name != "" && r.ID != "" {
				out = append(out, r)
			}
		}
		if page.NextCursor == "" {
			break
		}
		cursor = page.NextCursor
	}
	return out, nil
}

// tellRun sends one notification of r: to who started it in kigumi, and to
// the teams of each Workflow running its DAG that hear of this outcome.
func (s *server) tellRun(ctx context.Context, c *config, r *daguRun, outcome string) error {
	workflows := s.workflowsOf(ctx, r.Name)
	if from := startedFrom(c, workflows, r.Labels); len(from) > 0 {
		workflows = from
	}
	var to []string
	starter := runLabel(r.Labels, startedByLabel)
	if starter != "" && c.Notify.starter() {
		to = append(to, "user:"+starter)
	}
	for _, e := range workflows {
		if hears(e, outcome) {
			to = append(to, teams(&e)...)
		}
	}
	slices.Sort(to)
	to = slices.Compact(to)
	if len(to) == 0 {
		return nil
	}

	what := r.Name
	var link string
	labels := map[string]string{"dag": r.Name, "status": r.Status}
	if len(workflows) > 0 {
		e := &workflows[0]
		what = e.Metadata.Name
		if e.Metadata.Title != "" {
			what = e.Metadata.Title
		}
		labels["workflow"] = "workflow:" + namespace(e) + "/" + e.Metadata.Name
		link = s.runPage(ctx, e, r)
	}
	for _, l := range r.Labels {
		k, v, ok := strings.Cut(l, "=")
		if ok && len(labels) < maxLabels && notifyLabelKeyRE.MatchString(k) && v != "" && len(v) <= maxNotifyLabel && labels[k] == "" {
			labels[k] = v
		}
	}
	title, severity := what+" "+map[string]string{
		outcomeFailed: "failed", outcomeRecovered: "works again", outcomeSucceeded: "succeeded", outcomeCancelled: "was cancelled",
	}[outcome], "info"
	if r.Status == "rejected" {
		title = what + " was rejected"
	}
	if outcome == outcomeFailed {
		severity = "warning"
	}
	by := "Started in Dagu"
	switch {
	case starter != "":
		by = "Started by " + strings.TrimPrefix(starter, "default/")
	case r.TriggerType == "scheduler" || r.TriggerType == "catchup":
		by = "Started by its schedule in Dagu"
	}
	if r.Status == "partially_succeeded" {
		by += "; some steps failed"
	}
	body := by + ", took " + took(r.finished.Sub(r.started)) + ".\nRun " + r.ID + " of " + r.Name + "."
	topic := map[string]string{outcomeFailed: topicFailed, outcomeRecovered: topicRecovered, outcomeSucceeded: topicSucceeded, outcomeCancelled: topicCancelled}[outcome]
	return s.notify(ctx, map[string]any{"to": to, "topic": topic, "title": title, "body": body, "link": link,
		"severity": severity, "dedupeKey": r.Name + "/" + r.ID, "labels": labels})
}

// startedFrom are the Workflows of several running one DAG that a run was
// started for: those whose labels (the config's) it has. A run started
// otherwise, such as on Dagu's schedule, has none of them.
func startedFrom(c *config, workflows []entity, labels []string) []entity {
	var out []entity
	for _, e := range workflows {
		sel, ok, err := selector(c.labels, &e)
		if err != nil || !ok {
			continue
		}
		if !slices.ContainsFunc(strings.Split(sel, ","), func(pair string) bool { return !slices.Contains(labels, pair) }) {
			out = append(out, e)
		}
	}
	return out
}

// notifyLabelKeyRE is notify.v1's rule for label keys.
var notifyLabelKeyRE = regexp.MustCompile(`^[a-z][a-z0-9.-]{0,62}$`)

// took says how long, to the second.
func took(d time.Duration) string {
	d = d.Round(time.Second)
	if d < time.Second {
		return "under a second"
	}
	return d.String()
}

// runLabel is the value of a run's key=value label, "" without it.
func runLabel(labels []string, key string) string {
	for _, l := range labels {
		if k, v, ok := strings.Cut(l, "="); ok && k == key {
			return v
		}
	}
	return ""
}

// hears reports whether e's teams hear of outcome: a recovery counts as a
// success too.
func hears(e entity, outcome string) bool {
	on := defaultNotifyOn
	if v := e.Metadata.Annotations[annotationNotifyOn]; v != "" {
		on = list(v)
	}
	return slices.Contains(on, outcome) || slices.Contains(on, outcomeFinished) ||
		outcome == outcomeRecovered && slices.Contains(on, outcomeSucceeded)
}

// teams are who hears of e's runs: kigumi/notify, else its owner. A bare
// name is a group in e's namespace.
func teams(e *entity) []string {
	names := list(e.Metadata.Annotations[annotationNotify])
	if len(names) == 0 {
		if o, _ := e.Spec["owner"].(string); o != "" {
			names = []string{o}
		}
	}
	var out []string
	for _, n := range names {
		switch {
		case strings.HasPrefix(n, "group:") || strings.HasPrefix(n, "user:"):
			if !strings.Contains(n, "/") {
				kind, name, _ := strings.Cut(n, ":")
				n = kind + ":" + namespace(e) + "/" + name
			}
		case strings.Contains(n, ":"):
			continue // not someone to tell
		default:
			n = "group:" + namespace(e) + "/" + n
		}
		out = append(out, n)
	}
	return out
}

func list(s string) []string {
	var out []string
	for _, v := range strings.Split(s, ",") {
		if v = strings.TrimSpace(v); v != "" {
			out = append(out, v)
		}
	}
	return out
}

// workflowsOf are the Workflows this plugin runs dag for, by ref, read
// from the catalog at most every workflowsTTL.
func (s *server) workflowsOf(ctx context.Context, dag string) []entity {
	all, _ := s.workflows.Load(ctx)
	var out []entity
	for _, e := range all {
		if e.Spec["workflow"] == dag {
			out = append(out, e)
		}
	}
	slices.SortFunc(out, func(a, b entity) int {
		return strings.Compare(namespace(&a)+"/"+a.Metadata.Name, namespace(&b)+"/"+b.Metadata.Name)
	})
	return out
}

// workflowsKnown is whether workflowsOf can be acted on: the catalog has
// read every source, or catalogWait went by since the plugin started.
func (s *server) workflowsKnown(ctx context.Context) bool {
	_, complete := s.workflows.Load(ctx)
	return complete || !s.now().Before(s.started.Add(catalogWait))
}

// fetchWorkflows reads the catalog's Workflows this plugin runs.
func (s *server) fetchWorkflows(ctx context.Context) ([]entity, bool, error) {
	var out []entity
	complete, err := s.catalog.List(ctx, catalog.Query{Kind: "workflow"}, "", func(b json.RawMessage) {
		var e entity
		if err := json.Unmarshal(b, &e); err != nil {
			slog.Warn("ignoring a workflow that cannot be read", "err", err)
			return
		}
		if e.Spec["engine"] == s.name {
			out = append(out, e)
		}
	})
	return out, complete, err
}

// runPage is where the run shows in kigumi: on the Workflow's Runs tab,
// else the Workflow's page; "" without a catalog page.
func (s *server) runPage(ctx context.Context, e *entity, r *daguRun) string {
	c := &call{}
	if tab := s.runsTab(ctx, c, e); tab != "" {
		return tab + s.runFragment(r.Name, r.ID)
	}
	catalog, _ := s.providers(ctx, "catalog.v1", "")
	if len(catalog) == 0 || catalog[0].Mount == "" {
		return ""
	}
	return strings.TrimRight(catalog[0].Mount, "/") + "/workflow/" + namespace(e) + "/" + e.Metadata.Name
}

// providers are capability's providers, those that are down too, that the
// person identity is may access; all when it is "". None installed is none.
func (s *server) providers(ctx context.Context, capability, identity string) ([]core.Provider, error) {
	return s.calls().Providers(ctx, capability, identity)
}

// notify sends one notification through notify.v1.
func (s *server) notify(ctx context.Context, n map[string]any) error {
	resp, err := s.calls().Do(ctx, core.Request{Method: http.MethodPost, Path: core.Path("notify.v1", "", "/notifications"), Body: n})
	if err != nil {
		return err
	}
	switch {
	case resp.Status == http.StatusAccepted:
		return nil
	case resp.Status == http.StatusTooManyRequests || resp.Status >= 500:
		return fmt.Errorf("notify.v1 answered %d", resp.Status)
	}
	// Refused for good, such as a group the catalog does not have: told
	// as far as it goes.
	slog.Warn("notify.v1 refused a notification", "status", resp.Status, "topic", n["topic"], "to", n["to"])
	return nil
}
