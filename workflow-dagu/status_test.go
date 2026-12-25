package main

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/catalog"
)

// statuses has wd's server report to a fake catalog, and answers the
// conditions it keeps by "ref type" as "<status> <reason>", once n are
// there.
func statuses(t *testing.T, wd *world) func(n int) map[string]string {
	var mu sync.Mutex
	got := map[string]map[string]catalog.Condition{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ref := strings.TrimPrefix(r.URL.Path, "/_kigumi/cap/entity-status.v1/entities/")
		var in struct{ Conditions []catalog.Condition }
		json.NewDecoder(r.Body).Decode(&in)
		mu.Lock()
		got[ref] = map[string]catalog.Condition{} // a report replaces all the plugin reported
		for _, c := range in.Conditions {
			got[ref][c.Type] = c
		}
		mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(srv.Close)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	wd.s.status = catalog.NewStatusReporter(srv.URL, testToken, catalog.WithStatusResend(0))
	go wd.s.status.Run(ctx)
	return func(n int) map[string]string {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for {
			mu.Lock()
			out := map[string]string{}
			for ref, cs := range got {
				for typ, c := range cs {
					out[ref+" "+typ] = strings.TrimSpace(c.Status + " " + c.Reason + " " + c.Severity)
					if typ == "LastRun" {
						out[ref+" LastRun message"] = c.Message
					}
				}
			}
			mu.Unlock()
			if len(out) >= n || time.Now().After(deadline) {
				return maps.Clone(out)
			}
			time.Sleep(time.Millisecond)
		}
	}
}

func TestWorkflowStatus(t *testing.T) {
	wd := newWorld(t)
	watching(t, wd)
	wd.workflows = `{"items": [
	 {"kind": "Workflow", "metadata": {"name": "new-service", "namespace": "default"}, "spec": {"engine": "workflow-dagu", "workflow": "create-service", "owner": "dev"}},
	 {"kind": "Workflow", "metadata": {"name": "missing", "namespace": "default"}, "spec": {"engine": "workflow-dagu", "workflow": "nope", "owner": "dev"}},
	 {"kind": "Workflow", "metadata": {"name": "elsewhere", "namespace": "default"}, "spec": {"engine": "workflow-other", "workflow": "create-service", "owner": "dev"}}]}`
	wd.dag = `{"dag": {"paramDefs": [], "schedule": [{"expression": "0 2 * * *"}]}}`
	got := statuses(t, wd)
	ctx := context.Background()
	const ns, missing = "workflow/default/new-service", "workflow/default/missing"

	wd.s.reportWorkflows(ctx)
	st := got(3)
	for k, want := range map[string]string{ns + " Ready": "True Found", ns + " Scheduled": "True Active", missing + " Ready": "False NotFound",
		missing + " Scheduled": "", "workflow/default/elsewhere Ready": ""} {
		if st[k] != want {
			t.Errorf("%s = %q, want %q", k, st[k], want)
		}
	}

	// Paused, then a run fails: both show, with Ready.
	wd.suspended = true
	wd.s.reportWorkflows(ctx)
	wd.runs = runs(run("create-service", "r1", "failed", "", -time.Minute))
	if err := wd.s.watchOnce(ctx); err != nil {
		t.Fatal(err)
	}
	st = got(5)
	for k, want := range map[string]string{ns + " Ready": "True Found", ns + " Scheduled": "False Paused Info", ns + " LastRun": "False Failed",
		ns + " LastRun message": "Run r1 failed at " + watchNow.Add(-time.Minute).UTC().Format("Jan 2, 2006, 15:04 UTC")} {
		if st[k] != want {
			t.Errorf("%s = %q, want %q", k, st[k], want)
		}
	}

	// Dagu away: Ready is not known, the rest stays. It is asked about one
	// DAG, not each in turn.
	dagAsks := 0
	wd.hook = func(w http.ResponseWriter, r *http.Request) bool {
		if strings.HasPrefix(r.URL.Path, "/api/v1/dags/") {
			dagAsks++
		}
		w.WriteHeader(http.StatusBadGateway)
		return true
	}
	// Not settled: the next round comes sooner (statusRetry).
	if wd.s.reportWorkflows(ctx) {
		t.Error("Dagu away, yet reported as settled")
	}
	if dagAsks != 1 {
		t.Errorf("Dagu away: asked about %d DAGs, want 1", dagAsks)
	}
	deadline := time.Now().Add(5 * time.Second)
	for got(5)[ns+" Ready"] != "Unknown EngineUnavailable" && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if st = got(5); st[ns+" Ready"] != "Unknown EngineUnavailable" || st[ns+" LastRun"] != "False Failed" || st[ns+" Scheduled"] != "False Paused Info" {
		t.Errorf("Dagu away: %v", st)
	}

	// Asked again at once, Dagu that failed just now is not: Unknown, no call.
	asked := 0
	wd.hook = func(w http.ResponseWriter, r *http.Request) bool { asked++; return false }
	if wd.s.reportWorkflows(ctx) || asked != 0 {
		t.Errorf("Dagu that failed just now: asked %d times, or settled", asked)
	}

	// Its schedule taken out of the DAG, after statusRetry: no Scheduled.
	wd.s.now = func() time.Time { return watchNow.Add(statusRetry) }
	wd.hook, wd.suspended = nil, false
	wd.dag = `{"dag": {"paramDefs": []}}`
	if !wd.s.reportWorkflows(ctx) {
		t.Error("Dagu back, yet not settled")
	}
	deadline = time.Now().Add(5 * time.Second)
	for got(4)[ns+" Scheduled"] != "" && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if st = got(4); st[ns+" Scheduled"] != "" || st[ns+" Ready"] != "True Found" {
		t.Errorf("no schedule: %v", st)
	}
}

// TestSuspendStatus: a Workflow's spec.suspend is enforced only when its
// DAG asks its gate; a DAG gating another Workflow is not this one's.
func TestSuspendStatus(t *testing.T) {
	wd := newWorld(t)
	watching(t, wd)
	wd.workflows = `{"items": [
	 {"kind": "Workflow", "metadata": {"name": "backup", "namespace": "default"}, "spec": {"engine": "workflow-dagu", "workflow": "create-service", "owner": "dev", "suspend": {"enabled": true}}},
	 {"kind": "Workflow", "metadata": {"name": "other", "namespace": "default"}, "spec": {"engine": "workflow-dagu", "workflow": "create-service", "owner": "dev", "suspend": {"enabled": true}}},
	 {"kind": "Workflow", "metadata": {"name": "off", "namespace": "default"}, "spec": {"engine": "workflow-dagu", "workflow": "create-service", "owner": "dev", "suspend": {"enabled": false}}}]}`
	wd.dag = `{"dag": {"paramDefs": [], "schedule": [{"expression": "0 2 * * *"}],
	 "preconditions": [{"condition": "/usr/local/bin/kigumi workflow gate 'default/backup' --run \"$DAG_NAME~$DAG_RUN_ID\" --on-error deny"}]}}`
	got := statuses(t, wd)
	wd.s.reportWorkflows(context.Background())
	st := got(8)
	for k, want := range map[string]string{
		"workflow/default/backup Suspend": "True Enforced",
		"workflow/default/other Suspend":  "False NotGated Warning",
		"workflow/default/off Suspend":    "",
	} {
		if st[k] != want {
			t.Errorf("%s = %q, want %q", k, st[k], want)
		}
	}
	// The gate taken out: not enforced any more.
	wd.dag = `{"dag": {"paramDefs": [], "schedule": [{"expression": "0 2 * * *"}]}}`
	wd.s.reportWorkflows(context.Background())
	deadline := time.Now().Add(5 * time.Second)
	for got(8)["workflow/default/backup Suspend"] != "False NotGated Warning" && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if st := got(8); st["workflow/default/backup Suspend"] != "False NotGated Warning" {
		t.Errorf("gate removed: %v", st)
	}
	// Its DAG gone: Ready says so, and Suspend goes.
	wd.hook = func(w http.ResponseWriter, r *http.Request) bool {
		if strings.HasPrefix(r.URL.Path, "/api/v1/dags/") {
			http.NotFound(w, r)
			return true
		}
		return false
	}
	wd.s.reportWorkflows(context.Background())
	deadline = time.Now().Add(5 * time.Second)
	gone := func(st map[string]string) bool { // the two are reported apart
		return st["workflow/default/backup Suspend"] == "" && st["workflow/default/backup Ready"] == "False NotFound"
	}
	for !gone(got(0)) && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if st := got(0); !gone(st) {
		t.Errorf("DAG gone: %v", st)
	}
}

func TestAsksGate(t *testing.T) {
	for cmd, want := range map[string]bool{
		`kigumi workflow gate default/backup --run "$DAG_NAME~$DAG_RUN_ID" --on-error allow`: true,
		`kigumi workflow gate --on-error deny --trigger schedule "default/backup"`:           true,
		`/opt/bin/kigumi workflow gate default/backup --trigger schedule --on-error deny`:    true,
		`kigumi workflow gate default/backup-2 --trigger schedule --on-error deny`:           false,
		`echo kigumi workflow default/backup`:                                                false,
		`kigumi-old workflow gate default/backup`:                                            false,
		`test -f /tmp/x && echo default/backup`:                                              false,
	} {
		if got := asksGate(cmd, "default/backup"); got != want {
			t.Errorf("%s: %v", cmd, got)
		}
	}
}

// TestLabeledStatus: a scheduled DAG of a Workflow that names the entities
// it is for says whether its runs carry the labels those entities' runs are
// found by, their labels annotation included; a Workflow with no named
// target, or a DAG with no schedule, says nothing.
func TestLabeledStatus(t *testing.T) {
	wd := newWorld(t)
	watching(t, wd)
	wd.configure(t, map[string]any{"labels": nil, "entityLabels": map[string]string{"service": "{name}", "env": "{labels.env}"},
		"match": map[string]any{"kinds": []string{"instance", "workflow"}}})
	wd.catalog = map[string]string{
		"instance/default/abc-prod": `{"kind": "Instance", "metadata": {"name": "abc-prod", "namespace": "default", "labels": {"env": "prod"}}}`,
		"instance/default/legacy":   `{"kind": "Instance", "metadata": {"name": "legacy", "namespace": "default", "annotations": {"kigumi/labels.workflow-dagu": "service=old"}}}`,
	}
	workflow := func(name, targets string) string {
		return `{"kind": "Workflow", "metadata": {"name": "` + name + `", "namespace": "default"}, "spec": {"engine": "workflow-dagu", "workflow": "create-service", "owner": "dev", "targets": ` + targets + `}}`
	}
	wd.workflows = `{"items": [` + strings.Join([]string{
		workflow("prod", `[{"kinds": ["instance"], "names": ["abc-prod"]}]`),
		workflow("legacy", `[{"kinds": ["instance"], "names": ["legacy"]}]`),
		workflow("any", `[{"kinds": ["instance"]}]`),
		workflow("pattern", `[{"kinds": ["instance"], "names": ["abc-*"]}]`),
	}, ",") + `]}`
	got := statuses(t, wd)
	ctx := context.Background()
	for labels, want := range map[string][2]string{
		`["service=abc-prod", "env=prod", "team=x"]`: {"True Matched", "False MissingLabels Warning"},
		`["service=old"]`: {"False MissingLabels Warning", "True Matched"},
		`["Service = ABC-Prod", "env=prod", "service=old"]`: {"True Matched", "True Matched"},
	} {
		wd.dag = `{"dag": {"paramDefs": [], "labels": ` + labels + `, "schedule": [{"expression": "0 2 * * *"}]}}`
		if !wd.s.reportWorkflows(ctx) {
			t.Fatalf("%s: not settled", labels)
		}
		// Reports are sent aside: wait for this round's.
		wants := map[string]string{"workflow/default/prod Labeled": want[0], "workflow/default/legacy Labeled": want[1],
			"workflow/default/any Labeled": "", "workflow/default/pattern Labeled": ""}
		st := got(10)
		for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); st = got(10) {
			if st["workflow/default/prod Labeled"] == want[0] && st["workflow/default/legacy Labeled"] == want[1] {
				break
			}
			time.Sleep(time.Millisecond)
		}
		for k, w := range wants {
			if st[k] != w {
				t.Errorf("%s: %s = %q, want %q", labels, k, st[k], w)
			}
		}
	}
	// No schedule: nothing.
	wd.dag = `{"dag": {"paramDefs": [], "labels": []}}`
	wd.s.reportWorkflows(ctx)
	deadline := time.Now().Add(5 * time.Second)
	for got(1)["workflow/default/prod Labeled"] != "" && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if st := got(1); st["workflow/default/prod Labeled"] != "" {
		t.Errorf("no schedule: %v", st)
	}
}
