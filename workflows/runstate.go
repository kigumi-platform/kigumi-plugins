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

// queuedRun is a run waiting for the runs of its key to end, or for its
// debounce (NotBefore).
type queuedRun struct {
	Workflow  string         `json:"workflow"`
	Trigger   string         `json:"trigger"`
	Account   string         `json:"account"`
	Engine    string         `json:"engine"`
	Body      map[string]any `json:"body"`
	Decision  decision       `json:"decision"`
	Status    *statusReport  `json:"status,omitempty"`
	Queued    time.Time      `json:"queued"`
	Policy    string         `json:"policy,omitempty"`
	KeyName   string         `json:"keyName,omitempty"`
	PerMinute int            `json:"perMinute,omitempty"`
	NotBefore time.Time      `json:"notBefore,omitzero"`
}

// triggerState is what the data directory keeps of runs.
type triggerState struct {
	Active    []activeRun            `json:"active"`
	Queued    map[string][]queuedRun `json:"queued"` // by key: one change's runs
	Approvals []approval             `json:"approvals"`
	// Chained are the followed runs that started, or decided not to
	// start, a workflowRun trigger's run, by workflow#trigger#run; kept a
	// week so an event heard twice starts nothing twice.
	Chained map[string]time.Time `json:"chained,omitempty"`
	// ChainSince is, by workflow#trigger, the end of the newest followed
	// run looked at, for catching up on runs that ended while the plugin
	// was away.
	ChainSince map[string]time.Time `json:"chainSince,omitempty"`
	// Paused are the repository triggers someone paused, by
	// workflow#trigger.
	Paused map[string]pause `json:"paused,omitempty"`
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
	if e.state.Chained == nil {
		e.state.Chained = map[string]time.Time{}
	}
	if e.state.ChainSince == nil {
		e.state.ChainSince = map[string]time.Time{}
	}
	if e.state.Paused == nil {
		e.state.Paused = map[string]pause{}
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

// launch starts one run of a trigger, after its debounce, and as its
// concurrency says: at once, after the runs of its key end (queue), or
// after stopping them (cancelPrevious, queued when the engine cannot stop
// them).
func (e *evaluator) launch(ctx context.Context, w triggerWorkflow, t catalogspec.Trigger, account, token, key string, body map[string]any, st *statusReport, d decision) {
	q := queuedRun{Workflow: w.ref, Trigger: t.Name, Account: account, Engine: w.e.Spec.Engine, Body: body, Decision: d, Status: st,
		Policy: cmp.Or(t.Concurrency.Policy, policyQueue), KeyName: cmp.Or(t.Concurrency.Key, keyRef), PerMinute: t.PerMinute()}
	if win := t.DebounceWindow(); win > 0 {
		e.debounce(key, q, win)
		return
	}
	e.place(ctx, key, q, token)
}

// supersede drops the runs waiting for key for another change than event,
// recording why; e.mu is held, and released while recording.
func (e *evaluator) supersede(key, event, msg string) {
	var gone []queuedRun
	e.state.Queued[key] = slices.DeleteFunc(e.state.Queued[key], func(q queuedRun) bool {
		if q.Decision.Event != event {
			gone = append(gone, q)
			return true
		}
		return false
	})
	if len(e.state.Queued[key]) == 0 {
		delete(e.state.Queued, key)
	}
	e.mu.Unlock()
	for _, old := range gone {
		od := old.Decision
		od.Time, od.Reason, od.Message = e.s.now().UTC(), reasonSuperseded, msg
		e.s.triggerDecisions.WithLabelValues(reasonSuperseded).Inc()
		e.recordRef(old.Workflow, old.Trigger, od)
	}
	e.mu.Lock()
}

// debounce holds q for win: a newer change of its key meanwhile replaces it.
func (e *evaluator) debounce(key string, q queuedRun, win time.Duration) {
	now := e.s.now().UTC()
	q.Queued, q.NotBefore = now, now.Add(win)
	e.mu.Lock()
	e.supersede(key, q.Decision.Event, "A newer change came within the debounce")
	e.state.Queued[key] = append(e.state.Queued[key], q)
	e.saveState()
	e.mu.Unlock()
	d := q.Decision
	d.Reason, d.Message = reasonDebounced, "Waits "+win.String()+" for newer changes"
	e.s.triggerDecisions.WithLabelValues(d.Reason).Inc()
	e.recordRef(q.Workflow, q.Trigger, d)
	time.AfterFunc(win, func() { poke(e.runPoke) })
}

// place starts q, or queues it behind the runs of its key.
func (e *evaluator) place(ctx context.Context, key string, q queuedRun, token string) {
	d := q.Decision
	e.mu.Lock()
	prev := e.busy(key, d.Event)
	if prev != nil && q.Policy == policyCancel {
		p := *prev
		e.mu.Unlock()
		if e.cancelRun(ctx, p, token) {
			q.Decision.Message = "Stopped run " + p.ID + ", which an older change started"
			e.mu.Lock()
			prev = nil
		} else {
			e.mu.Lock()
			prev = e.busy(key, d.Event)
		}
	}
	if prev != nil && q.Policy != policyAllow {
		// Of several waiting, only the newest change runs.
		e.supersede(key, d.Event, "A newer change came while it waited")
		q.Queued, q.NotBefore = e.s.now().UTC(), time.Time{}
		e.state.Queued[key] = append(e.state.Queued[key], q)
		e.saveState()
		id := prev.ID
		e.mu.Unlock()
		d.Reason, d.Message = reasonQueued, "Waits for run "+id+" of the same "+cmp.Or(q.KeyName, keyRef)+" to end"
		e.s.triggerDecisions.WithLabelValues(reasonQueued).Inc()
		e.recordRef(q.Workflow, q.Trigger, d)
		return
	}
	e.mu.Unlock()
	e.startNow(ctx, key, q, token)
}

// startNow starts the run and follows it, unless its trigger started too
// many in the last minute.
func (e *evaluator) startNow(ctx context.Context, key string, q queuedRun, token string) {
	d := q.Decision
	d.Time = e.s.now().UTC()
	if !e.allowRate(q.Workflow, q.Trigger, cmp.Or(q.PerMinute, catalogspec.DefaultRateLimit)) {
		d.Reason, d.Message = reasonRateLimited, fmt.Sprintf("The trigger started %d runs in the last minute, its rateLimit", cmp.Or(q.PerMinute, catalogspec.DefaultRateLimit))
		e.s.triggerDecisions.WithLabelValues(d.Reason).Inc()
		e.recordRef(q.Workflow, q.Trigger, d)
		return
	}
	ns, name := refParts(q.Workflow)
	reason, msg, id := e.startRun(ctx, q.Engine, ns, name, token, q.Body)
	e.s.triggerDecisions.WithLabelValues(reason).Inc()
	d.Reason, d.Message = reason, cmp.Or(msg, d.Message)
	if id != "" {
		d.Run = id
	}
	e.recordRef(q.Workflow, q.Trigger, d)
	if reason != reasonStarted {
		return
	}
	entity, _ := q.Body["entity"].(string)
	a := activeRun{ID: d.Run, Engine: q.Engine, Workflow: q.Workflow, Trigger: q.Trigger, Account: q.Account, Entity: entity, Key: key,
		Event: d.Event, Started: e.s.now().UTC(), Status: q.Status}
	e.mu.Lock()
	if !slices.ContainsFunc(e.state.Active, func(x activeRun) bool { return x.ID == a.ID && x.Engine == a.Engine }) {
		e.state.Active = append(e.state.Active, a)
		if len(e.state.Active) > maxActive {
			e.state.Active = e.state.Active[1:]
		}
	}
	e.saveState()
	e.mu.Unlock()
	if q.Status != nil {
		e.reportStatus(ctx, a, "pending", "Running")
	}
}

// allowRate counts a run of the trigger, answering false when it started
// perMinute in the last minute already.
func (e *evaluator) allowRate(workflow, trigger string, perMinute int) bool {
	k := strings.ToLower(workflow) + "#" + trigger
	now := e.s.now()
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.rates == nil {
		e.rates = map[string][]time.Time{}
	}
	ts := slices.DeleteFunc(e.rates[k], func(t time.Time) bool { return now.Sub(t) >= time.Minute })
	if len(ts) >= perMinute {
		e.rates[k] = ts
		return false
	}
	e.rates[k] = append(ts, now)
	return true
}

// releaseDue starts, or queues, the runs whose debounce has passed.
func (e *evaluator) releaseDue(ctx context.Context) {
	now := e.s.now()
	type due struct {
		key string
		q   queuedRun
	}
	var ready []due
	e.mu.Lock()
	for key, qs := range e.state.Queued {
		e.state.Queued[key] = slices.DeleteFunc(qs, func(q queuedRun) bool {
			if !q.NotBefore.IsZero() && !now.Before(q.NotBefore) {
				ready = append(ready, due{key, q})
				return true
			}
			return false
		})
		if len(e.state.Queued[key]) == 0 {
			delete(e.state.Queued, key)
		}
	}
	if len(ready) > 0 {
		e.saveState()
	}
	e.mu.Unlock()
	for _, r := range ready {
		q := r.q
		q.NotBefore = time.Time{}
		token, _, err := e.assume.Assume(ctx, q.Account, q.Workflow)
		if err != nil {
			d := q.Decision
			d.Time, d.Reason, d.Message = e.s.now().UTC(), reasonAccount, "Couldn't take on "+q.Account+" to start the run: "+err.Error()
			e.s.triggerDecisions.WithLabelValues(d.Reason).Inc()
			e.recordRef(q.Workflow, q.Trigger, d)
			continue
		}
		e.place(ctx, r.key, q, token)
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
		// Those still in their debounce wait on.
		e.state.Queued[a.Key] = slices.DeleteFunc(e.state.Queued[a.Key], func(q queuedRun) bool {
			if q.NotBefore.IsZero() {
				next = append(next, q)
				return true
			}
			return false
		})
		if len(e.state.Queued[a.Key]) == 0 {
			delete(e.state.Queued, a.Key)
		}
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
		q.Decision = d
		e.startNow(ctx, a.Key, q, token)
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
