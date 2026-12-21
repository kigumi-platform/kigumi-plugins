package main

import (
	"encoding/base64"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/logs"
)

// triggered is the Workflow with a repository trigger whose runs start as
// ci-builder.
var triggered = strings.Replace(workflowEntity, `"engine":`,
	`"triggers": [{"name": "build-on-main", "serviceAccount": "ci-builder", "repository": {"ref": "acme", "push": {}}}], "engine":`, 1)

func identityOf(sub string) string {
	return "h." + base64.RawURLEncoding.EncodeToString([]byte(`{"sub":"`+sub+`"}`)) + ".s"
}

func (wd *world) callAs(identity, method, path, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+testToken)
	req.Header.Set("X-Kigumi-Identity", identity)
	rec := httptest.NewRecorder()
	contracts.Handler(logs.Middleware(wd.s)).ServeHTTP(rec, req)
	return rec
}

// A trigger's run is started only by the trigger's service account, which
// the run is told the change by, labelled as the trigger's and checked
// with trigger repository.
func TestStartTrigger(t *testing.T) {
	wd := newWorld(t)
	wd.entity = triggered
	wd.dag = strings.Replace(daguDAG, `"paramDefs": [`, `"paramDefs": [{"name": "KIGUMI_TRIGGER", "type": "string", "default": ""},`, 1)
	body := `{"id": "trig-1", "values": {"NAME": "abc"}, "trigger": "build-on-main", "cause": "ev-1", "triggerData": {"ref": "refs/heads/main"}}`
	ci := identityOf("serviceaccount:default/ci-builder")
	for who, id := range map[string]string{"a person": testIdentity, "another account": identityOf("serviceaccount:default/other")} {
		if rec := wd.callAs(id, "POST", startPath, body); rec.Code != 422 || !strings.Contains(rec.Body.String(), "bad_trigger") {
			t.Errorf("%s: %d %s", who, rec.Code, rec.Body)
		}
	}
	if rec := wd.callAs(ci, "POST", startPath, strings.Replace(body, "build-on-main", "nope", 1)); rec.Code != 422 {
		t.Errorf("no such trigger: %d %s", rec.Code, rec.Body)
	}
	if rec := wd.call("POST", startPath, `{"id": "x", "values": {"NAME": "abc"}, "cause": "ev-1"}`); rec.Code != 400 {
		t.Errorf("cause without trigger: %d", rec.Code)
	}
	if len(wd.started) != 0 {
		t.Fatal("started something")
	}
	if rec := wd.callAs(ci, "POST", startPath, body); rec.Code != 201 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	var params map[string]any
	json.Unmarshal([]byte(wd.started[0]["params"].(string)), &params)
	labels, _ := json.Marshal(wd.started[0]["labels"])
	cx := wd.checks[len(wd.checks)-1]["context"].(map[string]any)
	if params["KIGUMI_TRIGGER"] != `{"ref":"refs/heads/main"}` || !strings.Contains(string(labels), `"kigumi-trigger=build-on-main"`) || cx["trigger"] != "repository" {
		t.Errorf("params %v labels %s context %v", params, labels, cx)
	}
	// A run no trigger started is told {}.
	wd.started = nil
	if rec := wd.call("POST", startPath, `{"id": "run-2", "values": {"NAME": "abc"}}`); rec.Code != 201 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	json.Unmarshal([]byte(wd.started[0]["params"].(string)), &params)
	if params["KIGUMI_TRIGGER"] != "{}" {
		t.Errorf("KIGUMI_TRIGGER %v", params["KIGUMI_TRIGGER"])
	}
}
