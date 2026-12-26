package main

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	catalogspec "kigumi.sadman.xyz/kigumi/spec/catalog"
)

// An event whose trigger can't decide now, as something it asks can't be
// reached, waits in the trigger's own queue, in the kept state: the
// other triggers go on, and a restart forgets none. The trigger's later
// events wait behind it, so they are decided in the order they came. One
// that still can't be decided after the evaluator's retries is StartFailed.

const (
	// maxWaiting is how many events, and how many runs, wait for a trigger.
	maxWaiting = 200
	// retryAtOnce is how many triggers are tried again at a time.
	retryAtOnce = 8
)

// waitingEvent is an event a trigger has yet to decide about.
type waitingEvent struct {
	Seq      int64     `json:"seq"` // its place in the queue
	Event    scmEvent  `json:"event"`
	Workflow string    `json:"workflow"`
	Trigger  string    `json:"trigger"`
	Since    time.Time `json:"since"`
	Attempt  int       `json:"attempt"`
	Next     time.Time `json:"next"`
}

// attempt is one try at deciding, in a context. Unless it is the last,
// what can't be reached makes it try again rather than decide StartFailed.
type attempt struct{ last, again bool }

type attemptKey struct{}

func withAttempt(ctx context.Context, a *attempt) context.Context {
	return context.WithValue(ctx, attemptKey{}, a)
}

func attemptOf(ctx context.Context) *attempt {
	a, _ := ctx.Value(attemptKey{}).(*attempt)
	return a
}

// undecided says a decision isn't one to keep: the plugin is stopping, so
// what failed may be only that, or the attempt is tried again.
func undecided(ctx context.Context, reason string) bool {
	if ctx.Err() != nil {
		return true
	}
	if a := attemptOf(ctx); a != nil && reason == reasonStartFailed && !a.last {
		a.again = true
		return true
	}
	return false
}

// unreachable is a decision's message for something that couldn't be
// reached. The error goes to the log only: it names addresses inside the
// installation and what was asked for, which the Workflow's readers may
// not see.
func unreachable(ctx context.Context, what string, err error) string {
	slog.WarnContext(ctx, "a trigger can't go on now", "what", what, "err", err)
	return what + ": it couldn't be reached"
}

// retryFor is how long an event is tried again.
func (e *evaluator) retryFor() time.Duration {
	var d time.Duration
	for _, r := range e.retries {
		d += r
	}
	return d
}

// retryAfter is when to try again after attempt n, counted from 0.
func (e *evaluator) retryAfter(n int) time.Time {
	if len(e.retries) == 0 {
		return e.s.now().UTC()
	}
	return e.s.now().UTC().Add(e.retries[min(n, len(e.retries)-1)])
}

// decide has a trigger decide about an event with f, or puts the event in
// the trigger's queue when others wait there already or f has to be tried
// again.
func (e *evaluator) decide(ctx context.Context, ev scmEvent, w triggerWorkflow, t catalogspec.Trigger, f func(context.Context)) {
	k := triggerKey(w.ref, t.Name)
	wait := waitingEvent{Event: ev, Workflow: strings.ToLower(w.ref), Trigger: t.Name, Since: e.s.now().UTC()}
	e.mu.Lock()
	n := len(e.state.Waiting[k])
	known := slices.ContainsFunc(e.state.Waiting[k], func(x waitingEvent) bool { return x.Event.ID == ev.ID })
	if ev.Type == eventWorkflowRun {
		// The same run again, but changed since: the one that waits may
		// have been looked at before it ended.
		known = false
	}
	if n > 0 && n < maxWaiting && !known {
		e.wait(k, wait)
	}
	e.mu.Unlock()
	switch {
	case known:
		return // read again after a restart
	case n >= maxWaiting:
		e.recordRef(w.ref, t.Name, e.waitingDecision(wait, reasonStartFailed, fmt.Sprintf("%d earlier events wait for the trigger, the most kept", maxWaiting)))
		return
	case n > 0:
		return
	}
	a := &attempt{last: len(e.retries) == 0}
	f(withAttempt(ctx, a))
	if ctx.Err() != nil || !a.again {
		return
	}
	wait.Attempt, wait.Next = 1, e.retryAfter(0)
	e.mu.Lock()
	e.wait(k, wait)
	e.mu.Unlock()
	e.wakeAt(wait.Next)
}

// wait puts x last in a trigger's queue; e.mu is held.
func (e *evaluator) wait(k string, x waitingEvent) {
	x.Seq = 1
	if xs := e.state.Waiting[k]; len(xs) > 0 {
		x.Seq = xs[len(xs)-1].Seq + 1
	}
	e.state.Waiting[k] = append(e.state.Waiting[k], x)
	e.saveState()
}

// waitingDecision is a decision about an event that waited, of which its
// Workflow's readers learn the kind only.
func (e *evaluator) waitingDecision(x waitingEvent, reason, msg string) decision {
	e.s.triggerDecisions.WithLabelValues(reason).Inc()
	kind := cmp.Or(deliveryKind(x.Event.Type), eventKind(x.Event.Type), x.Event.Type)
	d := decision{Time: e.s.now().UTC(), Workflow: x.Workflow, Trigger: x.Trigger, Event: x.Event.ID, Type: kind, Reason: reason, Message: msg}
	if deliveryKind(x.Event.Type) != "" {
		d.Subject = strings.ToLower(x.Event.Subject)
	}
	return d
}

// wakeAt has the sweep run at t.
func (e *evaluator) wakeAt(t time.Time) {
	time.AfterFunc(max(t.Sub(e.s.now()), 0), func() { poke(e.runPoke) })
}

// retryWaiting tries the events whose time has come again, each trigger's
// in order, several triggers at once so that one engine that doesn't
// answer holds up only its own.
func (e *evaluator) retryWaiting(ctx context.Context) {
	now := e.s.now()
	var due []string
	e.mu.Lock()
	for k, xs := range e.state.Waiting {
		if len(xs) > 0 && !now.Before(xs[0].Next) {
			due = append(due, k)
		}
	}
	e.mu.Unlock()
	if len(due) == 0 {
		return
	}
	wfs, complete := e.workflows.Load(ctx)
	if !complete {
		return // whether a Workflow is still there can't be told
	}
	var wg sync.WaitGroup
	slots := make(chan struct{}, retryAtOnce)
	for _, k := range due {
		slots <- struct{}{}
		wg.Go(func() {
			defer func() { <-slots }()
			e.retryTrigger(ctx, k, wfs)
		})
	}
	wg.Wait()
}

// retryTrigger goes through a trigger's waiting events until one has to
// wait on.
func (e *evaluator) retryTrigger(ctx context.Context, k string, wfs []triggerWorkflow) {
	for ctx.Err() == nil {
		e.mu.Lock()
		if len(e.state.Waiting[k]) == 0 {
			e.mu.Unlock()
			return
		}
		x := e.state.Waiting[k][0]
		e.mu.Unlock()
		a := &attempt{last: e.s.now().Sub(x.Since) >= e.retryFor()}
		w, t, gone := findTrigger(wfs, x.Workflow, x.Trigger)
		if gone != "" {
			e.recordRef(x.Workflow, x.Trigger, e.waitingDecision(x, reasonWorkflowNotReady, gone))
		} else {
			e.redecide(withAttempt(ctx, a), x.Event, w, t)
		}
		if ctx.Err() != nil {
			return // it stays, for the next start
		}
		e.mu.Lock()
		if a.again {
			x.Attempt, x.Next = x.Attempt+1, e.retryAfter(x.Attempt)
			e.state.Waiting[k][0] = x
		} else if e.state.Waiting[k] = slices.Delete(e.state.Waiting[k], 0, 1); len(e.state.Waiting[k]) == 0 {
			delete(e.state.Waiting, k)
		}
		e.saveState()
		e.mu.Unlock()
		if a.again {
			e.wakeAt(x.Next)
			return
		}
	}
}

// redecide has one trigger decide about an event, as evaluate does, from
// the trigger as it is now.
func (e *evaluator) redecide(ctx context.Context, ev scmEvent, w triggerWorkflow, t catalogspec.Trigger) {
	if ev.Type == eventWorkflowRun {
		var cause chainCause
		if json.Unmarshal(ev.Data, &cause) == nil && t.WorkflowRun != nil && workflowRefOf(t.WorkflowRun.Workflow) == cause.Workflow {
			e.consider(ctx, w, t, cause)
		}
		return
	}
	if deliveryKind(ev.Type) != "" {
		if dl, ok := readDelivery(ctx, ev); ok && t.Event != nil && slices.Contains(t.Event.Types, deliveryKind(ev.Type)) && mayTake(w, t, strings.ToLower(ev.Subject)) {
			e.considerDelivery(ctx, ev, dl, w, t)
		}
		return
	}
	c, err := readChange(ev)
	if err != nil {
		return
	}
	if reason, files, known := match(&t, ev.Type, &c); reason == reasonStarted {
		e.start(ctx, ev, &c, lowerAll(c.Repositories), w, t, files, known, changeDecision(e.s.now(), ev, &c, w, t), false)
	}
}

// findTrigger is a Workflow's trigger as the catalog has it now, or what
// is gone.
func findTrigger(wfs []triggerWorkflow, workflow, trigger string) (triggerWorkflow, catalogspec.Trigger, string) {
	i := slices.IndexFunc(wfs, func(w triggerWorkflow) bool { return strings.EqualFold(w.ref, workflow) })
	if i < 0 {
		return triggerWorkflow{}, catalogspec.Trigger{}, "The Workflow is gone, or has no triggers any more"
	}
	j := slices.IndexFunc(wfs[i].triggers, func(t catalogspec.Trigger) bool { return t.Name == trigger })
	if j < 0 {
		return triggerWorkflow{}, catalogspec.Trigger{}, "The Workflow no longer has the trigger " + trigger
	}
	return wfs[i], wfs[i].triggers[j], ""
}

func lowerAll(in []string) []string {
	out := make([]string, len(in))
	for i, s := range in {
		out[i] = strings.ToLower(s)
	}
	return out
}
