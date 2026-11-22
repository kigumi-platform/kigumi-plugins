package main

import (
	"context"
	"log/slog"
	"net/http"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/catalog"
)

// What the engine observes about each Workflow it runs shows on the
// Workflow's page (entity-status.v1): Ready, whether Dagu has its DAG;
// Scheduled, for a DAG with a schedule, whether it is paused; and LastRun,
// how its last finished run went, as the watcher sees runs finish.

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
		if !s.reportWorkflows(ctx) {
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
// catalog's Workflows were not all there to report.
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
	for i := range all {
		e := &all[i]
		dag, _ := e.Spec["workflow"].(string)
		if dag == "" {
			continue // the workflows plugin reports a Workflow without one
		}
		a, ok := dags[dag]
		if !ok {
			a.d, a.code, a.err = s.describe(ctx, &call{cfg: c, dag: dag})
			if ctx.Err() != nil {
				return false
			}
			dags[dag] = a
		}
		ref := workflowRef(e)
		switch {
		case a.code == http.StatusNotFound:
			s.status.Remove(ref, "Scheduled")
			s.status.Report(ref, catalog.Condition{Type: catalog.ConditionReady, Status: "False", Reason: "NotFound",
				Message: "Dagu has no DAG " + dag + ", so the Workflow cannot run"})
		case a.err != nil:
			// What Dagu does is not known: the other conditions stay.
			s.status.Report(ref, catalog.Condition{Type: catalog.ConditionReady, Status: "Unknown", Reason: "EngineUnavailable", Message: a.err.Error()})
		default:
			s.status.Report(ref, catalog.Condition{Type: catalog.ConditionReady, Status: "True", Reason: "Found", Message: "Dagu has DAG " + dag})
			switch {
			case len(a.d.dag.DAG.Schedule) == 0:
				s.status.Remove(ref, "Scheduled")
			case a.d.dag.Suspended:
				s.status.Report(ref, catalog.Condition{Type: "Scheduled", Status: "False", Reason: "Paused", Message: "Its schedule is paused: it runs only when started", Severity: catalog.SeverityInfo})
			default:
				s.status.Report(ref, catalog.Condition{Type: "Scheduled", Status: "True", Reason: "Active", Message: "It runs on its schedule"})
			}
		}
	}
	return complete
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
	default:
		c.Status, c.Reason = "False", "Failed"
	}
	for _, e := range s.workflowsOf(ctx, r.Name) {
		s.status.Report(workflowRef(&e), c)
	}
}

// startStatus has the Workflows' status follow the catalog through w.
func (s *server) startStatus(ctx context.Context, w *catalog.Watcher) {
	kick := make(chan struct{}, 1)
	w.On([]string{"workflow"}, func(catalog.Change) {
		select {
		case kick <- struct{}{}:
		default:
		}
	})
	go s.status.Run(ctx)
	go s.reconcileStatus(ctx, kick)
	slog.Debug("reporting the status of Workflows")
}
