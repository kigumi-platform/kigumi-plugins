package main

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"
)

// gateRun is a waiting run whose plan step's approval gate waits, as Dagu
// details it (verified against Dagu 2.25.8): the prompt is left as written.
const gateRun = `{"dagRunDetails": {"name": "deploy-receipts", "dagRunId": "w1", "statusLabel": "waiting",
	"params": "VERSION=1.7.0", "labels": ["service=receipts", "env=prod", "started-by=default/alice", "kigumi-workflow=default/new-service"],
	"nodes": [
		{"step": {"name": "plan", "id": "plan", "output": "PLAN", "approval": {"prompt": "Apply the plan for ${VERSION} to ${ENVIRONMENT}?", "input": ["ticket", "note"], "required": ["ticket"]}},
		 "statusLabel": "waiting", "startedAt": "2026-12-23T21:22:35+09:00", "finishedAt": "2026-12-23T21:22:36+09:00"},
		{"step": {"name": "apply", "depends": ["plan"]}, "statusLabel": "not_started"}
	]}}`

func gateWorld(t *testing.T) *runWorld {
	rw := newRunWorld(t)
	rw.d.reads["deploy-receipts/w1"] = gateRun
	rw.d.reads["deploy-receipts/w1/steps/plan/outputs"] = `{"outputVariable": {"name": "PLAN", "value": "+2 ~1 -0", "size": 8, "truncated": false}, "statusLabel": "waiting"}`
	return rw
}

// A run's waits are the engine's: read from its details, the prompt
// filled with its params, with what to review for who may read outputs.
func TestRunWaits(t *testing.T) {
	rw := gateWorld(t)
	code, body := rw.get(runsPath + "/deploy-receipts~w1?" + rcpt)
	if code != 200 {
		t.Fatalf("%d %s", code, body)
	}
	waits, _ := decode(t, body)["waits"].([]any)
	if len(waits) != 1 {
		t.Fatalf("waits %s", body)
	}
	w := waits[0].(map[string]any)
	if w["step"] != "plan" || w["prompt"] != "Apply the plan for 1.7.0 to ${ENVIRONMENT}?" || w["canDecide"] != true ||
		len(w["decisions"].([]any)) != 2 || w["since"] != "2026-12-23T21:22:36+09:00" {
		t.Errorf("wait %v", w)
	}
	if in := w["inputs"].([]any); len(in) != 2 || in[0].(map[string]any)["required"] != true || in[1].(map[string]any)["required"] != nil {
		t.Errorf("inputs %v", in)
	}
	if rv, _ := w["review"].(map[string]any); rv["value"] != "+2 ~1 -0" || rv["name"] != "PLAN" {
		t.Errorf("review %v", w["review"])
	}
	// The list has them too, without the review, which only getRun reads.
	_, body = rw.get(runsPath + "?" + rcpt + "&limit=100")
	it := itemsOf(t, body)["deploy-receipts~w1"]
	if lw, _ := it["waits"].([]any); len(lw) != 1 || lw[0].(map[string]any)["review"] != nil {
		t.Errorf("list waits %v", it["waits"])
	}
	// Without workflow.wait.use the wait shows, not as one to decide; without
	// workflow.log.read, nothing to review.
	rw.deny = permWaitUse
	_, body = rw.get(runsPath + "/deploy-receipts~w1?" + rcpt)
	if w := decode(t, body)["waits"].([]any)[0].(map[string]any); w["canDecide"] != false {
		t.Errorf("without the permission: %v", w)
	}
	rw.deny = "workflow.log.read"
	_, body = rw.get(runsPath + "/deploy-receipts~w1?" + rcpt)
	if w := decode(t, body)["waits"].([]any)[0].(map[string]any); w["review"] != nil {
		t.Errorf("review without workflow.log.read: %v", w)
	}
}

// Deciding is Dagu's: approving gives the inputs, rejecting the reason; a
// step that no longer waits is 409, and the permission is checked first.
func TestDecideWait(t *testing.T) {
	rw := gateWorld(t)
	decide := func(step, body string) (int, string) {
		rec := rw.call("POST", runsPath+"/deploy-receipts~w1/waits/"+step, body)
		return rec.Code, rec.Body.String()
	}
	code, body := decide("plan", `{"entity": "`+rcptRef+`", "decision": "approve", "inputs": {"ticket": "CHG-1"}}`)
	if code != 200 || len(rw.d.acted) != 1 || rw.d.acted[0] != `POST /api/v1/dag-runs/deploy-receipts/w1/steps/plan/approve {"inputs":{"ticket":"CHG-1"}}` {
		t.Fatalf("approve: %d %s %q", code, body, rw.d.acted)
	}
	if decode(t, body)["id"] != "deploy-receipts~w1" {
		t.Errorf("answer %s", body)
	}
	rw.d.acted = nil
	if code, body := decide("plan", `{"entity": "`+rcptRef+`", "decision": "reject", "reason": "not today"}`); code != 200 ||
		rw.d.acted[0] != `POST /api/v1/dag-runs/deploy-receipts/w1/steps/plan/reject {"reason":"not today"}` {
		t.Errorf("reject: %d %s %q", code, body, rw.d.acted)
	}
	// Dagu refusing a run that stopped waiting meanwhile is 409.
	rw.d.refuse["/approve"] = 400
	if code, body := decide("plan", `{"entity": "`+rcptRef+`", "decision": "approve"}`); code != 400 {
		t.Errorf("refused inputs: %d %s", code, body)
	}
	delete(rw.d.refuse, "/approve")
	rw.d.acted = nil
	for name, tc := range map[string]struct {
		step, body string
		code       int
	}{
		"not a waiting step": {"apply", `{"entity": "` + rcptRef + `", "decision": "approve"}`, 409},
		"bad decision":       {"plan", `{"entity": "` + rcptRef + `", "decision": "maybe"}`, 400},
		"inputs to reject":   {"plan", `{"entity": "` + rcptRef + `", "decision": "reject", "inputs": {"a": "b"}}`, 400},
		"long reason":        {"plan", `{"entity": "` + rcptRef + `", "decision": "reject", "reason": "` + strings.Repeat("x", 501) + `"}`, 400},
		"unknown field":      {"plan", `{"entity": "` + rcptRef + `", "decision": "approve", "x": 1}`, 400},
	} {
		if code, body := decide(tc.step, tc.body); code != tc.code {
			t.Errorf("%s: %d %s", name, code, body)
		}
	}
	rw.deny = permWaitUse
	if code, _ := decide("plan", `{"entity": "`+rcptRef+`", "decision": "approve"}`); code != 403 {
		t.Errorf("without the permission: %d", code)
	}
	if len(rw.d.acted) != 0 {
		t.Errorf("Dagu was asked %q", rw.d.acted)
	}
	// A run that isn't waiting has no waits to decide.
	rw.deny = ""
	rw.d.reads["deploy-receipts/w1"] = strings.Replace(gateRun, `"statusLabel": "waiting", "startedAt"`, `"statusLabel": "succeeded", "startedAt"`, 1)
	if code, _ := decide("plan", `{"entity": "`+rcptRef+`", "decision": "approve"}`); code != 409 {
		t.Errorf("decided already: %d", code)
	}
}

func TestFillPrompt(t *testing.T) {
	if got := fillPrompt("Ship ${A} and ${B}, not $A", map[string]string{"A": "1"}); got != "Ship 1 and ${B}, not $A" {
		t.Errorf("got %q", got)
	}
}

// The decision is checked with who started the run, so a policy can keep
// people from approving their own runs.
func TestDecideWaitContext(t *testing.T) {
	rw := gateWorld(t)
	rw.checks = nil
	rec := rw.call("POST", runsPath+"/deploy-receipts~w1/waits/plan", `{"entity": "`+rcptRef+`", "decision": "approve", "inputs": {"ticket": "CHG-1"}}`)
	if rec.Code != 200 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	last := rw.checks[len(rw.checks)-1]
	cx, _ := last["context"].(map[string]any)
	if last["permission"] != permWaitUse || cx["startedBy"] != "user:default/alice" || cx["decision"] != "approve" || cx["target"].(map[string]any)["ref"] != rcptRef {
		t.Errorf("check %v", last)
	}
}

// listRuns' status filter is Dagu's status codes, and the answer is
// filtered again.
func TestRunsStatusFilter(t *testing.T) {
	rw := newRunWorld(t)
	rw.d.seen = nil
	code, body := rw.get(runsPath + "?" + rcpt + "&status=waiting&status=cancelled")
	if code != 200 {
		t.Fatalf("%d %s", code, body)
	}
	if q := rw.d.seen[0].URL.Query()["status"]; strings.Join(q, ",") != "7,3,8" {
		t.Errorf("Dagu asked status %v", q)
	}
	for id, it := range itemsOf(t, body) {
		if it["status"] != "waiting" && it["status"] != "cancelled" {
			t.Errorf("%s is %v", id, it["status"])
		}
	}
	if code, _ := rw.get(runsPath + "?" + rcpt + "&status=sleeping"); code != 400 {
		t.Errorf("unknown status: %d", code)
	}
}

// A waiting run is told to the teams of its Workflows once per wait, with
// the prompt filled in; a wait pushed back and waiting again is told again;
// one no longer waiting is forgotten.
func TestWatchTellsWaits(t *testing.T) {
	wd := newWorld(t)
	watching(t, wd)
	wd.workflows = watchedWorkflows
	since := watchNow.Add(-time.Minute).Format(time.RFC3339)
	detail := func(since string) string {
		return `{"dagRunDetails": {"name": "create-service", "dagRunId": "w1", "statusLabel": "waiting", "params": "VERSION=2.0",
		 "nodes": [{"step": {"name": "plan", "approval": {"prompt": "Ship ${VERSION}?"}}, "statusLabel": "waiting", "finishedAt": "` + since + `"}]}}`
	}
	current := detail(since)
	wd.hook = func(w http.ResponseWriter, r *http.Request) bool {
		switch {
		case r.URL.Path == "/api/v1/dag-runs" && r.URL.Query().Get("status") == "7":
			w.Write([]byte(runs(`{"name": "create-service", "dagRunId": "w1", "statusLabel": "waiting", "startedAt": "` + since + `", "labels": []}`)))
		case r.URL.Path == "/api/v1/dag-runs":
			w.Write([]byte(runs()))
		case r.URL.Path == "/api/v1/dag-runs/create-service/w1":
			w.Write([]byte(current))
		default:
			return false
		}
		return true
	}
	ctx := context.Background()
	// Whose it is isn't known until the catalog has read every source.
	wd.incomplete = true
	if err := wd.s.watchOnce(ctx); err != nil || len(wd.notified) != 0 {
		t.Fatalf("told before the catalog is read: %v, %v", err, wd.notified)
	}
	wd.incomplete = false
	wd.s.workflows.Invalidate()
	if err := wd.s.watchOnce(ctx); err != nil || len(wd.notified) != 1 {
		t.Fatalf("%v, notified %v", err, wd.notified)
	}
	n := wd.notified[0]
	to, _ := json.Marshal(n["to"])
	// Both Workflows running the DAG approve: their teams are told.
	if n["topic"] != topicWaiting || !strings.HasSuffix(n["title"].(string), " waits for approval") || !strings.HasPrefix(n["body"].(string), "Ship 2.0?\n") ||
		string(to) != `["group:default/dev","group:default/ops","group:infra/sre","user:default/bob"]` {
		t.Errorf("told %v to %s", n, to)
	}
	if err := wd.s.watchOnce(ctx); err != nil || len(wd.notified) != 1 {
		t.Fatalf("told again: %v %d", err, len(wd.notified))
	}
	current = detail(watchNow.Format(time.RFC3339)) // pushed back, waiting again
	if wd.s.watchOnce(ctx); len(wd.notified) != 2 {
		t.Errorf("a new wait: notified %d", len(wd.notified))
	}
	current = strings.Replace(current, `"statusLabel": "waiting", "finishedAt"`, `"statusLabel": "succeeded", "finishedAt"`, 1)
	wd.s.watchOnce(ctx)
	if n := len(wd.s.watcher.state.Waits); n != 0 {
		t.Errorf("%d waits kept", n)
	}
}

// canDecide is the decision's own check, with the run's context: a policy
// refusing it, such as one keeping people from approving their own runs,
// leaves the wait undecidable on the page.
func TestCanDecideIsTheDecisionsCheck(t *testing.T) {
	rw := gateWorld(t)
	rw.checks = nil
	code, body := rw.get(runsPath + "/deploy-receipts~w1?" + rcpt)
	if code != 200 || !strings.Contains(string(body), `"canDecide":true`) {
		t.Fatalf("%d %s", code, body)
	}
	last := rw.checks[len(rw.checks)-1]
	if cx, _ := last["context"].(map[string]any); last["permission"] != permWaitUse || cx["startedBy"] != "user:default/alice" || cx["decision"] != "approve" {
		t.Errorf("check %v", last)
	}
	rw.denyRun = true
	if code, body := rw.get(runsPath + "/deploy-receipts~w1?" + rcpt); code != 200 || !strings.Contains(string(body), `"canDecide":false`) {
		t.Errorf("refused in context: %d %s", code, body)
	}
}

// A run's decided approvals are Dagu's: approved with its inputs, rejected
// with its reason, in the order decided; gates not yet decided are not
// among them, and who decided is left out, as Dagu has only the plugin.
func TestRunApprovals(t *testing.T) {
	rw := newRunWorld(t)
	rw.d.reads["deploy-receipts/w1"] = `{"dagRunDetails": {"name": "deploy-receipts", "dagRunId": "w1", "statusLabel": "rejected", "params": "VERSION=1.7.0",
	"labels": ["service=receipts", "started-by=default/alice"], "nodes": [
		{"step": {"name": "verify", "approval": {"prompt": "Verify?"}}, "statusLabel": "rejected", "rejectedAt": "2026-12-23T21:30:00+09:00",
		 "rejectedBy": "kigumi", "rejectionReason": "wrong build"},
		{"step": {"name": "plan", "approval": {"prompt": "Apply?", "input": ["ticket"]}}, "statusLabel": "succeeded",
		 "approvedAt": "2026-12-23T21:25:00+09:00", "approvedBy": "kigumi", "approvalInputs": {"ticket": "CHG-1"}},
		{"step": {"name": "later", "approval": {"prompt": "Later?"}}, "statusLabel": "not_started"},
		{"step": {"name": "apply"}, "statusLabel": "succeeded", "approvedAt": "2026-12-23T21:00:00+09:00"}
	]}}`
	code, body := rw.get(runsPath + "/deploy-receipts~w1?" + rcpt)
	if code != 200 {
		t.Fatalf("%d %s", code, body)
	}
	got, _ := json.Marshal(decode(t, body)["approvals"])
	want := `[{"at":"2026-12-23T21:25:00+09:00","decision":"approved","inputs":{"ticket":"CHG-1"},"step":"plan","title":"plan"},` +
		`{"at":"2026-12-23T21:30:00+09:00","decision":"rejected","reason":"wrong build","step":"verify","title":"verify"}]`
	if string(got) != want {
		t.Errorf("approvals %s", got)
	}
	if strings.Contains(string(body), "approvedBy") || strings.Contains(string(body), "rejectedBy") {
		t.Errorf("who decided, as Dagu has it, is shown: %s", body)
	}
}
