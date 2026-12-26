package main

import (
	"net/http"
	"strings"
	"testing"
)

// listRuns answers only the runs of the Workflows asked for, with the
// params asked for and the entity a run was started for; a run Dagu
// started itself is the Workflow's when it is the only one that runs its
// DAG.
func TestRunFilters(t *testing.T) {
	rw := newRunWorld(t)
	rw.workflows = `{"items": [
		{"kind": "Workflow", "metadata": {"name": "deploy", "namespace": "default"}, "spec": {"engine": "workflow-dagu", "workflow": "deploy-receipts"}},
		{"kind": "Workflow", "metadata": {"name": "lint", "namespace": "default"}, "spec": {"engine": "workflow-dagu", "workflow": "lint-receipts"}},
		{"kind": "Workflow", "metadata": {"name": "lint-again", "namespace": "default"}, "spec": {"engine": "workflow-dagu", "workflow": "lint-receipts"}}]}`
	own := []string{"service=receipts", "env=prod"}
	rw.d.runs = append([]fakeRun{
		{"deploy-receipts", "s1", "succeeded", "scheduler", own},
		{"deploy-receipts", "k1", "succeeded", "manual", append([]string{"kigumi-workflow=default/deploy", "kigumi-entity=component/default/receipts"}, own...)},
		{"lint-receipts", "l1", "succeeded", "scheduler", own},
	}, rw.d.runs...)
	rw.d.reads["deploy-receipts/s1"] = `{"dagRunDetails": {"name": "deploy-receipts", "dagRunId": "s1", "statusLabel": "succeeded", "params": "VERSION=1.4.2 GIT_SHA=3f9c2ab"}}`
	rw.d.reads["deploy-receipts/k1"] = `{"dagRunDetails": {"name": "deploy-receipts", "dagRunId": "k1", "statusLabel": "succeeded", "params": "VERSION=\"1.5.0\""}}`

	code, body := rw.get(runsPath + "?" + rcpt + "&workflow=workflow:default/deploy&params=VERSION&params=GIT_SHA")
	if code != 200 {
		t.Fatalf("%d %s", code, body)
	}
	items := itemsOf(t, body)
	if len(items) != 2 || items["deploy-receipts~s1"] == nil || items["deploy-receipts~k1"] == nil {
		t.Fatalf("items %s", body)
	}
	s1, k1 := items["deploy-receipts~s1"], items["deploy-receipts~k1"]
	if s1["workflow"] != "workflow:default/deploy" || s1["entity"] != nil {
		t.Errorf("scheduled run %v", s1)
	}
	if p, _ := s1["params"].(map[string]any); p["VERSION"] != "1.4.2" || p["GIT_SHA"] != "3f9c2ab" || len(p) != 2 {
		t.Errorf("s1 params %v", s1["params"])
	}
	if k1["entity"] != "component:default/receipts" || k1["params"].(map[string]any)["VERSION"] != "1.5.0" {
		t.Errorf("kigumi run %v", k1)
	}
	// Without params asked for, none.
	_, body = rw.get(runsPath + "?" + rcpt + "&workflow=workflow:default/deploy")
	if strings.Contains(body, `"params"`) {
		t.Errorf("params unasked: %s", body)
	}
	// A DAG two Workflows run: its scheduled runs are neither's.
	_, body = rw.get(runsPath + "?" + rcpt)
	if l1 := itemsOf(t, body)["lint-receipts~l1"]; l1 == nil || l1["workflow"] != nil {
		t.Errorf("ambiguous run %v", l1)
	}
	// A Workflow this engine does not run has none here.
	if code, body := rw.get(runsPath + "?" + rcpt + "&workflow=workflow:default/argo-one"); code != 200 || len(itemsOf(t, body)) != 0 {
		t.Errorf("another engine's: %d %s", code, body)
	}
	// While the catalog has not read every source, one it does not have may
	// be this engine's: that is not "no runs". One it has is answered.
	rw.incomplete = true
	rw.s.workflows.Forget()
	if code, body := rw.get(runsPath + "?" + rcpt + "&workflow=workflow:default/deploy&workflow=workflow:default/later"); code != http.StatusServiceUnavailable {
		t.Errorf("a Workflow not loaded yet: %d %s", code, body)
	}
	if code, body := rw.get(runsPath + "?" + rcpt + "&workflow=workflow:default/deploy"); code != 200 || len(itemsOf(t, body)) != 2 {
		t.Errorf("a loaded one meanwhile: %d %s", code, body)
	}
	for _, q := range []string{"&workflow=deploy", "&params=1BAD", "&params=A&params=B&params=C&params=D&params=E&params=F&params=G&params=H&params=I&params=J&params=K"} {
		if code, _ := rw.get(runsPath + "?" + rcpt + q); code != http.StatusBadRequest {
			t.Errorf("%s: %d", q, code)
		}
	}
}
