package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"
)

// reopen is the plugin started again on the same data directory.
func (tw *trigWorld) reopen() {
	tw.t.Helper()
	ev, err := newEvaluator(tw.s, tw.ev.dir)
	if err != nil {
		tw.t.Fatal(err)
	}
	ev.retries = tw.ev.retries
	tw.s.evaluator, tw.ev = ev, ev
	tw.t.Cleanup(ev.bg.Wait)
}

func (tw *trigWorld) causes() string {
	var out []string
	for _, b := range tw.starts {
		out = append(out, fmt.Sprint(b["cause"]))
	}
	return strings.Join(out, " ")
}

const everyDeploy = `{"name": "all", "serviceAccount": "ci", "concurrency": {"policy": "allow"}, "event": {"types": ["service.deployed"], "entities": {"kinds": ["component"]}}}`

// While its engine is away a trigger's events wait on disk, others behind
// the first, and the reading goes on; once it is back they start in order.
func TestWaitForEngine(t *testing.T) {
	tw := newDeliveryWorld(t, everyDeploy)
	tw.ev.retries = []time.Duration{time.Hour}
	tw.engineDown = true
	for _, n := range []string{"a", "b", "c"} {
		tw.send("service.deployed", "component:default/"+n, "")
	}
	begun := time.Now()
	tw.ev.catchUp(context.Background())
	if tw.ev.deliveries.cursor != "3" || len(tw.decisions()) != 0 || time.Since(begun) > 10*time.Second {
		t.Fatalf("cursor %s after %s, decisions %v", tw.ev.deliveries.cursor, time.Since(begun), tw.reasons())
	}
	tw.engineDown = false
	tw.reopen()
	tw.ev.retryWaiting(context.Background())
	if len(tw.starts) != 0 {
		t.Fatal("tried before its time")
	}
	now := time.Now().Add(2 * time.Hour)
	tw.s.now = func() time.Time { return now }
	tw.settle()
	if got := tw.causes(); got != "cd-1 cd-2 cd-3" {
		t.Errorf("started %s", got)
	}
}

// A trigger that waited gone, its events start nothing.
func TestWaitingTriggerGone(t *testing.T) {
	tw := newDeliveryWorld(t, everyDeploy)
	tw.engineDown = true
	tw.send("service.deployed", "component:default/a", "")
	tw.ev.catchUp(context.Background())
	tw.engineDown = false
	tw.workflow = strings.Replace(tw.workflow, `"name": "all"`, `"name": "other"`, 1)
	tw.ev.workflows.Forget()
	tw.settle()
	if got := tw.reasons(); len(tw.starts) != 0 || !slices.Equal(got, []string{"cd-1 WorkflowNotReady"}) {
		t.Errorf("%d started, %v", len(tw.starts), got)
	}
}

// Stopped in the middle of a page, the plugin decides nothing for want of
// time and goes on where it was.
func TestStopMidPage(t *testing.T) {
	tw := newDeliveryWorld(t, everyDeploy)
	for _, n := range []string{"a", "b"} {
		tw.send("service.deployed", "component:default/"+n, "")
	}
	ctx, cancel := context.WithCancel(context.Background())
	tw.stopAt, tw.stop = "a", cancel
	tw.ev.catchUp(ctx)
	if tw.ev.deliveries.cursor != "0" || len(tw.decisions()) != 0 || len(tw.ev.state.Waiting) != 0 {
		t.Fatalf("cursor %q, decisions %v, waiting %v", tw.ev.deliveries.cursor, tw.reasons(), tw.ev.state.Waiting)
	}
	tw.stop = nil
	tw.reopen()
	tw.ev.catchUp(context.Background())
	if got := tw.causes(); got != "cd-1 cd-2" {
		t.Errorf("started %s", got)
	}
}

// A debounced run being started when the plugin stops starts after it.
func TestStopWhileStarting(t *testing.T) {
	tw := newDeliveryWorld(t, strings.Replace(everyDeploy, `"event":`, `"debounce": "30s", "event":`, 1))
	now := time.Now()
	tw.s.now = func() time.Time { return now }
	tw.send("service.deployed", "component:default/a", "")
	tw.ev.catchUp(context.Background())
	now = now.Add(time.Minute)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	tw.ev.releaseDue(ctx)
	if len(tw.starts) != 0 {
		t.Fatal("started")
	}
	tw.reopen()
	tw.settle()
	if got := tw.reasons(); tw.causes() != "cd-1" || !slices.Equal(got, []string{"cd-1 Debounced", "cd-1 Started"}) {
		t.Errorf("started %s, %v", tw.causes(), got)
	}
}

// What let a run wait is asked again before it starts.
func TestReleaseChecksAgain(t *testing.T) {
	for name, c := range map[string]struct {
		change func(*trigWorld)
		reason string
	}{
		"nothing":        {func(*trigWorld) {}, reasonStarted},
		"trigger gone":   {func(tw *trigWorld) { tw.workflow = strings.Replace(tw.workflow, `"name": "all"`, `"name": "x"`, 1) }, reasonWorkflowNotReady},
		"account":        {func(tw *trigWorld) { tw.workflow = strings.Replace(tw.workflow, `"ci"`, `"cd"`, 1) }, reasonAccount},
		"another team's": {func(tw *trigWorld) { tw.accounts["serviceaccount:default/ci"] = "group:default/ops" }, reasonAccount},
		"event hidden":   {func(tw *trigWorld) { tw.denied = []string{"cdevents.event.read"} }, reasonEventNotReadable},
		"suspended": {func(tw *trigWorld) {
			tw.workflow = strings.Replace(tw.workflow, `"engine":`, `"suspend": {"enabled": true}, "engine":`, 1)
		}, reasonSuspended},
	} {
		tw := newDeliveryWorld(t, strings.Replace(everyDeploy, `"event":`, `"debounce": "30s", "event":`, 1))
		now := time.Now()
		tw.s.now = func() time.Time { return now }
		tw.send("service.deployed", "component:default/a", "")
		tw.ev.catchUp(context.Background())
		c.change(tw)
		tw.ev.workflows.Forget()
		tw.reopen() // no account taken on before the change is remembered
		now = now.Add(time.Minute)
		tw.settle()
		if got := tw.reasons(); got[len(got)-1] != "cd-1 "+c.reason || (len(tw.starts) == 1) != (c.reason == reasonStarted) {
			t.Errorf("%s: %d started, %v", name, len(tw.starts), got)
		}
	}
}

// Whoever sends events can't have any number of runs wait.
func TestWaitingRunsLimit(t *testing.T) {
	tw := newDeliveryWorld(t, strings.Replace(everyDeploy, `"event":`, `"debounce": "30s", "event":`, 1))
	for i := range maxWaiting + 3 {
		tw.send("service.deployed", "component:default/a", fmt.Sprintf(`, "environment": "e%d"`, i))
	}
	tw.ev.catchUp(context.Background())
	got := tw.reasons()
	if len(tw.ev.state.Queued) != maxWaiting || got[len(got)-1] != fmt.Sprintf("cd-%d RateLimited", maxWaiting+3) {
		t.Errorf("%d wait, last %s", len(tw.ev.state.Queued), got[len(got)-1])
	}
}

// A run whose key no run holds any more starts, whatever became of the run
// it waited for.
func TestQueuedWithoutHolder(t *testing.T) {
	tw := newDeliveryWorld(t, strings.Replace(everyDeploy, `"allow"`, `"queue"`, 1))
	tw.send("service.deployed", "component:default/a", "")
	tw.send("service.deployed", "component:default/a", "")
	tw.ev.catchUp(context.Background())
	tw.ev.releaseDue(context.Background())
	if tw.causes() != "cd-1" {
		t.Fatalf("started %s", tw.causes())
	}
	tw.ev.state.Active = nil // let go of, past maxActive
	tw.ev.releaseDue(context.Background())
	if tw.causes() != "cd-1 cd-2" {
		t.Errorf("started %s", tw.causes())
	}
}

// A page too large to read is asked for with fewer events.
func TestLargePage(t *testing.T) {
	tw := newDeliveryWorld(t, everyDeploy)
	tw.pageMost = 4
	tw.send("service.deployed", "component:default/a", "")
	tw.ev.catchUp(context.Background())
	if tw.causes() != "cd-1" {
		t.Errorf("started %q", tw.causes())
	}
}

// Events from before triggers came on start nothing, also when the first
// read was cut short by a restart.
func TestSinceKept(t *testing.T) {
	tw := newTrigWorld(t, buildOnMain)
	tw.pushAt(eventPush, mainPush, time.Now().Add(-time.Hour))
	tw.pushAt(eventPush, mainPush, time.Now().Add(-time.Hour))
	tw.pushAt(eventPush, mainPush, time.Now().Add(-time.Hour))
	tw.ev.setCursor(tw.ev.scm, "1") // read so far, then stopped
	tw.reopen()
	tw.push(eventPush, mainPush)
	tw.ev.catchUp(context.Background())
	if tw.causes() != "ev-4" {
		t.Errorf("started %q", tw.causes())
	}
}

// What a decision says names neither an entity its reader may not see nor
// an address inside the installation.
func TestMessagesTellNothing(t *testing.T) {
	tw := newDeliveryWorld(t, everyDeploy)
	tw.ev.retries = nil
	tw.s.client.Transport = failFor("/entities/component/")
	tw.send("service.deployed", "component:default/secret-project", "")
	tw.ev.catchUp(context.Background())
	ds := tw.decisions()
	if len(ds) != 1 || ds[0].Reason != reasonStartFailed {
		t.Fatalf("%+v", ds)
	}
	if p := tw.ev.problemsOf("workflow:default/build"); strings.Contains(p+ds[0].Message, "secret-project") || strings.Contains(p+ds[0].Message, "127.0.0.1") {
		t.Errorf("%q", p)
	}
	items := []decision{{Subject: "component:default/x", Reason: reasonConditionFailed, Message: "about it"}}
	tw.s.hideDeliveries(httptest.NewRequest("GET", "/", nil), "", items, nil)
	if items[0].Message != "" || !items[0].SubjectHidden {
		t.Errorf("%+v", items[0])
	}
}

type failFor string

func (f failFor) RoundTrip(r *http.Request) (*http.Response, error) {
	if strings.Contains(r.URL.Path, string(f)) {
		return nil, fmt.Errorf("dial tcp %s: refused", r.URL.Host)
	}
	return http.DefaultTransport.RoundTrip(r)
}

// A followed run that ended while the engine was away starts the next one
// once it is back, also after a restart, and once.
func TestChainWaitsForEngine(t *testing.T) {
	const chained = `{"name": "after-build", "serviceAccount": "ci", "concurrency": {"policy": "allow"}, "workflowRun": {"workflow": "build", "statuses": ["succeeded"]}, "with": {"BRANCH": "{trigger.run}"}}`
	tw := newTrigWorld(t, chained)
	ctx := context.Background()
	tw.ev.workflows.Load(ctx)
	tw.engineDown = true
	for _, run := range []string{"up-1", "up-2", "up-1"} { // the first heard of twice
		tw.runStatus[run] = "succeeded"
		tw.ev.followRun(ctx, runChange{run: run, workflows: []string{"workflow:default/build"}})
	}
	if len(tw.starts) != 0 || len(tw.decisions()) != 0 {
		t.Fatalf("%d started, %v", len(tw.starts), tw.reasons())
	}
	tw.engineDown = false
	tw.reopen()
	tw.settle()
	if tw.causes() != "up-1 up-2" {
		t.Errorf("started %q, %v", tw.causes(), tw.reasons())
	}
}
