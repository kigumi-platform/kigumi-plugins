package main

import (
	"cmp"
	"context"
	"encoding/json"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/events"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/logs"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/workflowruns"
)

// Live runs: one watcher asks Dagu for the runs it has, often while one is
// queued, waiting or running and seldom otherwise, and publishes through
// core's event hub that a run changed (workflow.v1's
// <plugin>.run.changed.v1), once for its Workflow and once for the entity
// it was started for, to the people likely watching: the Workflow's team,
// who started the run and the entity's owner. Browsers then ask for the
// runs as they would anyway, so what they see stays behind its
// permission; they still ask every minute or so, in case an event was
// lost. A run that finishes has the finished runs told of at once, rather
// than at the next notify.interval. A schedule paused or resumed,
// anywhere, is published as <plugin>.trigger.changed.v1 the same way.

const (
	liveActive = 2 * time.Second  // between asks while a run is not finished
	liveIdle   = 15 * time.Second // between asks otherwise
	// liveWindow is how far back runs are asked for: a run that started
	// longer ago is followed while it is not finished.
	liveWindow = time.Hour
	// entityLabel names the entity a run was started for, as
	// kind/namespace/name, lowercase: what its events are about. It is
	// not the operator's to set.
	entityLabel = "kigumi-entity"
	ownersTTL   = time.Minute
)

// finishedLabels are Dagu's status labels of runs that ended.
var finishedLabels = []string{"succeeded", "failed", "aborted", "partially_succeeded", "rejected"}

func finished(status string) bool { return slices.Contains(finishedLabels, status) }

// runChanged and triggerChangedType are the event types this plugin
// publishes.
func (s *server) runChangedType() string     { return s.name + ".run.changed.v1" }
func (s *server) triggerChangedType() string { return s.name + ".trigger.changed.v1" }

// liveRun is what the watcher saw last of a run.
type liveRun struct {
	status  string
	started time.Time
}

// live is the run watcher's state.
type live struct {
	mu     sync.Mutex
	known  map[string]liveRun // "<dag>/<id>" -> as seen last
	primed bool               // known holds a first look, told of nothing
	owners map[string]ownerOf // entity ref -> its owners, for to
	kick   chan struct{}
}

type ownerOf struct {
	to []string
	at time.Time
}

func newLive() *live {
	return &live{known: map[string]liveRun{}, owners: map[string]ownerOf{}, kick: make(chan struct{}, 1)}
}

// kickRuns has the watcher ask Dagu at once, as after a run started or was
// acted on.
func (s *server) kickRuns() {
	if s.live == nil {
		return
	}
	select {
	case s.live.kick <- struct{}{}:
	default:
	}
}

// kickStatus has the Workflows' status reported again at once, in the
// trace of ctx: the request or change that asked for it.
func (s *server) kickStatus(ctx context.Context) {
	if tp := logs.TraceParent(ctx); tp != "" {
		s.statusTrace.Store(&tp) // the latest asking: one pass serves them all
	}
	select {
	case s.statusKick <- struct{}{}:
	default:
	}
}

// kickWatch has the finished runs told of at once.
func (s *server) kickWatch() {
	select {
	case s.watchKick <- struct{}{}:
	default:
	}
}

// watchRuns follows Dagu's runs until ctx ends.
func (s *server) watchRuns(ctx context.Context) {
	for {
		active, err := s.lookAtRuns(ctx)
		if err != nil {
			slog.Debug("cannot follow workflow runs", "err", err)
		}
		wait := liveIdle
		if active {
			wait = liveActive
		}
		select {
		case <-ctx.Done():
			return
		case <-s.live.kick:
		case <-time.After(wait):
		}
	}
}

// lookAtRuns asks Dagu for the runs and tells of those that changed since
// the last look; active is whether any is not finished.
func (s *server) lookAtRuns(ctx context.Context) (active bool, err error) {
	c := s.cfg.Load()
	if c == nil {
		return false, nil
	}
	l := s.live
	l.mu.Lock()
	primed := l.primed
	l.mu.Unlock()
	if primed && !s.workflowsKnown(ctx) {
		// Told now, a run would be of no Workflow: its change waits for the
		// catalog.
		return true, nil
	}
	from := s.now().Add(-liveWindow)
	l.mu.Lock()
	for _, r := range l.known {
		if !finished(r.status) && r.started.Before(from) && !r.started.IsZero() {
			from = r.started
		}
	}
	l.mu.Unlock()
	runs, err := s.listRuns(ctx, c, from, nil)
	if err != nil {
		return false, err
	}
	seen := make(map[string]liveRun, len(runs))
	var changed, ended []daguRun
	statuses := map[string]int{}
	l.mu.Lock()
	for _, r := range runs {
		key := r.Name + "/" + r.ID
		seen[key] = liveRun{status: r.Status, started: r.started}
		if !finished(r.Status) {
			active = true
			status, _ := s.runStatus(r.Status)
			statuses[status]++
		}
		old, ok := l.known[key]
		if l.primed && (!ok || old.status != r.Status) {
			changed = append(changed, r)
			// A run new to the watcher, or one retried in place, started;
			// one that ended since the last look finished. The first look
			// counts nothing: it saw runs from before the plugin started.
			if !ok || finished(old.status) && !finished(r.Status) {
				trigger := triggerOf(r.TriggerType)
				if labelMap(r.Labels)[triggerLabel] != "" {
					trigger = string(workflowruns.TriggerRepository)
				}
				workflowruns.RunStarted(workflowruns.Trigger(trigger))
			}
			if finished(r.Status) && (!ok || !finished(old.status)) {
				ended = append(ended, r)
			}
		}
	}
	workflowruns.SetActive(statuses)
	var gone []daguRun
	if l.primed {
		for key, old := range l.known {
			if _, ok := seen[key]; !ok && !old.started.Before(from) {
				dag, id, _ := strings.Cut(key, "/")
				gone = append(gone, daguRun{Name: dag, ID: id}) // deleted
			}
		}
	}
	l.known, l.primed = seen, true
	l.mu.Unlock()
	tell := false
	var evs []events.Event
	for i := range changed {
		if changed[i].Status == "aborted" {
			// Learnt before it is told of, so a page that asks again shows it
			// skipped; Dagu not saying is learnt when the run is looked at.
			s.skippedRun(ctx, c, changed[i].Name, changed[i].ID)
		}
		evs = append(evs, s.runEvents(ctx, c, &changed[i])...)
		tell = tell || finished(changed[i].Status)
	}
	for i := range gone {
		evs = append(evs, s.runEvents(ctx, c, &gone[i])...)
	}
	for i := range ended {
		s.countFinished(ctx, c, &ended[i])
	}
	if len(evs) > 0 {
		s.events.Publish(evs...)
	}
	if tell {
		s.kickWatch()
	}
	return active, nil
}

// countFinished counts r, which finished since the last look. An aborted
// run is asked whether it was skipped, learnt above already; one Dagu
// cannot tell of counts as cancelled.
func (s *server) countFinished(ctx context.Context, c *config, r *daguRun) {
	status, _ := s.runStatus(r.Status)
	skipped := false
	if word(r.Status) == "aborted" {
		skipped, _ = s.skippedRun(ctx, c, r.Name, r.ID)
	}
	var took time.Duration
	if !r.started.IsZero() && !r.finished.IsZero() {
		took = r.finished.Sub(r.started)
	}
	workflowruns.RunFinished(status, skipped, took)
}

// runEvents are r's events: one for each Workflow it is a run of and one
// for the entity it was started for, each to who is likely watching.
func (s *server) runEvents(ctx context.Context, c *config, r *daguRun) []events.Event {
	workflows := s.workflowsOf(ctx, r.Name)
	if from := startedFrom(c, workflows, r.Labels); len(from) > 0 {
		workflows = from
	}
	var to []string
	var by string
	if starter := runLabel(r.Labels, startedByLabel); starter != "" {
		by = "user:" + starter
		to = append(to, by)
	}
	for i := range workflows {
		to = append(to, teams(&workflows[i])...)
	}
	subjects := make([]string, 0, len(workflows)+1)
	for i := range workflows {
		subjects = append(subjects, workflowRef(&workflows[i]))
	}
	if ref := labelRef(runLabel(r.Labels, entityLabel)); ref != "" {
		subjects = append(subjects, ref)
		to = append(to, s.ownersOf(ctx, ref)...)
	}
	// For plugins, workflow.v1's own event, whoever watches: the
	// entity's, else its Workflow's.
	data := workflowruns.RunChangedData{Run: runID(r.Name, r.ID), Entity: labelRef(runLabel(r.Labels, entityLabel)), StartedBy: by}
	for i := range workflows[:min(len(workflows), maxEventWorkflows)] {
		data.Workflows = append(data.Workflows, workflowRef(&workflows[i]))
	}
	out := []events.Event{{Type: workflowruns.RunChanged, Subject: cmp.Or(append([]string{data.Entity}, data.Workflows...)...), Data: data}}
	// For browsers, the engine's own, to who is likely watching.
	slices.Sort(to)
	to = slices.Compact(to)
	if len(to) == 0 {
		return out
	}
	to = to[:min(len(to), maxEventTo)]
	for _, sub := range subjects {
		out = append(out, events.Event{Type: s.runChangedType(), Subject: sub, To: to})
	}
	return out
}

// maxEventTo is core's limit of who one event is to.
const maxEventTo = 500

// maxEventWorkflows is how many Workflows workflow.run.changed.v1 names.
const maxEventWorkflows = 20

// triggerChanged publishes that dag was paused or resumed in Dagu, for
// each Workflow that runs it, to its team.
func (s *server) triggerChanged(ctx context.Context, dag string) {
	var evs []events.Event
	for _, e := range s.workflowsOf(ctx, dag) {
		if to := teams(&e); len(to) > 0 {
			evs = append(evs, events.Event{Type: s.triggerChangedType(), Subject: workflowRef(&e), To: to})
		}
	}
	if len(evs) > 0 {
		s.events.PublishContext(ctx, evs...)
	}
}

// entityLabelValue is the entityLabel of a run started for ref, "" when
// Dagu's label rules cannot hold it.
func entityLabelValue(ref string) string {
	kind, rest, ok := strings.Cut(ref, ":")
	ns, name, ok2 := strings.Cut(rest, "/")
	if !ok || !ok2 {
		return ""
	}
	v := strings.ToLower(kind + "/" + ns + "/" + name)
	if len(v) > maxLabelValue || !labelValueRE.MatchString(v) {
		return ""
	}
	return v
}

// labelRef is the entity ref of an entityLabel value, "" for none.
func labelRef(v string) string {
	parts := strings.Split(v, "/")
	if len(parts) != 3 || parts[0] == "" || parts[1] == "" || parts[2] == "" {
		return ""
	}
	return parts[0] + ":" + parts[1] + "/" + parts[2]
}

// ownersOf are who owns the entity ref, as teams names them, read from the
// catalog at most every ownersTTL.
func (s *server) ownersOf(ctx context.Context, ref string) []string {
	l := s.live
	l.mu.Lock()
	o, ok := l.owners[ref]
	l.mu.Unlock()
	if ok && s.now().Sub(o.at) < ownersTTL {
		return o.to
	}
	raw, err := s.catalog.ReadAsPlugin(ctx, ref)
	var to []string
	if err == nil {
		var e entity
		if json.Unmarshal(raw, &e) == nil {
			to = owners(&e)
		}
	}
	l.mu.Lock()
	if len(l.owners) > 10000 {
		clear(l.owners)
	}
	l.owners[ref] = ownerOf{to: to, at: s.now()}
	l.mu.Unlock()
	return to
}

// owners is who owns e: spec.owner, a bare name being a group in e's
// namespace.
func owners(e *entity) []string {
	o, _ := e.Spec["owner"].(string)
	if o == "" {
		return nil
	}
	switch {
	case strings.HasPrefix(o, "group:") || strings.HasPrefix(o, "user:"):
		if !strings.Contains(o, "/") {
			kind, name, _ := strings.Cut(o, ":")
			o = kind + ":" + namespace(e) + "/" + name
		}
		return []string{o}
	case strings.Contains(o, ":"):
		return nil
	}
	return []string{"group:" + namespace(e) + "/" + o}
}
