package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

var watchNow = time.Date(2026, 11, 15, 12, 0, 0, 0, time.UTC)

// watching makes wd's server watch from a new data directory, as if first
// started an hour before watchNow.
func watching(t *testing.T, wd *world) string {
	t.Helper()
	dir := t.TempDir()
	w, err := openWatcher(dir, watchNow.Add(-time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	wd.s.watcher = w
	wd.s.now = func() time.Time { return watchNow }
	return dir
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
		"link": "/catalog/workflow/default/new-service/-/catalog-dagu/workflows#run=create-service/r1",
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
	dir := watching(t, wd)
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
	w, err := openWatcher(dir, watchNow)
	if err != nil {
		t.Fatal(err)
	}
	if !w.state.Since.Equal(watchNow.Add(-time.Hour)) || len(w.state.Seen) != 3 || w.state.Last["create-service"] != outcomeFailed {
		t.Errorf("state = %+v", w.state)
	}
	if st, err := os.Stat(filepath.Join(dir, watchFileName)); err != nil || st.Mode().Perm() != 0o600 {
		t.Errorf("state file: %v %v", st, err)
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
