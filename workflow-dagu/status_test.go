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
		ns + " LastRun message": "Run r1 failed at " + watchNow.Add(-time.Minute).UTC().Format("2006-01-02 15:04 UTC")} {
		if st[k] != want {
			t.Errorf("%s = %q, want %q", k, st[k], want)
		}
	}

	// Dagu away: Ready is not known, the rest stays.
	wd.hook = func(w http.ResponseWriter, r *http.Request) bool {
		w.WriteHeader(http.StatusBadGateway)
		return true
	}
	wd.s.reportWorkflows(ctx)
	deadline := time.Now().Add(5 * time.Second)
	for got(5)[ns+" Ready"] != "Unknown EngineUnavailable" && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if st = got(5); st[ns+" Ready"] != "Unknown EngineUnavailable" || st[ns+" LastRun"] != "False Failed" || st[ns+" Scheduled"] != "False Paused Info" {
		t.Errorf("Dagu away: %v", st)
	}

	// Its schedule taken out of the DAG: no Scheduled.
	wd.hook, wd.suspended = nil, false
	wd.dag = `{"dag": {"paramDefs": []}}`
	wd.s.reportWorkflows(ctx)
	deadline = time.Now().Add(5 * time.Second)
	for got(4)[ns+" Scheduled"] != "" && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if st = got(4); st[ns+" Scheduled"] != "" || st[ns+" Ready"] != "True Found" {
		t.Errorf("no schedule: %v", st)
	}
}
