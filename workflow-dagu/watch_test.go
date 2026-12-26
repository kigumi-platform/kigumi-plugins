package main

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/store"
)

var watchNow = time.Date(2026, 11, 15, 12, 0, 0, 0, time.UTC)

// watching makes wd's server watch, as if first
// started an hour before watchNow.
func watching(t *testing.T, wd *world) {
	t.Helper()
	wd.s.watcher = openWatcher(t, wd.s.db, watchNow.Add(-time.Hour))
	wd.s.now = func() time.Time { return watchNow }
	wd.s.started = watchNow
}

func openWatcher(t *testing.T, db *store.DB, now time.Time) *watcher {
	t.Helper()
	w := &watcher{kept: store.NewMirror(db, "watched")}
	if err := w.load(t.Context(), now); err != nil {
		t.Fatal(err)
	}
	return w
}

func testDB(t testing.TB, dir string) *store.DB {
	t.Helper()
	db, err := store.Open(context.Background(), store.Options{DataDir: dir, Migrations: migrations})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

// run is a finished run of dag as Dagu lists it, finished at watchNow plus
// at; by is the started-by label, "" for none.
func run(dag, id, status, by string, at time.Duration) string {
	labels := []string{"service=new-service"}
	if by != "" {
		labels = append(labels, "started-by="+by)
	}
	l, _ := json.Marshal(labels)
	return fmt.Sprintf(`{"name": %q, "dagRunId": %q, "statusLabel": %q, "startedAt": %q, "finishedAt": %q, "triggerType": "manual", "labels": %s}`,
		dag, id, status, watchNow.Add(at-2*time.Minute).Format(time.RFC3339), watchNow.Add(at).Format(time.RFC3339), l)
}

// scheduled is r started on Dagu's schedule, without labels.
func scheduled(r string) string {
	r = strings.Replace(r, `"triggerType": "manual"`, `"triggerType": "scheduler"`, 1)
	return strings.Replace(r, `["service=new-service"]`, `[]`, 1)
}

func runs(rs ...string) string { return `{"dagRuns": [` + strings.Join(rs, ",") + `]}` }

const watchedWorkflows = `{"items": [
 {"kind": "Workflow", "metadata": {"name": "new-service", "namespace": "default", "title": "Create a service"},
  "spec": {"engine": "workflow-dagu", "workflow": "create-service", "owner": "dev"}},
 {"kind": "Workflow", "metadata": {"name": "loud", "namespace": "default",
   "annotations": {"kigumi/notify": "ops, user:bob, group:infra/sre", "kigumi/notify-on": "finished"}},
  "spec": {"engine": "workflow-dagu", "workflow": "create-service", "owner": "dev"}},
 {"kind": "Workflow", "metadata": {"name": "elsewhere", "namespace": "default"},
  "spec": {"engine": "workflow-other", "workflow": "create-service", "owner": "other"}}]}`

func TestWatchTells(t *testing.T) {
	wd := newWorld(t)
	watching(t, wd)
	wd.workflows = watchedWorkflows
	wd.runs = runs(run("create-service", "r1", "failed", "default/alice", -time.Minute))
	if err := wd.s.watchOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(wd.notified) != 1 {
		t.Fatalf("notified %d times: %v", len(wd.notified), wd.notified)
	}
	n := wd.notified[0]
	want := map[string]any{
		"topic": topicFailed, "severity": "warning", "title": "Create a service failed", "dedupeKey": "create-service/r1",
		"link": "/catalog/workflow/default/new-service/-/workflows/runs#run=workflow-dagu/create-service~r1",
		"body": "Started by alice, took 2m0s.\nRun r1 of create-service.",
	}
	for k, v := range want {
		if n[k] != v {
			t.Errorf("%s = %v, want %v", k, n[k], v)
		}
	}
	// Started for new-service: loud, on the same DAG, is not told.
	to, _ := json.Marshal(n["to"])
	if string(to) != `["group:default/dev","user:default/alice"]` {
		t.Errorf("to = %s", to)
	}
	labels, _ := json.Marshal(n["labels"])
	if string(labels) != `{"dag":"create-service","service":"new-service","started-by":"default/alice","status":"failed","workflow":"workflow:default/new-service"}` {
		t.Errorf("labels = %s", labels)
	}

	// Told once: the next check passes over it.
	if err := wd.s.watchOnce(context.Background()); err != nil || len(wd.notified) != 1 {
		t.Fatalf("told again: %v, %d", err, len(wd.notified))
	}
}

func TestWatchOutcomes(t *testing.T) {
	wd := newWorld(t)
	watching(t, wd)
	wd.workflows = watchedWorkflows
	// Out of order, as Dagu may list them: told by when they finished.
	wd.runs = runs(
		scheduled(run("create-service", "r3", "succeeded", "", -1*time.Minute)),
		scheduled(run("create-service", "r1", "partially_succeeded", "", -3*time.Minute)),
		scheduled(run("create-service", "r2", "succeeded", "", -2*time.Minute)),
		scheduled(run("create-service", "r4", "aborted", "", -30*time.Second)),
	)
	if err := wd.s.watchOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, n := range wd.notified {
		to, _ := json.Marshal(n["to"])
		got = append(got, fmt.Sprintf("%s %s %s", n["dedupeKey"], n["topic"], to))
	}
	// Started on the schedule, for no Workflow: each running the DAG hears.
	// new-service of failures and recoveries (its owner dev); loud of
	// everything (ops, bob, sre).
	want := []string{
		`create-service/r1 run-failed ["group:default/dev","group:default/ops","group:infra/sre","user:default/bob"]`,
		`create-service/r2 run-recovered ["group:default/dev","group:default/ops","group:infra/sre","user:default/bob"]`,
		`create-service/r3 run-succeeded ["group:default/ops","group:infra/sre","user:default/bob"]`,
		`create-service/r4 run-cancelled ["group:default/ops","group:infra/sre","user:default/bob"]`,
	}
	if !slices.Equal(got, want) {
		t.Errorf("told\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if b, _ := wd.notified[0]["body"].(string); !strings.HasPrefix(b, "Started by its schedule in Dagu; some steps failed, took") {
		t.Errorf("body = %q", b)
	}
}

func TestWatchPassesOver(t *testing.T) {
	wd := newWorld(t)
	watching(t, wd)
	wd.workflows = watchedWorkflows
	// Finished before watching began: only remembered, so its success
	// after is a recovery.
	wd.runs = runs(run("create-service", "old", "failed", "default/alice", -2*time.Hour))
	if err := wd.s.watchOnce(context.Background()); err != nil || len(wd.notified) != 0 {
		t.Fatalf("told of an old run: %v %v", err, wd.notified)
	}
	// Without notify.v1, passed over as they finish.
	wd.notifyOff = true
	wd.runs = runs(run("create-service", "quiet", "failed", "default/alice", -time.Minute))
	if err := wd.s.watchOnce(context.Background()); err != nil || len(wd.notified) != 0 {
		t.Fatalf("told without notify.v1: %v %v", err, wd.notified)
	}
	// A run nobody hears of, started outside kigumi: nothing sent.
	wd.notifyOff = false
	wd.runs = runs(run("cleanup", "c1", "failed", "", -time.Minute))
	if err := wd.s.watchOnce(context.Background()); err != nil || len(wd.notified) != 0 {
		t.Fatalf("told nobody: %v %v", err, wd.notified)
	}

	// Kept across restarts.
	w := openWatcher(t, wd.s.db, watchNow)
	if !w.state.Since.Equal(watchNow.Add(-time.Hour)) || len(w.state.Seen) != 3 || w.state.Last["create-service"] != outcomeFailed {
		t.Errorf("state = %+v", w.state)
	}
}

func TestWatchRetries(t *testing.T) {
	wd := newWorld(t)
	watching(t, wd)
	wd.workflows = watchedWorkflows
	wd.runs = runs(
		run("create-service", "r1", "failed", "default/alice", -2*time.Minute),
		run("create-service", "r2", "failed", "default/alice", -time.Minute),
	)
	wd.workflows = `{"items": []}` // only the starter hears
	// Busy: neither is marked told, and r2 waits for r1.
	wd.notifyAns = 503
	wd.s.watchOnce(context.Background())
	if len(wd.notified) != 1 {
		t.Fatalf("tried %d, want 1", len(wd.notified))
	}
	wd.notifyAns = 202
	wd.s.watchOnce(context.Background())
	if len(wd.notified) != 3 || wd.notified[1]["dedupeKey"] != "create-service/r1" || wd.notified[2]["dedupeKey"] != "create-service/r2" {
		t.Fatalf("retried: %v", wd.notified)
	}
	// Refused for good: not tried again.
	wd.notifyAns = 400
	wd.runs = runs(run("create-service", "r3", "failed", "default/alice", 0))
	wd.s.watchOnce(context.Background())
	wd.s.watchOnce(context.Background())
	if len(wd.notified) != 4 {
		t.Fatalf("tried a refused one again: %d", len(wd.notified))
	}
}

func TestWatchStarterOff(t *testing.T) {
	wd := newWorld(t)
	watching(t, wd)
	c := *wd.s.cfg.Load()
	off := false
	c.Notify.Starter = &off
	wd.s.cfg.Store(&c)
	wd.runs = runs(run("create-service", "r1", "failed", "default/alice", -time.Minute))
	if err := wd.s.watchOnce(context.Background()); err != nil || len(wd.notified) != 0 {
		t.Fatalf("told the starter: %v %v", err, wd.notified)
	}
}

func TestNotifyConfig(t *testing.T) {
	for _, tc := range []struct{ notify, err string }{
		{`{}`, ""},
		{`{"interval": "1m", "lookback": "48h", "starter": false}`, ""},
		{`{"interval": "1s"}`, "notify.interval"},
		{`{"lookback": "30d"}`, "notify.lookback"},
		{`{"later": true}`, "unknown field"},
	} {
		_, err := readConfig([]byte(`{"url": "http://dagu", "notify": ` + tc.notify + `}`))
		if tc.err == "" && err != nil || tc.err != "" && (err == nil || !strings.Contains(err.Error(), tc.err)) {
			t.Errorf("%s: %v, want %q", tc.notify, err, tc.err)
		}
	}
}

// TestWatchWaitsForTheCatalog: while the catalog has not read every source,
// every run to tell waits, in order, for the next check, even with some of
// its Workflows read: the one it was started for may be missing.
func TestWatchWaitsForTheCatalog(t *testing.T) {
	wd := newWorld(t)
	watching(t, wd)
	now := watchNow
	wd.s.now = func() time.Time { return now }
	wd.incomplete = true
	wd.workflows = watchedWorkflows
	wd.runs = runs(
		run("old", "o1", "failed", "", -2*time.Hour), // before watching: passed over
		run("create-service", "r1", "failed", "default/alice", -2*time.Minute),
		run("cleanup", "c1", "failed", "", -time.Minute),
	)
	for range 2 {
		if err := wd.s.watchOnce(context.Background()); err != nil {
			t.Fatal(err)
		}
		if len(wd.notified) != 0 || len(wd.s.watcher.state.Seen) != 1 || wd.s.watcher.state.Last["create-service"] != "" {
			t.Fatalf("not held: notified %v, state %+v", wd.notified, wd.s.watcher.state)
		}
		now = now.Add(10 * time.Second)
	}

	// Complete: r1 is told; cleanup has no Workflow, so nobody hears.
	wd.incomplete = false
	if err := wd.s.watchOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(wd.notified) != 1 || wd.notified[0]["dedupeKey"] != "create-service/r1" {
		t.Fatalf("notified %v", wd.notified)
	}
	if _, ok := wd.s.watcher.state.Seen["cleanup/c1"]; !ok {
		t.Fatal("cleanup/c1 not passed over once the catalog is complete")
	}

	// A complete answer is kept for workflowsTTL, and over a later
	// incomplete one: runs are told with it.
	listed := wd.listed
	wd.runs = runs(run("create-service", "r2", "failed", "", 0))
	if err := wd.s.watchOnce(context.Background()); err != nil || wd.listed != listed || len(wd.notified) != 2 {
		t.Fatalf("%v, listed %d more, notified %v", err, wd.listed-listed, wd.notified)
	}
	wd.incomplete, wd.workflows = true, `{"items": []}`
	now = now.Add(workflowsTTL + time.Second)
	wd.runs = runs(run("create-service", "r3", "failed", "", 0))
	if err := wd.s.watchOnce(context.Background()); err != nil || wd.listed != listed+1 || len(wd.notified) != 3 {
		t.Fatalf("%v, listed %d more, notified %v", err, wd.listed-listed, wd.notified)
	}
}

// TestWatchCatalogWait: runs wait for the catalog only catalogWait after
// the plugin starts, then are told with the Workflows it has.
func TestWatchCatalogWait(t *testing.T) {
	if st := newServer(testToken, testDB(t, t.TempDir())).started; time.Since(st) > time.Minute {
		t.Fatalf("started = %v", st)
	}
	wd := newWorld(t)
	watching(t, wd)
	now := watchNow.Add(catalogWait - time.Second)
	wd.s.now = func() time.Time { return now }
	wd.incomplete = true
	wd.workflows = watchedWorkflows
	wd.runs = runs(run("create-service", "r1", "failed", "default/alice", -time.Minute))
	if err := wd.s.watchOnce(context.Background()); err != nil || len(wd.notified) != 0 {
		t.Fatalf("told before catalogWait: %v %v", err, wd.notified)
	}
	now = watchNow.Add(catalogWait)
	if err := wd.s.watchOnce(context.Background()); err != nil || len(wd.notified) != 1 {
		t.Fatalf("not told after catalogWait: %v %v", err, wd.notified)
	}
	to, _ := json.Marshal(wd.notified[0]["to"])
	if string(to) != `["group:default/dev","user:default/alice"]` {
		t.Errorf("to = %s", to)
	}
}

// TestWatchNoCatalog: the plugin requires a catalog, so runs wait for one
// as they do for a catalog that is starting, and are passed over after
// catalogWait.
func TestWatchNoCatalog(t *testing.T) {
	wd := newWorld(t)
	watching(t, wd)
	wd.noCatalog = true
	wd.runs = runs(run("cleanup", "c1", "failed", "", -time.Minute))
	if err := wd.s.watchOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, ok := wd.s.watcher.state.Seen["cleanup/c1"]; ok {
		t.Fatal("passed over before catalogWait")
	}
	wd.s.now = func() time.Time { return watchNow.Add(catalogWait) }
	if err := wd.s.watchOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, ok := wd.s.watcher.state.Seen["cleanup/c1"]; !ok || len(wd.notified) != 0 {
		t.Fatalf("held or told: notified %v, state %+v", wd.notified, wd.s.watcher.state)
	}
}

// skippedDetail is Dagu's detail of run id, aborted as its precondition,
// such as its kigumi gate, was not met.
func skippedDetail(id string) string {
	return `{"dagRunDetails": {"name": "create-service", "dagRunId": "` + id + `", "statusLabel": "aborted",
	 "preconditions": [{"condition": "kigumi workflow gate default/new-service --on-error deny", "error": "condition was not met: exit status 3"}]}}`
}

// TestWatchSkipped: a run Dagu skipped tells nobody and is the Workflows'
// LastRun as Skipped; one stopped is still told of as cancelled; Dagu not
// saying which is tried again; what is learnt is not asked again.
func TestWatchSkipped(t *testing.T) {
	wd := newWorld(t)
	watching(t, wd)
	wd.workflows = watchedWorkflows
	st := statuses(t, wd)
	wd.details = map[string]string{"s1": skippedDetail("s1"), "s2": "500"}
	wd.runs = runs(
		scheduled(run("create-service", "s1", "aborted", "", -3*time.Minute)),
		scheduled(run("create-service", "c1", "aborted", "", -2*time.Minute)),
		scheduled(run("create-service", "s2", "aborted", "", -time.Minute)),
	)
	if err := wd.s.watchOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	var told []string
	for _, n := range wd.notified {
		told = append(told, fmt.Sprint(n["dedupeKey"], " ", n["topic"]))
	}
	if !slices.Equal(told, []string{"create-service/c1 run-cancelled"}) {
		t.Errorf("told %v", told)
	}
	// Each run's report lands in turn: wait for the last.
	got := st(4)
	for deadline := time.Now().Add(5 * time.Second); got["workflow/default/loud LastRun"] != "Unknown Cancelled" && time.Now().Before(deadline); got = st(4) {
		time.Sleep(time.Millisecond)
	}
	if got := got["workflow/default/loud LastRun"]; got != "Unknown Cancelled" {
		t.Errorf("LastRun %q, want the stopped run, the last known", got)
	}
	// s2: Dagu can say now; skipped too.
	wd.details["s2"] = skippedDetail("s2")
	gets := wd.detailGets
	if err := wd.s.watchOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(wd.notified) != 1 || wd.detailGets != gets+1 {
		t.Errorf("told %d, asked Dagu %d times", len(wd.notified), wd.detailGets-gets)
	}
	// The report of the second look lands a moment later.
	got = st(4)
	for deadline := time.Now().Add(5 * time.Second); got["workflow/default/loud LastRun"] != "Unknown Skipped" && time.Now().Before(deadline); got = st(4) {
		time.Sleep(time.Millisecond)
	}
	if got["workflow/default/loud LastRun"] != "Unknown Skipped" || !strings.HasPrefix(got["workflow/default/loud LastRun message"], "Run s2 skipped at Nov 15, 2026, 11:59 UTC: a precondition") {
		t.Errorf("LastRun %q %q", got["workflow/default/loud LastRun"], got["workflow/default/loud LastRun message"])
	}
	// A skipped run is not the last outcome: a success after a failure
	// still recovers.
	if wd.s.watcher.state.Last["create-service"] != "" {
		t.Errorf("last outcome %q", wd.s.watcher.state.Last["create-service"])
	}
	if skipped, known := wd.s.skips.get(runID("create-service", "s1")); !skipped || !known {
		t.Error("s1 not remembered as skipped")
	}
	if skipped, known := wd.s.skips.get(runID("create-service", "c1")); skipped || !known {
		t.Error("c1 not remembered as stopped")
	}
}

// TestSkipsBounded: the oldest is forgotten past maxSkips.
func TestSkipsBounded(t *testing.T) {
	var k skips
	for i := range maxSkips + 1 {
		k.put(fmt.Sprint(i), true)
	}
	k.put("1", false) // known: changed in place, nothing forgotten
	if _, known := k.get("0"); known {
		t.Error("the oldest is kept")
	}
	if skipped, known := k.get("1"); skipped || !known || len(k.order) != maxSkips {
		t.Errorf("1: %v %v, %d kept", skipped, known, len(k.order))
	}
}

// TestWatchNotifyDown: a run that finishes while notifications are down, or
// while core can't tell whether they are installed, is told of once they
// are back.
func TestWatchNotifyDown(t *testing.T) {
	wd := newWorld(t)
	watching(t, wd)
	wd.workflows = watchedWorkflows
	wd.runs = runs(run("create-service", "r1", "failed", "default/alice", -time.Minute))
	wd.notifyUnknown = true
	if err := wd.s.watchOnce(context.Background()); err == nil {
		t.Error("core not answering is no error")
	}
	wd.notifyUnknown, wd.notifyDown = false, true
	if err := wd.s.watchOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(wd.notified) != 0 {
		t.Fatalf("notified %v", wd.notified)
	}
	wd.notifyDown = false
	if err := wd.s.watchOnce(context.Background()); err != nil || len(wd.notified) != 1 {
		t.Fatalf("back: %v, notified %v", err, wd.notified)
	}
}
