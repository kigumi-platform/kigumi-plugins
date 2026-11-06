package main

import (
	"encoding/json"
	"strings"
	"testing"
)

// runReads are Dagu's answers to reads of run r1, by path after
// /api/v1/dag-runs/.
var runReads = map[string]string{
	"deploy receipts/r1": `{"dagRunDetails": {"name": "deploy receipts", "dagRunId": "r1", "statusLabel": "succeeded",
		"queuedAt": "-", "startedAt": "2026-11-06T20:37:56+09:00", "finishedAt": "2026-11-06T20:38:05+09:00",
		"triggerType": "manual", "triggerActor": "alice", "params": "VERSION=1.4.2", "log": "/var/dagu/logs/x.log",
		"nodes": [
			{"step": {"name": "build", "description": "Build the image", "commands": [{"command": "make", "args": ["image"]}],
				"output": "IMAGE", "dir": "/home/dagu", "executorConfig": {"type": "docker"}},
			 "statusLabel": "succeeded", "startedAt": "2026-11-06T20:37:56+09:00", "finishedAt": "2026-11-06T20:37:58+09:00",
			 "stdout": "/var/dagu/logs/build.out"},
			{"step": {"name": "deploy", "depends": ["build"], "inferredDepends": ["build"], "timeoutSec": 60,
				"preconditions": [{"condition": "$ENV", "expected": "prod"}]},
			 "statusLabel": "not started", "startedAt": "-", "finishedAt": "-"}
		],
		"onSuccess": {"step": {"name": "onSuccess", "script": "echo done"}, "statusLabel": "succeeded"},
		"onFailure": {"step": {"name": ""}}}}`,
	"deploy receipts/r1/outputs":             `{"outputs": {"image": "registry.local/receipts:1.4.2", "count": 3}}`,
	"deploy receipts/r1/steps/build/outputs": `{"outputs": [{"name": "TAG", "value": "1.4.2", "size": 5}], "outputVariable": {"name": "IMAGE", "value": "registry.local/receipts:1.4.2", "size": 29}}`,
}

func TestRun(t *testing.T) {
	s, _ := fakes(t)
	rec := call(s, "GET", "/api/catalog-dagu/run?ref=component:default/receipts&dag=deploy%20receipts&id=r1", "", "X-Kigumi-Identity", "id")
	if rec.Code != 200 {
		t.Fatalf("run: %d %s", rec.Code, rec.Body)
	}
	// Paths on Dagu's host and executor settings are not passed on.
	for _, leak := range []string{"/var/dagu", "/home/dagu", "executorConfig", "docker"} {
		if strings.Contains(rec.Body.String(), leak) {
			t.Errorf("answer has %q: %s", leak, rec.Body)
		}
	}
	var ans runDetail
	json.Unmarshal(rec.Body.Bytes(), &ans)
	if ans.DAG != "deploy receipts" || ans.Status != "succeeded" || ans.QueuedAt != "" || ans.TriggerActor != "alice" ||
		ans.URL != "https://dagu.example.com/dag-runs/deploy%20receipts/r1" || len(ans.Steps) != 2 {
		t.Fatalf("answer = %+v", ans)
	}
	build, deploy := ans.Steps[0], ans.Steps[1]
	if build.Output != "IMAGE" || len(build.Commands) != 1 || build.Commands[0].Args[0] != "image" || len(build.Depends) != 0 {
		t.Errorf("build = %+v", build)
	}
	if deploy.StartedAt != "" || len(deploy.Depends) != 1 || deploy.TimeoutSec != 60 || len(deploy.Conditions) != 1 || deploy.Conditions[0] != "$ENV == prod" {
		t.Errorf("deploy = %+v", deploy)
	}
	if len(ans.Handlers) != 1 || ans.Handlers["success"].Script != "echo done" {
		t.Errorf("handlers = %+v", ans.Handlers)
	}
	if ans.Outputs["image"] != "registry.local/receipts:1.4.2" || ans.Outputs["count"] != "3" {
		t.Errorf("outputs = %+v", ans.Outputs)
	}

	rec = call(s, "GET", "/api/catalog-dagu/step-outputs?ref=component:default/receipts&dag=deploy%20receipts&id=r1&step=build", "", "X-Kigumi-Identity", "id")
	var outs struct {
		Outputs []struct{ Name, Value string } `json:"outputs"`
	}
	json.Unmarshal(rec.Body.Bytes(), &outs)
	if rec.Code != 200 || len(outs.Outputs) != 2 || outs.Outputs[0].Name != "IMAGE" || outs.Outputs[1].Value != "1.4.2" {
		t.Errorf("step outputs: %d %s", rec.Code, rec.Body)
	}

	run := "/api/catalog-dagu/run?ref=component:default/receipts&dag=deploy%20receipts&id=r1"
	for _, tc := range []struct {
		name, path, id string
		code           int
	}{
		{"denied", run, "nobody", 403},
		{"down", run, "down", 503},
		{"other run", strings.Replace(run, "id=r1", "id=r2", 1), "id", 404},
		{"bad id", strings.Replace(run, "id=r1", "id=..%2Fx", 1), "id", 400},
		{"bad ref", strings.Replace(run, "component:default/receipts", "nope", 1), "id", 400},
		{"missing", strings.Replace(run, "receipts&", "missing&", 1), "id", 404},
		{"no identity", run, "", 401},
		{"bad step", "/api/catalog-dagu/step-outputs?ref=component:default/receipts&dag=deploy%20receipts&id=r1&step=a%2Fb", "id", 400},
		{"no such step", "/api/catalog-dagu/step-outputs?ref=component:default/receipts&dag=deploy%20receipts&id=r1&step=lint", "id", 404},
	} {
		if rec := call(s, "GET", tc.path, "", "X-Kigumi-Identity", tc.id); rec.Code != tc.code {
			t.Errorf("%s: %d %s, want %d", tc.name, rec.Code, rec.Body, tc.code)
		}
	}
	if rec := call(s, "POST", run, "", "X-Kigumi-Identity", "id"); rec.Code != 405 {
		t.Errorf("POST: %d", rec.Code)
	}
}
