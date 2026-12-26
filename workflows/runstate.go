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
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/serviceaccount"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/workflowruns"
	catalogspec "kigumi.sadman.xyz/kigumi/spec/catalog"
)

// The runs repository triggers started, the runs waiting for one of them
// to end (concurrency: queue) and the pull requests from forks waiting for
// approval are kept in the database, so a restart forgets none. The
// evaluator looks at the runs it started every sweepEvery, and when an
// engine tells of a run's change: a run that ended lets the newest waiting
// run of its key start, and has its commit status reported.

const (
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
	// Attempt counts the starts that failed for want of an answer.
	Attempt int `json:"attempt,omitempty"`
}

// heldRun is a waiting run that is being started.
type heldRun struct {
	Key string    `json:"key"`
	Run queuedRun `json:"run"`
}

// triggerState is what the replica that runs the triggers knows, in memory
// and in the database (loadState, saveState).
type triggerState struct {
	Active []activeRun
	Queued map[string][]queuedRun // by key: one change's runs
	// Starting are those of Queued being started: they go once that is
	// decided, so a plugin that stops in between starts them again. The
	// run's id is the same, so it starts once.
	Starting []heldRun
	// Waiting are the events triggers have yet to decide about, by
	// workflow#trigger (retry.go).
	Waiting map[string][]waitingEvent
	// Chained are the followed runs that started, or decided not to
	// start, a workflowRun trigger's run, by workflow#trigger#run; kept a
	// week so an event heard twice starts nothing twice.
	Chained map[string]time.Time
	// ChainSince is, by workflow#trigger, the end of the newest followed
	// run looked at, for catching up on runs that ended while the plugin
	// was away.
	ChainSince map[string]time.Time
}

// How each part of the state is named in the table.
const (
	keptFeed     = "feed:"
	keptActive   = "active:"
	keptQueued   = "queued:"
	keptStarting = "starting:"
	keptWaiting  = "waiting:"
	keptChained  = "chained:"
	keptChain    = "chain:"
)

// keptPosition is how far a feed was read, and since when its events count.
type keptPosition struct {
	Cursor string    `json:"cursor"`
	Since  time.Time `json:"since"`
}

// loadState reads what the replica that ran the triggers before kept.
func (e *evaluator) loadState(ctx context.Context) error {
	all, err := e.kept.Load(ctx)
	if err != nil {
		return err
	}
	st := triggerState{Queued: map[string][]queuedRun{}, Waiting: map[string][]waitingEvent{}, Chained: map[string]time.Time{}, ChainSince: map[string]time.Time{}}
	feeds := map[string]keptPosition{}
	var queued, starting []heldRun
	for k, v := range all {
		part, name, _ := strings.Cut(k, ":")
		var err error
		switch part + ":" {
		case keptFeed:
			var p keptPosition
			err = json.Unmarshal([]byte(v), &p)
			feeds[name] = p
		case keptActive:
			var a activeRun
			err = json.Unmarshal([]byte(v), &a)
			st.Active = append(st.Active, a)
		case keptQueued, keptStarting:
			var h heldRun
			err = json.Unmarshal([]byte(v), &h)
			if part+":" == keptQueued {
				queued = append(queued, h)
			} else {
				starting = append(starting, h)
			}
		case keptWaiting:
			var x waitingEvent
			err = json.Unmarshal([]byte(v), &x)
			key := triggerKey(x.Workflow, x.Trigger)
			st.Waiting[key] = append(st.Waiting[key], x)
		case keptChained, keptChain:
			var t time.Time
			t, err = time.Parse(time.RFC3339Nano, v)
			if part+":" == keptChained {
				st.Chained[name] = t
			} else {
				st.ChainSince[name] = t
			}
		}
		if err != nil {
			return fmt.Errorf("the triggers' state, %s: %w", k, err)
		}
	}
	slices.SortStableFunc(st.Active, func(a, b activeRun) int { return a.Started.Compare(b.Started) })
	for _, xs := range st.Waiting {
		slices.SortFunc(xs, func(a, b waitingEvent) int { return cmp.Compare(a.Seq, b.Seq) })
	}
	byQueued := func(a, b heldRun) int { return a.Run.Queued.Compare(b.Run.Queued) }
	slices.SortStableFunc(queued, byQueued)
	slices.SortStableFunc(starting, byQueued)

	e.mu.Lock()
	defer e.mu.Unlock()
	e.state, e.rates, e.problems = st, nil, map[string]map[string]string{}
	for _, h := range queued {
		e.enqueue(h.Key, h.Run)
	}
	for _, h := range starting {
		h.Run.NotBefore = time.Unix(0, 0) // due
		e.enqueue(h.Key, h.Run)
	}
	for _, f := range e.feeds() {
		p, ok := feeds[f.name]
		if !ok {
			p.Since = e.s.now().Truncate(time.Second) // as coarse as event times may be
		}
		f.cursor, f.since = p.Cursor, p.Since
	}
	e.saveState()
	return nil
}

// saveState keeps the state, how far the feeds were read with it: both or
// neither, so no event is passed over that still waits. What can't be
// written now is with the next save; e.mu is held.
func (e *evaluator) saveState() {
	all := map[string]string{}
	put := func(k string, v any) {
		b, _ := json.Marshal(v)
		all[k] = string(b)
	}
	for _, f := range e.feeds() {
		put(keptFeed+f.name, keptPosition{Cursor: f.cursor, Since: f.since.UTC()})
	}
	for _, a := range e.state.Active {
		put(keptActive+a.Engine+"/"+a.ID, a)
	}
	for key, qs := range e.state.Queued {
		for _, q := range qs {
			put(keptQueued+key+"#"+q.Decision.Run, heldRun{key, q})
		}
	}
	for _, h := range e.state.Starting {
		put(keptStarting+h.Key+"#"+h.Run.Decision.Run, h)
	}
	for key, xs := range e.state.Waiting {
		for _, x := range xs {
			put(keptWaiting+key+"#"+strconv.FormatInt(x.Seq, 10), x)
		}
	}
	for k, t := range e.state.Chained {
		all[keptChained+k] = t.UTC().Format(time.RFC3339Nano)
	}
	for k, t := range e.state.ChainSince {
		all[keptChain+k] = t.UTC().Format(time.RFC3339Nano)
	}
	ctx, cancel := context.WithTimeout(context.Background(), storeTimeout)
	defer cancel()
	if err := e.kept.Save(ctx, all); err != nil {
		slog.Warn("cannot keep the triggers' state; trying again with the next change", "err", err)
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
	if t.Event != nil && q.KeyName != keyEntity {
		q.KeyName = "kind of event"
	}
	if win := t.DebounceWindow(); win > 0 {
		e.debounce(key, q, win)
		return
	}
	e.place(ctx, key, q, token)
}

// enqueue adds q to those waiting for key, in place of itself when it
// waits there already, as when its event was read twice; e.mu is held.
func (e *evaluator) enqueue(key string, q queuedRun) {
	qs := e.state.Queued[key]
	if i := slices.IndexFunc(qs, func(x queuedRun) bool { return x.Decision.Run == q.Decision.Run }); i >= 0 {
		qs[i] = q
		return
	}
	e.state.Queued[key] = append(qs, q)
}

// full says whether as many runs wait for q's trigger as are kept, and
// records it: whoever sends a trigger's events chooses what tells their
// keys apart, so newer ones don't always take the place of older. e.mu is
// held, and released while recording.
func (e *evaluator) full(q queuedRun) bool {
	n := 0
	for _, qs := range e.state.Queued {
		for _, x := range qs {
			if x.Workflow == q.Workflow && x.Trigger == q.Trigger && x.Decision.Run != q.Decision.Run {
				n++
			}
		}
	}
	if n < maxWaiting {
		return false
	}
	e.mu.Unlock()
	defer e.mu.Lock()
	d := q.Decision
	d.Time, d.Reason, d.Message = e.s.now().UTC(), reasonRateLimited, fmt.Sprintf("%d of the trigger's runs wait already, the most kept", maxWaiting)
	e.s.triggerDecisions.WithLabelValues(d.Reason).Inc()
	e.recordRef(q.Workflow, q.Trigger, d)
	return true
}

// supersede drops the runs waiting for key for another change than event,
// recording why; e.mu is held, and released while recording. With policy
// allow, no run takes another's place but in its debounce: those waiting
// for their engine stay.
func (e *evaluator) supersede(key, event, policy, msg string) {
	var gone []queuedRun
	e.state.Queued[key] = slices.DeleteFunc(e.state.Queued[key], func(q queuedRun) bool {
		if q.Decision.Event != event && (policy != policyAllow || q.Attempt == 0) {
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
	e.supersede(key, q.Decision.Event, q.Policy, "A newer change came within the debounce")
	if e.full(q) {
		e.mu.Unlock()
		return
	}
	e.enqueue(key, q)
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
		if e.stopRun(ctx, p, token) {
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
		e.supersede(key, d.Event, q.Policy, "A newer change came while it waited")
		if e.full(q) {
			e.mu.Unlock()
			return
		}
		q.Queued, q.NotBefore = e.s.now().UTC(), time.Time{}
		e.enqueue(key, q)
		e.saveState()
		id := prev.ID
		e.mu.Unlock()
		d.Reason, d.Message = reasonQueued, "Waits for run "+id+" of the same "+cmp.Or(q.KeyName, keyRef)+" to end"
		e.s.triggerDecisions.WithLabelValues(reasonQueued).Inc()
		e.recordRef(q.Workflow, q.Trigger, d)
		return
	}
	if q.Policy != policyAllow {
		// An older change's run its engine couldn't start yet mustn't
		// start after this one.
		e.supersede(key, d.Event, q.Policy, "A newer change came while it waited for its engine")
	}
	e.mu.Unlock()
	e.startNow(ctx, key, q, token)
}

// startNow starts the run and follows it, unless its trigger started too
// many in the last minute. While its engine can't be reached the run waits,
// and is started again.
func (e *evaluator) startNow(ctx context.Context, key string, q queuedRun, token string) {
	d := q.Decision
	d.Time = e.s.now().UTC()
	if q.Attempt == 0 && !e.allowRate(q.Workflow, q.Trigger, cmp.Or(q.PerMinute, catalogspec.DefaultRateLimit)) {
		d.Reason, d.Message = reasonRateLimited, fmt.Sprintf("The trigger started %d runs in the last minute, its rateLimit", cmp.Or(q.PerMinute, catalogspec.DefaultRateLimit))
		e.s.triggerDecisions.WithLabelValues(d.Reason).Inc()
		e.recordRef(q.Workflow, q.Trigger, d)
		return
	}
	ns, name := refParts(q.Workflow)
	reason, msg, id := e.startRun(ctx, q.Engine, ns, name, token, q.Body)
	if reason != reasonStarted && ctx.Err() != nil {
		return // stopping: it is started at the next start
	}
	if reason == reasonStartFailed && e.tryLater(key, q) {
		return
	}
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

// tryLater has a run wait to be started again, false when it was tried
// often enough or as many wait as are kept.
func (e *evaluator) tryLater(key string, q queuedRun) bool {
	if q.Attempt >= len(e.retries) {
		return false
	}
	q.Queued, q.NotBefore = e.s.now().UTC(), e.retryAfter(q.Attempt)
	q.Attempt++
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.full(q) {
		return true // said already
	}
	e.enqueue(key, q)
	e.saveState()
	e.wakeAt(q.NotBefore)
	return true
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

// releaseDue starts, or queues, the runs whose wait is over: their debounce
// or the wait for their engine has passed, or no run of their key goes on
// any more.
func (e *evaluator) releaseDue(ctx context.Context) {
	now := e.s.now()
	e.mu.Lock()
	going := map[string]bool{}
	for _, a := range e.state.Active {
		going[a.Key] = true
	}
	for _, h := range e.state.Starting {
		going[h.Key] = true
	}
	var ready []heldRun
	for key, qs := range e.state.Queued {
		e.state.Queued[key] = slices.DeleteFunc(qs, func(q queuedRun) bool {
			due := !going[key]
			if !q.NotBefore.IsZero() {
				due = !now.Before(q.NotBefore)
			}
			if due {
				ready = append(ready, heldRun{key, q})
			}
			return due
		})
		if len(e.state.Queued[key]) == 0 {
			delete(e.state.Queued, key)
		}
	}
	if len(ready) > 0 {
		e.state.Starting = append(e.state.Starting, ready...)
		e.saveState()
	}
	e.mu.Unlock()
	slices.SortStableFunc(ready, func(a, b heldRun) int { return a.Run.Queued.Compare(b.Run.Queued) })
	// Each engine's in order, so one that doesn't answer holds up its own.
	engines := map[string][]heldRun{}
	for _, r := range ready {
		engines[r.Run.Engine] = append(engines[r.Run.Engine], r)
	}
	var wg sync.WaitGroup
	for _, rs := range engines {
		wg.Go(func() { e.releaseAll(ctx, rs) })
	}
	wg.Wait()
}

// releaseAll releases runs, one after another.
func (e *evaluator) releaseAll(ctx context.Context, ready []heldRun) {
	for _, r := range ready {
		if ctx.Err() == nil {
			e.release(ctx, r.Key, r.Run)
		}
		if ctx.Err() != nil {
			return // those left stay in Starting, for the next start
		}
		e.mu.Lock()
		e.state.Starting = slices.DeleteFunc(e.state.Starting, func(h heldRun) bool { return h.Key == r.Key && h.Run.Decision.Run == r.Run.Decision.Run })
		e.saveState()
		e.mu.Unlock()
	}
}

// release starts a run that waited, if its trigger would start it now: what
// allowed it may have changed since.
func (e *evaluator) release(ctx context.Context, key string, q queuedRun) {
	q.NotBefore = time.Time{}
	token, reason, msg := e.recheck(withAttempt(ctx, &attempt{last: true}), q)
	switch {
	case ctx.Err() != nil:
		return
	case reason == "":
		e.place(ctx, key, q, token)
		return
	case reason == reasonStartFailed && e.tryLater(key, q):
		return
	}
	d := q.Decision
	d.Time, d.Reason, d.Message = e.s.now().UTC(), reason, msg
	e.s.triggerDecisions.WithLabelValues(reason).Inc()
	e.recordRef(q.Workflow, q.Trigger, d)
}

// recheck asks again what a run's trigger asked before the run waited:
// that the trigger is there, with its account and engine, that the account
// is the owner's and may still see what it is told of, and that nothing is
// suspended or paused. It answers the account's token, or why the run
// doesn't start.
func (e *evaluator) recheck(ctx context.Context, q queuedRun) (token, reason, msg string) {
	wfs, complete := e.workflows.Load(ctx)
	w, t, gone := findTrigger(wfs, q.Workflow, q.Trigger)
	switch {
	case gone != "" && !complete:
		return "", reasonStartFailed, "Couldn't read the Workflow from the catalog"
	case gone != "":
		return "", reasonWorkflowNotReady, gone
	case unreadable(t) != "":
		return "", reasonAccount, unreadable(t)
	case accountRef(t.ServiceAccount) != q.Account:
		return "", reasonAccount, "The trigger got another service account while the run waited"
	case w.e.Spec.Engine != q.Engine:
		return "", reasonWorkflowNotReady, "The Workflow got another engine while the run waited"
	}
	if suspended, _ := w.e.suspendedAt(e.s.now()); suspended {
		return "", reasonSuspended, "The Workflow is suspended"
	}
	if token, reason, msg = e.takeOn(ctx, w, q.Account); reason != "" {
		return "", reason, msg
	}
	if ref := q.Decision.Subject; ref != "" {
		allowed, err := e.maySeeEvents(ctx, token, ref)
		if err != nil {
			return "", reasonStartFailed, unreachable(ctx, "Couldn't check whether "+q.Account+" may see the event", err)
		}
		if !allowed {
			return "", reasonEventNotReadable, q.Account + " can't see the event any more"
		}
	}
	_, paused, err := e.fieldTypes(ctx, w, token)
	switch {
	case errors.Is(err, errRetry):
		return "", reasonStartFailed, unreachable(ctx, "Couldn't read the workflow from its engine, "+q.Engine, err)
	case err != nil:
		return "", reasonWorkflowNotReady, err.Error()
	case paused:
		return "", reasonPaused, "The workflow is paused in its engine, " + q.Engine + ": nothing starts until it's resumed there"
	}
	return token, "", ""
}

// refParts is a workflow ref's namespace and name.
func refParts(ref string) (string, string) {
	_, nn, _ := strings.Cut(ref, ":")
	ns, name, _ := strings.Cut(nn, "/")
	return ns, name
}

// through is the ref a run is seen through at its engine: the entity it is
// for, or the Workflow when it is for none.
func (a activeRun) through() string { return cmp.Or(a.Entity, a.Workflow) }

// stopRun ends a run as the account, reporting whether it did: stop for one
// that runs, cancel for one its engine still has in its queue.
func (e *evaluator) stopRun(ctx context.Context, a activeRun, token string) bool {
	path := "/_kigumi/cap/workflow.v1@" + a.Engine + "/runs/" + url.PathEscape(a.ID) + "/actions"
	for _, action := range []string{workflowruns.ActionStop, workflowruns.ActionCancel} {
		b, _ := json.Marshal(map[string]any{"entity": a.through(), "action": action})
		code, body, err := e.s.coreCall(ctx, http.MethodPost, token, path, b)
		if err == nil && code >= 200 && code <= 299 {
			return true
		}
		slog.InfoContext(ctx, "cannot stop a trigger's older run", "run", a.ID, "action", action, "status", code, "err", err, "answer", errorMessage(body))
		// 409 is a state the action isn't for, 422 an action the engine lacks.
		if err != nil || code != http.StatusConflict && code != http.StatusUnprocessableEntity {
			return false
		}
	}
	return false
}

// sweep reads each run being followed, as its account; one that ended
// reports its status and lets the next of its key start.
func (e *evaluator) sweep(ctx context.Context) {
	e.mu.Lock()
	active := slices.Clone(e.state.Active)
	e.mu.Unlock()
	down := map[string]bool{} // engines that didn't answer, asked again at the next sweep
	for _, a := range active {
		if ctx.Err() != nil {
			return
		}
		if down[a.Engine] && e.s.now().Sub(a.Started) <= forgetActive {
			continue
		}
		token, _, err := e.assume.Assume(ctx, a.Account, a.Workflow)
		if err != nil {
			if !errors.Is(err, serviceaccount.ErrUnavailable) && e.s.now().Sub(a.Started) > forgetActive {
				e.ended(ctx, a, "")
			}
			continue
		}
		status, code := e.runStatus(ctx, a, token)
		down[a.Engine] = code == 0 || code >= 500
		switch {
		case ctx.Err() != nil:
			return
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
	path := "/_kigumi/cap/workflow.v1@" + a.Engine + "/runs/" + url.PathEscape(a.ID) + "?" + url.Values{"entity": {a.through()}}.Encode()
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

// ended stops following a, reports its status, and has the runs waiting
// for its key start once none of the key's runs is still going.
func (e *evaluator) ended(ctx context.Context, a activeRun, status string) {
	e.mu.Lock()
	e.state.Active = slices.DeleteFunc(e.state.Active, func(x activeRun) bool { return x.ID == a.ID && x.Engine == a.Engine })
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
	e.releaseDue(ctx)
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
