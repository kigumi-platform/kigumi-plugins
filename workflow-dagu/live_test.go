package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/events"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/metrics"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/workflowruns"
)

// publishing has wd's server publish to a fake event hub, and answers the
// events published, once n are there, as "<type> <subject> <to,...>",
// sorted.
func publishing(t *testing.T, wd *world) func(n int) []string {
	var mu sync.Mutex
	var got []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/_kigumi/events" || r.Header.Get("Authorization") != "Bearer "+testToken {
			t.Errorf("published to %s", r.URL.Path)
		}
		var in struct{ Events []events.Event }
		json.NewDecoder(r.Body).Decode(&in)
		mu.Lock()
		for _, e := range in.Events {
			line := e.Type + " " + e.Subject + " " + strings.Join(e.To, ",")
			switch {
			case e.Type == workflowruns.RunChanged:
				// workflow.v1's own: data for plugins, to no one.
				b, _ := json.Marshal(e.Data)
				line += string(b)
			case e.Data != nil:
				t.Errorf("an event with data: %v", e)
			}
			got = append(got, line)
		}
		mu.Unlock()
		w.WriteHeader(http.StatusAccepted)
	}))
	t.Cleanup(srv.Close)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	wd.s.events = events.NewPublisher(srv.URL, testToken)
	go wd.s.events.Run(ctx)
	return func(n int) []string {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for {
			mu.Lock()
			out := slices.Clone(got)
			mu.Unlock()
			if len(out) >= n || time.Now().After(deadline) {
				slices.Sort(out)
				return out
			}
			time.Sleep(time.Millisecond)
		}
	}
}

// served is the value of series in what the plugin serves of the SDK's
// metrics, 0 when it is not there.
func served(t *testing.T, series string) float64 {
	t.Helper()
	rec := httptest.NewRecorder()
	metrics.Handler().ServeHTTP(rec, httptest.NewRequest("GET", "/", nil))
	for line := range strings.Lines(rec.Body.String()) {
		if v, ok := strings.CutPrefix(line, series+" "); ok {
			f, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
			if err != nil {
				t.Fatal(err)
			}
			return f
		}
	}
	return 0
}

// liveRunOf is a run as Dagu lists it, of status, started for the entity
// abc by alice.
func liveRunOf(id, status string) string {
	r := run("create-service", id, status, "default/alice", 0)
	return strings.Replace(r, `"service=new-service"`, `"service=new-service","kigumi-entity=component/default/abc"`, 1)
}

// TestLiveRuns: the first look tells of nothing; a run that changes, comes
// or goes is told of for its Workflow and its entity, to who started it,
// the Workflow's team and the entity's owner; one that finishes has the
// finished runs told of at once.
func TestLiveRuns(t *testing.T) {
	wd := newWorld(t)
	wd.workflows = watchedWorkflows
	wd.full = map[string]string{"component/default/abc": `{"kind": "Component", "metadata": {"name": "abc", "namespace": "default"}, "spec": {"owner": "payments"}}`}
	wd.s.now = func() time.Time { return watchNow } // the runs started in the window
	got := publishing(t, wd)
	ctx := context.Background()
	look := func() bool {
		t.Helper()
		active, err := wd.s.lookAtRuns(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return active
	}

	started, finishedOK, skipped := served(t, `workflow_runs_started_total{trigger="manual"}`), served(t, `workflow_runs_finished_total{result="succeeded"}`), served(t, `workflow_runs_finished_total{result="skipped"}`)
	wd.runs = runs(liveRunOf("r1", "running"))
	if !look() {
		t.Error("a running run is not active")
	}
	if !look() {
		t.Error("still running, not active")
	}
	if evs := got(0); len(evs) != 0 {
		t.Fatalf("told of %v before anything changed", evs)
	}
	to := "group:default/dev,group:default/payments,user:default/alice"
	want := []string{
		"workflow-dagu.run.changed.v1 component:default/abc " + to,
		"workflow-dagu.run.changed.v1 workflow:default/new-service " + to,
		`workflow.run.changed.v1 component:default/abc {"entity":"component:default/abc","run":"create-service~r1","startedBy":"user:default/alice","workflows":["workflow:default/new-service"]}`,
	}
	wd.runs = runs(liveRunOf("r1", "succeeded"))
	if look() {
		t.Error("a finished run is active")
	}
	if evs := got(3); !slices.Equal(evs, want) {
		t.Errorf("finished: %q", evs)
	}
	if n := served(t, `workflow_runs_finished_total{result="succeeded"}`) - finishedOK; n != 1 {
		t.Errorf("succeeded counted %v times", n)
	}
	if n := served(t, `workflow_runs_started_total{trigger="manual"}`) - started; n != 0 {
		t.Errorf("a run from before the first look counted started %v times", n)
	}
	select {
	case <-wd.s.watchKick:
	default:
		t.Error("a finished run did not have finished runs told of")
	}
	wd.runs = runs(liveRunOf("r1", "succeeded"), liveRunOf("r2", "queued"))
	if !look() {
		t.Error("a queued run is not active")
	}
	if evs := got(6); len(evs) != 6 {
		t.Errorf("new run: %q", evs)
	}
	if n := served(t, `workflow_runs_started_total{trigger="manual"}`) - started; n != 1 {
		t.Errorf("a new run counted started %v times", n)
	}
	if n := served(t, `workflow_runs_active{status="queued"}`); n != 1 {
		t.Errorf("%v queued", n)
	}
	select {
	case <-wd.s.watchKick:
		t.Error("a queued run had finished runs told of")
	default:
	}
	// r2 skipped by Dagu: learnt before it is told of.
	wd.details = map[string]string{"r2": skippedDetail("r2")}
	wd.runs = runs(liveRunOf("r1", "succeeded"), liveRunOf("r2", "aborted"))
	look()
	if evs := got(9); len(evs) != 9 {
		t.Errorf("skipped: %q", evs)
	}
	if skipped, _ := wd.s.skips.get(runID("create-service", "r2")); !skipped {
		t.Error("a skipped run told of before it is known skipped")
	}
	if n := served(t, `workflow_runs_finished_total{result="skipped"}`) - skipped; n != 1 {
		t.Errorf("skipped counted %v times", n)
	}
	if n := served(t, `workflow_runs_active{status="queued"}`); n != 0 {
		t.Errorf("%v queued after it finished", n)
	}
	<-wd.s.watchKick
	// r2 deleted: told of with what is known of it, its DAG.
	wd.runs = runs(liveRunOf("r1", "succeeded"))
	look()
	if evs := got(12); len(evs) != 12 {
		t.Errorf("deleted: %q", evs)
	}
	// Dagu away: an error, nothing told, and what was known kept.
	wd.runs = "not json"
	if _, err := wd.s.lookAtRuns(ctx); err == nil {
		t.Error("no error from Dagu's garbage")
	}
	wd.runs = runs(liveRunOf("r1", "succeeded"))
	look()
	if evs := got(13); len(evs) != 12 {
		t.Errorf("told after Dagu came back with nothing new: %q", evs[12:])
	}
}

// TestLiveRunNobody: a run nobody is likely to watch, such as one Dagu's
// schedule started of a Workflow without an owner, is published to no
// browser; plugins still hear workflow.v1's own event, for its Workflow.
func TestLiveRunNobody(t *testing.T) {
	wd := newWorld(t)
	wd.workflows = `{"items": [{"kind": "Workflow", "metadata": {"name": "new-service", "namespace": "default"},
	 "spec": {"engine": "workflow-dagu", "workflow": "create-service"}}]}`
	got := publishing(t, wd)
	wd.runs = runs(scheduled(run("create-service", "r1", "running", "", 0)))
	wd.s.lookAtRuns(context.Background())
	wd.runs = runs(scheduled(run("create-service", "r1", "failed", "", 0)))
	wd.s.lookAtRuns(context.Background())
	want := []string{`workflow.run.changed.v1 workflow:default/new-service {"run":"create-service~r1","workflows":["workflow:default/new-service"]}`}
	if evs := got(1); !slices.Equal(evs, want) {
		t.Errorf("published %q", evs)
	}
}

// TestLiveStartedLabel: a run started for an entity is labelled with it,
// and the label is the plugin's own.
func TestLiveStartedLabel(t *testing.T) {
	for ref, want := range map[string]string{
		"component:default/abc":                         "component/default/abc",
		"policy.rbac.kigumi:infra/Main":                 "policy.rbac.kigumi/infra/main",
		"component:default/" + strings.Repeat("a", 300): "",
		"nonsense": "",
	} {
		if got := entityLabelValue(ref); got != want {
			t.Errorf("%s: %q, want %q", ref, got, want)
		}
		if want != "" && labelRef(want) != strings.ToLower(ref) {
			t.Errorf("%s: back is %q", ref, labelRef(want))
		}
	}
	if _, err := readLabel(entityLabel, "{name}"); err == nil {
		t.Errorf("%s may be set in the config", entityLabel)
	}
}

// TestLiveWaitsForCatalog: a run that changes before the catalog has read
// every source is told of once it has, for its Workflow.
func TestLiveWaitsForCatalog(t *testing.T) {
	wd := newWorld(t)
	wd.workflows = watchedWorkflows
	wd.s.now = func() time.Time { return watchNow }
	wd.s.started = watchNow
	got := publishing(t, wd)
	ctx := context.Background()
	wd.runs = runs(liveRunOf("r1", "running"))
	wd.s.lookAtRuns(ctx)
	wd.incomplete = true
	wd.s.workflows.Invalidate()
	wd.runs = runs(liveRunOf("r1", "succeeded"))
	if active, err := wd.s.lookAtRuns(ctx); !active || err != nil {
		t.Errorf("active %v, %v: the change is looked at again soon", active, err)
	}
	wd.incomplete = false
	wd.s.workflows.Invalidate()
	wd.s.lookAtRuns(ctx)
	if evs := got(3); len(evs) == 0 || !strings.Contains(strings.Join(evs, " "), `"workflows":["workflow:default/new-service"]`) {
		t.Errorf("told %v", evs)
	}
}
