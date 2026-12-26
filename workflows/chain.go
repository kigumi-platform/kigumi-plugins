package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/catalog"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/events"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/workflowruns"
	catalogspec "kigumi.sadman.xyz/kigumi/spec/catalog"
)

// A workflowRun trigger chains Workflows: when a run of the Workflow it
// follows ends as its statuses say, it starts a run of its own. Engines
// tell of runs' changes (workflow.run.changed.v1), which are hints: the
// run is read again, as the trigger's account, which needs
// workflow.run.read on the followed Workflow. Runs that ended while the
// plugin was away are caught up on from the followed Workflow's runs.

const (
	keepChained      = 7 * 24 * time.Hour
	chainQueue       = 256
	catchUpRuns      = 20
	eventWorkflowRun = "workflowRun"
)

// chainRetry is how soon runs are caught up on after the catalog wasn't all
// read.
var chainRetry = 5 * time.Second

// chainCause is the followed run a workflowRun trigger's run is for.
type chainCause struct {
	Workflow string `json:"workflow"` // full ref
	Run      string `json:"run"`
	Status   string `json:"status,omitempty"`
	Engine   string `json:"engine,omitempty"`
	Entity   string `json:"entity,omitempty"`
}

// runChange is a run.changed event's hint.
type runChange struct {
	run       string
	entity    string
	workflows []string
}

// workflowRefOf is the full ref of a trigger's workflowRun.workflow.
func workflowRefOf(s string) string {
	s = strings.ToLower(strings.TrimPrefix(strings.ToLower(s), "workflow:"))
	if !strings.Contains(s, "/") {
		s = "default/" + s
	}
	return "workflow:" + s
}

// runChanged takes an engine's word that a run changed: the sweep looks
// at the runs it follows, and the chains at whether one ended.
func (e *evaluator) runChanged(ev events.Received) {
	poke(e.runPoke)
	var d struct {
		Run       string   `json:"run"`
		Entity    string   `json:"entity"`
		Workflows []string `json:"workflows"`
	}
	if json.Unmarshal(ev.Data, &d) != nil || d.Run == "" || len(d.Workflows) == 0 {
		return
	}
	select {
	case e.chains <- runChange{run: d.Run, entity: d.Entity, workflows: d.Workflows}:
	default:
		// Caught up on at the next relist.
		e.s.triggerMissed.Inc()
		poke(e.chainRelist)
	}
}

// runChains follows runs' changes, one at a time, until ctx ends.
func (e *evaluator) runChains(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case c := <-e.chains:
			e.followRun(ctx, c)
		case <-e.chainRelist:
			e.catchUpChains(ctx)
		}
	}
}

type chainTrigger struct {
	w triggerWorkflow
	t catalogspec.Trigger
}

// chainTriggers are the workflowRun triggers. While the catalog isn't all
// read some may be missing, so the runs they follow are caught up on once
// more, later.
func (e *evaluator) chainTriggers(ctx context.Context) []chainTrigger {
	wfs, complete := e.workflows.Load(ctx)
	if !complete && ctx.Err() == nil {
		time.AfterFunc(chainRetry, func() { poke(e.chainRelist) })
	}
	var out []chainTrigger
	for _, w := range wfs {
		for _, t := range w.triggers {
			if t.WorkflowRun != nil {
				out = append(out, chainTrigger{w, t})
			}
		}
	}
	return out
}

func (e *evaluator) followRun(ctx context.Context, c runChange) {
	ups := make([]string, len(c.workflows))
	for i, w := range c.workflows {
		ups[i] = strings.ToLower(w)
	}
	for _, ct := range e.chainTriggers(ctx) {
		up := workflowRefOf(ct.t.WorkflowRun.Workflow)
		if slices.Contains(ups, up) {
			e.follow(ctx, ct.w, ct.t, chainCause{Workflow: up, Run: c.run, Entity: c.entity})
		}
	}
}

// follow has the trigger look at a run it follows, or puts the run in the
// trigger's queue while its engine or the catalog can't be reached.
func (e *evaluator) follow(ctx context.Context, w triggerWorkflow, t catalogspec.Trigger, cause chainCause) {
	k := triggerKey(w.ref, t.Name)
	e.mu.Lock()
	_, done := e.state.Chained[k+"#"+cause.Run]
	if e.state.ChainSince[k].IsZero() {
		e.state.ChainSince[k] = e.s.now().UTC()
		e.saveState()
	}
	e.mu.Unlock()
	if done {
		return
	}
	data, err := json.Marshal(cause)
	if err != nil {
		return // strings only
	}
	e.decide(ctx, scmEvent{ID: cause.Run, Type: eventWorkflowRun, Time: e.s.now().UTC(), Data: data}, w, t, func(ctx context.Context) {
		e.consider(ctx, w, t, cause)
	})
}

// consider reads the followed run as the trigger's account and, once it
// ended, decides about it, once.
func (e *evaluator) consider(ctx context.Context, w triggerWorkflow, t catalogspec.Trigger, cause chainCause) {
	k := triggerKey(w.ref, t.Name)
	e.mu.Lock()
	_, done := e.state.Chained[k+"#"+cause.Run]
	e.mu.Unlock()
	if done {
		return
	}
	d := decision{Time: e.s.now().UTC(), Workflow: strings.ToLower(w.ref), Trigger: t.Name, Event: cause.Run, Type: eventWorkflowRun}
	fail := func(reason, msg string) {
		if undecided(ctx, reason) {
			return
		}
		d.Reason, d.Message = reason, msg
		e.s.triggerDecisions.WithLabelValues(reason).Inc()
		e.record(w, t, d)
	}
	token, reason, msg := e.takeOn(ctx, w, accountRef(t.ServiceAccount))
	if reason != "" {
		fail(reason, msg)
		return
	}
	status, err := e.followedRun(ctx, &cause, token)
	switch {
	case errors.Is(err, errRetry):
		fail(reasonStartFailed, unreachable(ctx, "Couldn't read run "+cause.Run+" of "+cause.Workflow, err))
		return
	case err != nil:
		fail(reasonDenied, err.Error())
		return
	case slices.Contains([]string{"", workflowruns.StatusQueued, workflowruns.StatusWaiting, workflowruns.StatusRunning}, status):
		return // not ended: its next change tells
	}
	cause.Status = status
	defer func() {
		if a := attemptOf(ctx); ctx.Err() != nil || a != nil && a.again {
			return // looked at again, after the stop or the wait
		}
		e.mu.Lock()
		e.state.Chained[k+"#"+cause.Run] = e.s.now().UTC()
		e.saveState()
		e.mu.Unlock()
	}()
	switch {
	case !slices.Contains(t.RunStatuses(), status):
		e.s.triggerDecisions.WithLabelValues(reasonRunStatus).Inc()
		d.Reason, d.Message = reasonRunStatus, "Run "+cause.Run+" of "+cause.Workflow+" ended "+status
		e.record(w, t, d)
		return
	}
	e.chain(ctx, w, t, cause, d)
}

// followedRun reads the followed run's status as the account; an error
// wrapping errRetry is worth trying again.
func (e *evaluator) followedRun(ctx context.Context, cause *chainCause, token string) (string, error) {
	if cause.Engine == "" {
		cat := &catalog.Client{Core: e.s.core, Token: e.s.coreToken, HTTP: e.s.client}
		raw, err := cat.ReadAs(ctx, cause.Workflow, token)
		switch {
		case errors.Is(err, catalog.ErrNotFound):
			return "", errors.New("The service account can't read " + cause.Workflow)
		case err != nil:
			return "", errors.Join(errRetry, err)
		}
		var up entity
		json.Unmarshal(raw, &up)
		cause.Engine = up.Spec.Engine
	}
	path := "/_kigumi/cap/workflow.v1@" + cause.Engine + "/runs/" + url.PathEscape(cause.Run) + "?" + url.Values{"entity": {cmpOr(cause.Entity, cause.Workflow)}}.Encode()
	code, body, err := e.s.coreCall(ctx, http.MethodGet, token, path, nil)
	switch {
	case err != nil, code >= 500:
		return "", errors.Join(errRetry, err)
	case code == http.StatusNotFound:
		return "", nil // gone, or another entity's
	case code == http.StatusForbidden:
		return "", errors.New("The service account can't read runs of " + cause.Workflow + ": it needs workflow.run.read there")
	case code != http.StatusOK:
		return "", errors.New("The engine answered " + http.StatusText(code) + ": " + errorMessage(body))
	}
	var run struct {
		Status string `json:"status"`
	}
	json.Unmarshal(body, &run)
	return run.Status, nil
}

// chain starts the trigger's run for an ended run it follows; approved
// says someone approved it.
func (e *evaluator) chain(ctx context.Context, w triggerWorkflow, t catalogspec.Trigger, cause chainCause, d decision) {
	fail := func(reason, msg string) {
		if undecided(ctx, reason) {
			return
		}
		d.Reason, d.Message = reason, msg
		e.s.triggerDecisions.WithLabelValues(reason).Inc()
		e.record(w, t, d)
	}
	if suspended, _ := w.e.suspendedAt(e.s.now()); suspended {
		fail(reasonSuspended, "The Workflow is suspended")
		return
	}
	account := accountRef(t.ServiceAccount)
	token, reason, msg := e.takeOn(ctx, w, account)
	if reason != "" {
		fail(reason, msg)
		return
	}
	data := map[string]any{"trigger": t.Name, "event": eventWorkflowRun, "eventId": cause.Run, "run": cause.Run, "workflow": cause.Workflow, "status": cause.Status}
	e.begin(ctx, w, t, triggerStart{account: account, token: token, data: data, cause: cause.Run, id: "run:" + cause.Workflow + "/" + cause.Run,
		key: triggerKey(w.ref, t.Name) + "#" + eventWorkflowRun}, d)
}

// catchUpChains looks, for each workflowRun trigger, at the followed
// Workflow's newest runs that ended since the last looked at.
func (e *evaluator) catchUpChains(ctx context.Context) {
	for _, ct := range e.chainTriggers(ctx) {
		k := triggerKey(ct.w.ref, ct.t.Name)
		e.mu.Lock()
		since := e.state.ChainSince[k]
		if since.IsZero() {
			// Runs that ended before the trigger was heard of start nothing.
			e.state.ChainSince[k] = e.s.now().UTC()
			e.saveState()
		}
		e.mu.Unlock()
		if since.IsZero() {
			continue
		}
		token, reason, _ := e.takeOn(ctx, ct.w, accountRef(ct.t.ServiceAccount))
		if reason != "" {
			continue // the next change tells why
		}
		cause := chainCause{Workflow: workflowRefOf(ct.t.WorkflowRun.Workflow)}
		if _, err := e.followedRun(ctx, &cause, token); err != nil && cause.Engine == "" {
			continue
		}
		path := "/_kigumi/cap/workflow.v1@" + cause.Engine + "/runs?" + url.Values{"entity": {cause.Workflow}, "limit": {"20"}}.Encode()
		code, body, err := e.s.coreCall(ctx, http.MethodGet, token, path, nil)
		if err != nil || code != http.StatusOK {
			continue
		}
		var ans struct {
			Items []struct {
				ID         string    `json:"id"`
				Status     string    `json:"status"`
				FinishedAt time.Time `json:"finishedAt"`
			} `json:"items"`
		}
		json.Unmarshal(body, &ans)
		newest := since
		for i := len(ans.Items) - 1; i >= 0; i-- { // oldest first
			r := ans.Items[i]
			if r.FinishedAt.IsZero() || !r.FinishedAt.After(since) {
				continue
			}
			e.follow(ctx, ct.w, ct.t, chainCause{Workflow: cause.Workflow, Run: r.ID, Engine: cause.Engine})
			if r.FinishedAt.After(newest) {
				newest = r.FinishedAt
			}
		}
		if ctx.Err() != nil {
			return
		}
		e.mu.Lock()
		e.state.ChainSince[k] = newest.UTC()
		e.saveState()
		e.mu.Unlock()
	}
}

// pruneChained forgets followed runs decided about over a week ago.
func (e *evaluator) pruneChained() {
	cut := e.s.now().Add(-keepChained)
	e.mu.Lock()
	defer e.mu.Unlock()
	n := len(e.state.Chained)
	for k, t := range e.state.Chained {
		if t.Before(cut) {
			delete(e.state.Chained, k)
		}
	}
	if len(e.state.Chained) != n {
		e.saveState()
	}
}

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// triggerKey names a Workflow's trigger in the plugin's state.
func triggerKey(workflow, trigger string) string { return strings.ToLower(workflow) + "#" + trigger }
