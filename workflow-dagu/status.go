package main

import (
	"context"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/catalog"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/logs"
)

// What the engine observes about each Workflow it runs shows on the
// Workflow's page (entity-status.v1): Ready, whether Dagu has its DAG;
// Scheduled, for a DAG with a schedule, whether it is paused, by whom and
// why (see pauses.go); and LastRun, how its last finished run went, as the
// watcher sees runs finish. A schedule found paused or resumed since the
// last report, as in Dagu, is published as changed; one found resumed has
// its pause forgotten.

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
				msg, severity := s.pauseMessage(dag)
				s.status.Report(ref, catalog.Condition{Type: "Scheduled", Status: "False", Reason: "Paused", Message: msg, Severity: severity})
			default:
				s.status.Report(ref, catalog.Condition{Type: "Scheduled", Status: "True", Reason: "Active", Message: "It runs on its schedule"})
			}
		}
	}
	return complete && !unknown
}

// observeSuspended tells of dag's schedule found paused or resumed since
// the last report, and forgets the pause of one found resumed.
func (s *server) observeSuspended(ctx context.Context, dag string, d *described, err error) {
	if err != nil || d == nil {
		return
	}
	t := d.trigger()
	now := t != nil && t.Suspended
	if !now {
		if had, err := s.pauses.forget(dag); had && err == nil {
			slog.Info("a paused schedule was resumed outside kigumi; forgetting its pause", "dag", dag)
		}
	}
	s.mu.Lock()
	was, known := s.suspended[dag]
	s.suspended[dag] = now
	s.mu.Unlock()
	if known && was != now {
		s.triggerChanged(ctx, dag, now, "")
	}
}

// reportRun reports r as the LastRun of the Workflows that run its DAG.
func (s *server) reportRun(ctx context.Context, r *daguRun) {
	if s.status == nil {
		return
	}
	c := catalog.Condition{Type: "LastRun", Message: "Run " + r.ID + " " + r.Status}
	if !r.finished.IsZero() {
		c.Message += " at " + r.finished.UTC().Format("2006-01-02 15:04 UTC")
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
			c.Message += " at " + r.finished.UTC().Format("2006-01-02 15:04 UTC")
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
