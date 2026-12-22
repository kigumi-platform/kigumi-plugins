package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/serviceaccount"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/workflowruns"
	catalogspec "kigumi.sadman.xyz/kigumi/spec/catalog"
)

// The runs repository triggers started, the runs waiting for one of them
// to end (concurrency: queue) and the pull requests from forks waiting for
// approval are kept in the data directory, so a restart forgets none. The
// evaluator looks at the runs it started every sweepEvery, and when an
// engine tells of a run's change: a run that ended lets the newest waiting
// run of its key start, and has its commit status reported.

const (
	stateFile  = "trigger-state.json"
	sweepEvery = 30 * time.Second
	// maxActive bounds the runs followed; past it, the oldest is let go.
	maxActive = 2000
	// forgetActive is when a run that cannot be read is let go.
	forgetActive = 7 * 24 * time.Hour
	// The concurrency policies, and keys.
	policyQueue  = "queue"
	policyCancel = "cancelPrevious"
	policyAllow  = "allow"
	keyRef       = "ref"
	keyEntity    = "entity"
	keyBoth      = "ref+entity"
)

// shaRE is a commit status's sha, as scm.v1 takes it.
var shaRE = regexp.MustCompile(`^[0-9a-f]{7,64}$`)

// activeRun is a run a trigger started that has not ended.
type activeRun struct {
	ID       string        `json:"id"` // the engine's
	Engine   string        `json:"engine"`
	Workflow string        `json:"workflow"`
	Trigger  string        `json:"trigger"`
	Account  string        `json:"account"`
	Entity   string        `json:"entity,omitempty"`
	Key      string        `json:"key"`
	Event    string        `json:"event"`
	Started  time.Time     `json:"started"`
	Status   *statusReport `json:"status,omitempty"`
}

// statusReport is where a run's commit status goes.
type statusReport struct {
	Repository string `json:"repository"` // full ref
	SHA        string `json:"sha"`
	Context    string `json:"context"`
}

// queuedRun is a run waiting for the runs of its key to end.
type queuedRun struct {
	Workflow string         `json:"workflow"`
	Trigger  string         `json:"trigger"`
	Account  string         `json:"account"`
	Engine   string         `json:"engine"`
	Body     map[string]any `json:"body"`
	Decision decision       `json:"decision"`
	Status   *statusReport  `json:"status,omitempty"`
	Queued   time.Time      `json:"queued"`
}

// triggerState is what the data directory keeps of runs.
type triggerState struct {
	Active    []activeRun            `json:"active"`
	Queued    map[string][]queuedRun `json:"queued"` // by key: one change's runs
	Approvals []approval             `json:"approvals"`
}

func (e *evaluator) loadState() error {
	b, err := os.ReadFile(filepath.Join(e.dir, stateFile))
	switch {
	case errors.Is(err, os.ErrNotExist):
	case err != nil:
		return err
	default:
		if err := json.Unmarshal(b, &e.state); err != nil {
			return fmt.Errorf("%s: %w", stateFile, err)
		}
	}
	if e.state.Queued == nil {
		e.state.Queued = map[string][]queuedRun{}
	}
	return nil
}

// saveState writes the state; e.mu is held.
func (e *evaluator) saveState() {
	b, _ := json.Marshal(e.state)
	if err := writeFileAtomic(filepath.Join(e.dir, stateFile), b); err != nil {
		slog.Warn("cannot keep the repository triggers' runs", "err", err)
	}
}

// concurrencyKey is the key a trigger's run waits by: the Workflow and the
// trigger, and the branch or tag (a pull request's number), the entity or
// both.
func concurrencyKey(w triggerWorkflow, t catalogspec.Trigger, c *change, entity string) string {
	ref := c.Ref
	if c.PullRequest != nil {
		ref = "pr/" + strconv.Itoa(c.PullRequest.Number)
	}
	base := strings.ToLower(w.ref) + "#" + t.Name + "#"
	switch t.Concurrency.Key {
	case keyEntity:
		return base + entity
	case keyBoth:
		return base + ref + "#" + entity
	}
	return base + ref
}

// busy says whether a run of key, started for another change than event,
// has not ended; e.mu is held.
func (e *evaluator) busy(key, event string) *activeRun {
	for i := range e.state.Active {
		if a := &e.state.Active[i]; a.Key == key && a.Event != event {
			return a
		}
	}
	return nil
}

// launch starts one run of a trigger, as its concurrency says: at once,
// after the runs of its key end (queue), or after stopping them
// (cancelPrevious, queued when the engine cannot stop them).
func (e *evaluator) launch(ctx context.Context, w triggerWorkflow, t catalogspec.Trigger, account, token, key string, body map[string]any, st *statusReport, d decision) {
	policy := cmp.Or(t.Concurrency.Policy, policyQueue)
	e.mu.Lock()
	prev := e.busy(key, d.Event)
	if prev != nil && policy == policyCancel {
		p := *prev
		e.mu.Unlock()
		if e.cancelRun(ctx, p, token) {
			d.Message = "Stopped run " + p.ID + ", which an older change started"
			e.mu.Lock()
			prev = nil
		} else {
			e.mu.Lock()
			prev = e.busy(key, d.Event)
		}
	}
	if prev != nil && policy != policyAllow {
		// Of several waiting, only the newest change runs.
		for _, old := range e.state.Queued[key] {
			if old.Decision.Event != d.Event {
				od := old.Decision
				od.Time, od.Reason, od.Message = e.s.now().UTC(), reasonSuperseded, "A newer change came while it waited"
				e.mu.Unlock()
				e.s.triggerDecisions.WithLabelValues(reasonSuperseded).Inc()
				e.recordRef(old.Workflow, old.Trigger, od)
				e.mu.Lock()
			}
		}
		q := slices.DeleteFunc(e.state.Queued[key], func(q queuedRun) bool { return q.Decision.Event != d.Event })
		e.state.Queued[key] = append(q, queuedRun{Workflow: w.ref, Trigger: t.Name, Account: account, Engine: w.e.Spec.Engine,
			Body: body, Decision: d, Status: st, Queued: e.s.now().UTC()})
		e.saveState()
		e.mu.Unlock()
		d.Reason, d.Message = reasonQueued, "Waits for run "+prev.ID+" of the same "+cmp.Or(t.Concurrency.Key, keyRef)+" to end"
		e.s.triggerDecisions.WithLabelValues(reasonQueued).Inc()
		e.recordRef(w.ref, t.Name, d)
		return
	}
	e.mu.Unlock()
	e.startNow(ctx, w.ref, t.Name, w.e.Spec.Engine, account, token, key, body, st, d)
}

// startNow starts the run and follows it.
func (e *evaluator) startNow(ctx context.Context, workflow, trigger, engine, account, token, key string, body map[string]any, st *statusReport, d decision) {
	ns, name := refParts(workflow)
	reason, msg, id := e.startRun(ctx, engine, ns, name, token, body)
	e.s.triggerDecisions.WithLabelValues(reason).Inc()
	d.Reason, d.Message = reason, cmp.Or(msg, d.Message)
	if id != "" {
		d.Run = id
	}
	e.recordRef(workflow, trigger, d)
	if reason != reasonStarted {
		return
	}
	entity, _ := body["entity"].(string)
	a := activeRun{ID: d.Run, Engine: engine, Workflow: workflow, Trigger: trigger, Account: account, Entity: entity, Key: key,
		Event: d.Event, Started: e.s.now().UTC(), Status: st}
	e.mu.Lock()
	if !slices.ContainsFunc(e.state.Active, func(x activeRun) bool { return x.ID == a.ID && x.Engine == a.Engine }) {
		e.state.Active = append(e.state.Active, a)
		if len(e.state.Active) > maxActive {
			e.state.Active = e.state.Active[1:]
		}
	}
	e.saveState()
	e.mu.Unlock()
	if st != nil {
		e.reportStatus(ctx, a, "pending", "Running")
	}
}

// refParts is a workflow ref's namespace and name.
func refParts(ref string) (string, string) {
	_, nn, _ := strings.Cut(ref, ":")
	ns, name, _ := strings.Cut(nn, "/")
	return ns, name
}

// cancelRun stops a run as the account, reporting whether it did.
func (e *evaluator) cancelRun(ctx context.Context, a activeRun, token string) bool {
	b, _ := json.Marshal(map[string]any{"action": workflowruns.ActionCancel})
	path := "/_kigumi/cap/workflow.v1@" + a.Engine + "/runs/" + url.PathEscape(a.ID) + "/actions"
	if a.Entity != "" {
		path += "?" + url.Values{"entity": {a.Entity}}.Encode()
	}
	code, body, err := e.s.coreCall(ctx, http.MethodPost, token, path, b)
	if err != nil || code < 200 || code > 299 {
		slog.InfoContext(ctx, "cannot stop a trigger's older run; the newer waits", "run", a.ID, "status", code, "err", err, "answer", errorMessage(body))
		return false
	}
	return true
}

// sweep reads each run being followed, as its account; one that ended
// reports its status and lets the next of its key start.
func (e *evaluator) sweep(ctx context.Context) {
	e.mu.Lock()
	active := slices.Clone(e.state.Active)
	e.mu.Unlock()
	for _, a := range active {
		token, _, err := e.assume.Assume(ctx, a.Account, a.Workflow)
		if err != nil {
			if !errors.Is(err, serviceaccount.ErrUnavailable) && e.s.now().Sub(a.Started) > forgetActive {
				e.ended(ctx, a, "")
			}
			continue
		}
		status, code := e.runStatus(ctx, a, token)
		switch {
		case code == http.StatusNotFound:
			e.ended(ctx, a, workflowruns.StatusCancelled) // deleted
		case status == "" && e.s.now().Sub(a.Started) > forgetActive:
			e.ended(ctx, a, "")
		case status != "" && !slices.Contains([]string{workflowruns.StatusQueued, workflowruns.StatusWaiting, workflowruns.StatusRunning}, status):
			e.ended(ctx, a, status)
		}
	}
}

// runStatus is a run's status as its engine answers it, "" when it cannot.
func (e *evaluator) runStatus(ctx context.Context, a activeRun, token string) (string, int) {
	path := "/_kigumi/cap/workflow.v1@" + a.Engine + "/runs/" + url.PathEscape(a.ID)
	if a.Entity != "" {
		path += "?" + url.Values{"entity": {a.Entity}}.Encode()
	}
	code, body, err := e.s.coreCall(ctx, http.MethodGet, token, path, nil)
	if err != nil || code != http.StatusOK {
		return "", code
	}
	var run struct {
		Status string `json:"status"`
	}
	json.Unmarshal(body, &run)
	return run.Status, code
}

// ended stops following a, reports its status, and starts the runs waiting
// for its key once none of the key's runs is still going.
func (e *evaluator) ended(ctx context.Context, a activeRun, status string) {
	e.mu.Lock()
	e.state.Active = slices.DeleteFunc(e.state.Active, func(x activeRun) bool { return x.ID == a.ID && x.Engine == a.Engine })
	var next []queuedRun
	if !slices.ContainsFunc(e.state.Active, func(x activeRun) bool { return x.Key == a.Key }) {
		next = e.state.Queued[a.Key]
		delete(e.state.Queued, a.Key)
	}
	e.saveState()
	e.mu.Unlock()
	if a.Status != nil && status != "" {
		state, desc := "error", "The run ended: "+status
		switch status {
		case workflowruns.StatusSucceeded:
			state, desc = "success", "The run succeeded"
		case workflowruns.StatusFailed:
			state, desc = "failure", "The run failed"
		case workflowruns.StatusCancelled:
			desc = "The run was stopped"
		}
		e.reportStatus(ctx, a, state, desc)
	}
	for _, q := range next {
		token, _, err := e.assume.Assume(ctx, q.Account, q.Workflow)
		d := q.Decision
		d.Time = e.s.now().UTC()
		if err != nil {
			d.Reason, d.Message = reasonAccount, "Couldn't take on "+q.Account+" to start the waiting run: "+err.Error()
			e.s.triggerDecisions.WithLabelValues(d.Reason).Inc()
			e.recordRef(q.Workflow, q.Trigger, d)
			continue
		}
		e.startNow(ctx, q.Workflow, q.Trigger, q.Engine, q.Account, token, a.Key, q.Body, q.Status, d)
	}
}

// reportStatus reports a run's commit status to the git host, through the
// scm plugin, as the run's account; a failure is logged and never stops
// the run.
func (e *evaluator) reportStatus(ctx context.Context, a activeRun, state, desc string) {
	st := a.Status
	token, _, err := e.assume.Assume(ctx, a.Account, a.Workflow)
	if err != nil {
		e.s.triggerStatuses.WithLabelValues("failed").Inc()
		slog.WarnContext(ctx, "cannot report a commit status", "run", a.ID, "err", err)
		return
	}
	body := map[string]any{"sha": st.SHA, "state": state, "context": st.Context, "description": desc}
	if base := e.s.baseURL; base != "" {
		ns, name := refParts(a.Workflow)
		body["url"] = base + defaultPrefix + "/" + url.PathEscape(ns) + "/" + url.PathEscape(name)
	}
	b, _ := json.Marshal(body)
	rns, rname := refParts(st.Repository)
	path := "/_kigumi/cap/scm.v1/repositories/" + url.PathEscape(rns) + "/" + url.PathEscape(rname) + "/statuses"
	err = e.retry(ctx, func() error {
		code, ans, err := e.s.coreCall(ctx, http.MethodPost, token, path, b)
		switch {
		case err != nil, code >= 500:
			return fmt.Errorf("%w: %v %d", errRetry, err, code)
		case code >= 300:
			return fmt.Errorf("%d: %s", code, errorMessage(ans))
		}
		return nil
	})
	if err != nil {
		e.s.triggerStatuses.WithLabelValues("failed").Inc()
		slog.WarnContext(ctx, "cannot report a commit status", "run", a.ID, "repository", st.Repository, "err", err)
		return
	}
	e.s.triggerStatuses.WithLabelValues("reported").Inc()
}

// statusFor is where a trigger's run reports its commit status, nil when
// it does not.
func statusFor(t catalogspec.Trigger, c *change, repo string) *statusReport {
	if !t.ReportStatus.Enabled || !shaRE.MatchString(c.After) {
		return nil
	}
	return &statusReport{Repository: repo, SHA: c.After, Context: cmp.Or(t.ReportStatus.Context, "kigumi/"+t.Name)}
}
