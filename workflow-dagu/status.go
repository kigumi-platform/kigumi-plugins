package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/catalog"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/entitymatch"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/logs"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/timezone"
)

// What the engine observes about each Workflow it runs shows on the
// Workflow's page (entity-status.v1): Ready, whether Dagu has its DAG;
// Scheduled, for a DAG with a schedule, whether Dagu has it paused; Labeled, for a scheduled DAG of a Workflow that names
// the entities it is for, whether the runs its schedule starts carry the
// labels those entities' runs are found by; and LastRun, how its last
// finished run went, as the watcher sees runs finish. A DAG found paused
// or resumed in Dagu since the last report is published as changed.

const (
	statusEvery = time.Minute
	statusRetry = 5 * time.Second // after a failure, doubling up to statusEvery
)

// workflowRef is e's full ref.
func workflowRef(e *entity) string { return "workflow:" + namespace(e) + "/" + e.Metadata.Name }

// reconcileStatus reports each Workflow's Ready and Scheduled at each
// kick and every statusEvery until ctx ends; sooner while the catalog has
// not answered in full, as when it starts.
func (s *server) reconcileStatus(ctx context.Context, kick <-chan struct{}) {
	retry := statusRetry
	for {
		wait := statusEvery
		// A span of its own when the plugin traces: in the trace of what
		// kicked it, else a trace of its own.
		tp := ""
		if p := s.statusTrace.Swap(nil); p != nil {
			tp = *p
		}
		sctx, end := logs.Internal(logs.WithTraceParent(ctx, tp), "reconcile workflow status", nil)
		ok := s.reportWorkflows(sctx)
		end(nil)
		if !ok {
			wait, retry = retry, min(retry*2, statusEvery)
		} else {
			retry = statusRetry
		}
		select {
		case <-ctx.Done():
			return
		case <-kick:
		case <-time.After(wait):
		}
	}
}

// reportWorkflows asks Dagu for the DAG of each Workflow the catalog has
// now, each DAG once, and reports what it answers; false when the
// catalog's Workflows were not all there to report, or Dagu could not be
// asked, so that the next round comes sooner.
func (s *server) reportWorkflows(ctx context.Context) bool {
	c := s.cfg.Load()
	if c == nil || s.status == nil {
		return c != nil
	}
	all, complete := s.workflows.Load(ctx)
	type answer struct {
		d    *described
		code int
		err  error
	}
	dags := map[string]answer{}
	unknown := false // Dagu could not be asked about one
	// Once Dagu does not answer, the other DAGs are not asked, each waiting
	// out its own timeout, and one that failed just now is not asked again.
	var unreachable error
	if f := s.daguFailed.Load(); f != nil && s.now().Sub(f.at) < statusRetry {
		unreachable = f.err
	}
	defer func() {
		for dag, a := range dags {
			s.observeSuspended(ctx, dag, a.d, a.err)
		}
	}()
	for i := range all {
		e := &all[i]
		dag, _ := e.Spec["workflow"].(string)
		if dag == "" {
			continue // the workflows plugin reports a Workflow without one
		}
		a, ok := dags[dag]
		if !ok {
			if unreachable != nil {
				a.err = unreachable
			} else {
				a.d, a.code, a.err = s.describe(ctx, &call{cfg: c, dag: dag})
				if ctx.Err() != nil {
					return false
				}
				if a.err != nil && s.daguDown.Load() {
					unreachable = a.err
				}
			}
			dags[dag] = a
		}
		ref := workflowRef(e)
		switch {
		case a.code == http.StatusNotFound:
			s.status.Remove(ref, "Scheduled")
			s.status.Remove(ref, "Suspend")
			s.status.Remove(ref, labeled)
			s.status.Report(ref, catalog.Condition{Type: catalog.ConditionReady, Status: "False", Reason: "NotFound",
				Message: "Dagu has no DAG " + dag + ", so the Workflow cannot run"})
		case a.err != nil:
			// What Dagu does is not known: the other conditions stay.
			unknown = true
			s.status.Report(ref, catalog.Condition{Type: catalog.ConditionReady, Status: "Unknown", Reason: "EngineUnavailable", Message: a.err.Error()})
		default:
			s.status.Report(ref, catalog.Condition{Type: catalog.ConditionReady, Status: "True", Reason: "Found", Message: "Dagu has DAG " + dag})
			s.reportSuspend(ref, e, dag, a.d)
			switch {
			case len(a.d.dag.DAG.Schedule) == 0:
				s.status.Remove(ref, "Scheduled")
			case a.d.trigger().Suspended:
				s.status.Report(ref, catalog.Condition{Type: "Scheduled", Status: "False", Reason: "Paused", Message: "It's paused in Dagu, so it runs only when started manually", Severity: catalog.SeverityInfo})
			default:
				s.status.Report(ref, catalog.Condition{Type: "Scheduled", Status: "True", Reason: "Active", Message: "It runs on its schedule"})
			}
			if !s.reportLabeled(ctx, c, ref, e, dag, a.d) {
				unknown = true
			}
		}
	}
	return complete && !unknown
}

// observeSuspended tells of dag found paused or resumed in Dagu since the
// last report: to the Workflows' teams and as an event.
func (s *server) observeSuspended(ctx context.Context, dag string, d *described, err error) {
	if err != nil || d == nil {
		return
	}
	t := d.trigger()
	now := d.dag.Suspended || (t != nil && t.Suspended)
	s.mu.Lock()
	was, known := s.suspended[dag]
	s.suspended[dag] = now
	s.mu.Unlock()
	if known && was != now {
		slog.InfoContext(ctx, "workflow paused or resumed in Dagu", "dag", dag, "suspended", now)
		for _, e := range s.workflowsOf(ctx, dag) {
			if err := s.tellTrigger(ctx, &e, dag, now); err != nil {
				slog.WarnContext(ctx, "cannot tell of a paused or resumed workflow", "dag", dag, "err", err)
			}
		}
		s.triggerChanged(ctx, dag)
	}
}

// reportRun reports r as the LastRun of the Workflows that run its DAG.
func (s *server) reportRun(ctx context.Context, r *daguRun) {
	if s.status == nil {
		return
	}
	c := catalog.Condition{Type: "LastRun", Message: "Run " + r.ID + " " + r.Status}
	if !r.finished.IsZero() {
		c.Message += " at " + timezone.Format(r.finished, timezone.Org())
	}
	switch r.outcome() {
	case outcomeSucceeded:
		c.Status, c.Reason = "True", "Succeeded"
	case outcomeCancelled:
		c.Status, c.Reason = "Unknown", "Cancelled"
	case outcomeSkipped:
		c.Status, c.Reason = "Unknown", "Skipped"
		c.Message = "Run " + r.ID + " skipped"
		if !r.finished.IsZero() {
			c.Message += " at " + timezone.Format(r.finished, timezone.Org())
		}
		c.Message += ": a precondition, such as its gate, said not to run"
	default:
		c.Status, c.Reason = "False", "Failed"
	}
	for _, e := range s.workflowsOf(ctx, r.Name) {
		s.status.Report(workflowRef(&e), c)
	}
}

// startStatus has the Workflows' status follow the catalog through w.
func (s *server) startStatus(ctx context.Context, w *catalog.Watcher) {
	w.On([]string{"workflow"}, func(c catalog.Change) { s.kickStatus(c.Context(ctx)) })
	go s.status.Run(ctx)
	go s.reconcileStatus(ctx, s.statusKick)
	slog.Debug("reporting the status of Workflows")
}

// reportSuspend reports whether the Workflow e's spec.suspend can hold
// back the runs of its DAG: only when they ask its gate. Nothing without a
// spec.suspend enabled or a schedule.
func (s *server) reportSuspend(ref string, e *entity, dag string, d *described) {
	if !suspendEnabled(e) || len(d.dag.DAG.Schedule) == 0 {
		s.status.Remove(ref, "Suspend")
		return
	}
	if d.gatedFor(e) {
		s.status.Report(ref, catalog.Condition{Type: "Suspend", Status: "True", Reason: "Enforced",
			Message: "DAG " + dag + " asks kigumi's gate first, so its scheduled runs are skipped while spec.suspend holds"})
		return
	}
	s.status.Report(ref, catalog.Condition{Type: "Suspend", Status: "False", Reason: "NotGated", Severity: "Warning",
		Message: "spec.suspend has no effect: DAG " + dag + " does not ask kigumi's gate, so its schedule still runs. Add the precondition kigumi workflow gate " +
			strings.TrimPrefix(ref, "workflow:") + " --run \"$DAG_NAME~$DAG_RUN_ID\" --on-error allow"})
}

const (
	// labeled is the condition that says whether scheduled runs carry the
	// labels of the entities their Workflow names.
	labeled = "Labeled"
	// maxLabeledTargets bounds the entities a Workflow's targets name that
	// are compared: a schedule carries one entity's labels, so more say
	// little more.
	maxLabeledTargets = 20
	// maxMissingShown bounds the labels a message names.
	maxMissingShown = 10
)

// reportLabeled reports, for a Workflow whose DAG has a schedule, whether
// the runs Dagu's schedule starts, which get only the DAG's own labels,
// carry those the entities its spec.targets name (names with no pattern)
// find their runs by (findPairs), as kigumi gives the runs it starts for
// them: without, they show on no page of theirs and are no deployment of
// theirs. Only named targets are compared, so the message, which any
// reader of the Workflow sees, names nothing its spec does not. Nothing
// without a schedule or such a target. False when the catalog could not
// be asked, so the next round comes sooner, keeping what was reported.
func (s *server) reportLabeled(ctx context.Context, c *config, ref string, e *entity, dag string, d *described) bool {
	targets := namedTargets(e)
	if len(d.dag.DAG.Schedule) == 0 || len(targets) == 0 {
		s.status.Remove(ref, labeled)
		return true
	}
	has := map[string]bool{}
	for _, l := range d.dag.DAG.Labels {
		k, v, _ := strings.Cut(l, "=")
		has[strings.ToLower(strings.TrimSpace(k))+"="+strings.ToLower(strings.TrimSpace(v))] = true
	}
	var missing []string
	compared := 0
	for _, m := range targets {
		page, err := s.catalog.QueryAsPlugin(ctx, catalog.Select{Selector: m, Limit: maxLabeledTargets})
		if err != nil {
			slog.DebugContext(ctx, "cannot read the entities a Workflow targets", "workflow", ref, "err", err)
			return false
		}
		for _, raw := range page.Items {
			var t entity
			if json.Unmarshal(raw, &t) != nil || strings.EqualFold(t.Kind, "workflow") || !s.selects(ctx, &c.match, &t) {
				continue
			}
			pairs, ok, err := c.findPairs(&t)
			if err != nil || !ok {
				continue // the validator reports a bad annotation where it is
			}
			compared++
			for _, p := range pairs {
				if !has[p] && !slices.Contains(missing, p) {
					missing = append(missing, p)
				}
			}
		}
	}
	switch {
	case compared == 0:
		s.status.Remove(ref, labeled)
	case len(missing) == 0:
		s.status.Report(ref, catalog.Condition{Type: labeled, Status: "True", Reason: "Matched",
			Message: "The runs its schedule starts carry the labels of the entities it targets, so they show on their pages"})
	default:
		slices.Sort(missing)
		shown := strings.Join(missing[:min(len(missing), maxMissingShown)], ", ")
		if len(missing) > maxMissingShown {
			shown += fmt.Sprintf(" and %d more", len(missing)-maxMissingShown)
		}
		s.status.Report(ref, catalog.Condition{Type: labeled, Status: "False", Reason: "MissingLabels", Severity: "Warning",
			Message: "The runs Dagu's schedule starts lack " + shown + ", which the entities it targets find their runs by, so they show on no page of theirs and are no deployment of theirs: add them to the labels of DAG " + dag})
	}
	return true
}

// namedTargets are e's spec.targets that name their entities: names with
// no pattern.
func namedTargets(e *entity) []entitymatch.Match {
	raw, ok := e.Spec["targets"]
	if !ok {
		return nil
	}
	b, err := json.Marshal(raw)
	if err != nil {
		return nil
	}
	var all []entitymatch.Match
	if json.Unmarshal(b, &all) != nil {
		return nil
	}
	var out []entitymatch.Match
	for _, m := range all {
		if len(m.Names) > 0 && !slices.ContainsFunc(m.Names, func(n string) bool { return strings.ContainsAny(n, "*?{") }) {
			out = append(out, m)
		}
	}
	return out
}
