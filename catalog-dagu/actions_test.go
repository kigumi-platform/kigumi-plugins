package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// withActions adds an actions key to the config fakes made.
func withActions(t *testing.T, s *server) {
	t.Helper()
	ops := filepath.Join(t.TempDir(), "ops")
	os.WriteFile(ops, []byte("dagu-ops\n"), 0o600)
	c := *s.state.Load().cfg
	c.ActionsTokenFile = ops
	s.state.Load().cfg = &c
}

func TestPermissions(t *testing.T) {
	s, _ := fakes(t)
	get := func(id string) (int, allowed) {
		rec := call(s, "GET", "/api/catalog-dagu/permissions?ref=component:default/receipts", "", "X-Kigumi-Identity", id)
		var a allowed
		json.Unmarshal(rec.Body.Bytes(), &a)
		return rec.Code, a
	}
	// No actions key: nothing, whoever asks.
	if code, a := get("id"); code != 200 || a != (allowed{}) {
		t.Errorf("no key: %d %+v", code, a)
	}
	withActions(t, s)
	if code, _ := get("down"); code != 503 {
		t.Errorf("down: %d", code)
	}
	// "noperm" last: that no provider answers is believed for a while.
	for _, id := range []string{"id", "nobody", "noperm"} {
		want := allowed{true, true, true}
		if id == "nobody" {
			want = allowed{}
		}
		if code, a := get(id); code != 200 || a != want {
			t.Errorf("%s: %d %+v", id, code, a)
		}
	}
	if rec := call(s, "GET", "/api/catalog-dagu/permissions?ref=component:default/missing", "", "X-Kigumi-Identity", "id"); rec.Code != 404 {
		t.Errorf("missing: %d", rec.Code)
	}
}

func TestActions(t *testing.T) {
	s, seen := fakes(t)
	act := func(id, body string) (int, string) {
		*seen = nil
		rec := call(s, "POST", "/api/catalog-dagu/actions", body, "X-Kigumi-Identity", id)
		return rec.Code, rec.Body.String()
	}
	run := func(action string) string {
		return `{"ref":"component:default/receipts","dag":"deploy receipts","id":"r1","action":"` + action + `"}`
	}
	if code, body := act("id", run("stop")); code != 403 || !strings.Contains(body, "actions_off") || len(*seen) != 0 {
		t.Errorf("no key: %d %s", code, body)
	}
	withActions(t, s)

	for action, want := range map[string]string{
		"stop":   "POST /api/v1/dag-runs/deploy%20receipts/r1/stop",
		"cancel": "GET /api/v1/dag-runs/deploy%20receipts/r1/dequeue",
		"rerun":  "POST /api/v1/dag-runs/deploy%20receipts/r1/reschedule",
		"delete": "DELETE /api/v1/dag-runs/deploy%20receipts/r1",
	} {
		code, body := act("id", run(action))
		if code != 204 || len(*seen) != 2 {
			t.Errorf("%s: %d %s, Dagu asked %d times", action, code, body, len(*seen))
			continue
		}
		// First the run is looked up among the entity's, then acted on.
		q := (*seen)[0].URL.Query()
		if q.Get("labels") != "env=prod,service=receipts,team=team-team-a" || q.Get("dagRunId") != "r1" || q.Get("name") != "deploy receipts" {
			t.Errorf("%s: looked up %s", action, (*seen)[0].URL)
		}
		if got := (*seen)[1].Method + " " + (*seen)[1].URL.EscapedPath(); got != want {
			t.Errorf("%s: Dagu asked %s, want %s", action, got, want)
		}
	}
	// Dagu's refusal comes back as a conflict with its message; retry
	// names the run.
	if lastReschedule != `{"useCurrentDagFile":false}` {
		t.Errorf("rerun asked %s", lastReschedule)
	}
	// Run again from the current DAG file.
	if code, body := act("id", strings.Replace(run("rerun"), `}`, `,"current":true}`, 1)); code != 204 || lastReschedule != `{"useCurrentDagFile":true}` {
		t.Errorf("rerun current: %d %s, asked %s", code, body, lastReschedule)
	}
	if code, body := act("id", run("retry")); code != 409 || !strings.Contains(body, "still running") {
		t.Errorf("retry: %d %s", code, body)
	}

	for _, tc := range []struct {
		name, id, body string
		code           int
	}{
		{"denied", "nobody", run("stop"), 403},
		{"down", "down", run("stop"), 503},
		{"other run", "id", strings.Replace(run("stop"), `"r1"`, `"r2"`, 1), 404},
		{"other dag", "id", strings.Replace(run("stop"), "deploy receipts", "deploy", 1), 404},
		{"bad action", "id", run("explode"), 400},
		{"bad id", "id", strings.Replace(run("stop"), `"r1"`, `"../x"`, 1), 400},
		{"bad dag", "id", strings.Replace(run("stop"), "deploy receipts", "a/b", 1), 400},
		{"bad ref", "id", strings.Replace(run("stop"), "component:default/receipts", "nope", 1), 400},
		{"current on stop", "id", strings.Replace(run("stop"), `}`, `,"current":true}`, 1), 400},
		{"extra field", "id", `{"ref":"component:default/receipts","dag":"d","id":"r1","action":"stop","x":1}`, 400},
		{"missing", "id", strings.Replace(run("stop"), "receipts\"", "missing\"", 1), 404},
		{"no identity", "", run("stop"), 401},
		{"no provider", "noperm", run("stop"), 204}, // last: it is believed for a while
	} {
		if code, body := act(tc.id, tc.body); code != tc.code {
			t.Errorf("%s: %d %s, want %d", tc.name, code, body, tc.code)
		}
	}
	if rec := call(s, "GET", "/api/catalog-dagu/actions", "", "X-Kigumi-Identity", "id"); rec.Code != 405 {
		t.Errorf("GET: %d", rec.Code)
	}
}

// TestActionContext: an action is checked twice, first without context,
// then with the run's labels, as Dagu reports them, as context.labels, so a
// change freeze cannot be bypassed by re-running a production run.
func TestActionContext(t *testing.T) {
	s, seen := fakes(t)
	withActions(t, s)
	run := func(action string) string {
		return `{"ref":"component:default/receipts","dag":"deploy receipts","id":"r1","action":"` + action + `"}`
	}
	for _, action := range []string{"rerun", "retry", "stop", "delete"} {
		checksSeen = nil
		call(s, "POST", "/api/catalog-dagu/actions", run(action), "X-Kigumi-Identity", "id")
		if len(checksSeen) != 2 {
			t.Fatalf("%s: checks %v", action, checksSeen)
		}
		if _, ok := checksSeen[0]["context"]; ok {
			t.Errorf("%s: first check has context: %v", action, checksSeen[0])
		}
		ctx, _ := json.Marshal(checksSeen[1]["context"])
		const receipts = `{"kind":"Component","metadata":{"labels":{"env":"Prod"},"name":"receipts","namespace":"default"},"spec":{"owner":"team-a"}}`
		if string(ctx) != `{"entities":[`+receipts+`],"labels":{"env":"prod","service":"receipts","started-by":"default/alice","team":"team-team-a"},"target":`+receipts+`}` {
			t.Errorf("%s: context %s", action, ctx)
		}
	}
	// On a Workflow's runs, the Workflow is neither target nor among the
	// entities; the labels apply.
	checksSeen = nil
	wf := `{"ref":"workflow:default/deploy","dag":"deploy receipts","id":"r1","action":"rerun"}`
	if rec := call(s, "POST", "/api/catalog-dagu/actions", wf, "X-Kigumi-Identity", "id"); rec.Code != 204 || len(checksSeen) != 2 {
		t.Fatalf("workflow rerun: %d %s, checks %v", rec.Code, rec.Body, checksSeen)
	}
	if ctx, _ := json.Marshal(checksSeen[1]["context"]); string(ctx) != `{"labels":{"env":"prod","service":"receipts","started-by":"default/alice","team":"team-team-a"}}` {
		t.Errorf("workflow: context %s", ctx)
	}
	if rec := call(s, "POST", "/api/catalog-dagu/actions", wf, "X-Kigumi-Identity", "frozen"); rec.Code != 403 {
		t.Errorf("workflow frozen: %d %s", rec.Code, rec.Body)
	}
	// The buttons' pre-check carries none.
	checksSeen = nil
	call(s, "GET", "/api/catalog-dagu/permissions?ref=component:default/receipts", "", "X-Kigumi-Identity", "id")
	for _, c := range checksSeen {
		if _, ok := c["context"]; ok {
			t.Errorf("permissions check has context: %v", c)
		}
	}

	for _, action := range []string{"rerun", "retry", "stop", "delete"} {
		*seen = nil
		rec := call(s, "POST", "/api/catalog-dagu/actions", run(action), "X-Kigumi-Identity", "frozen")
		if rec.Code != 403 || !strings.Contains(rec.Body.String(), "a policy forbids") {
			t.Errorf("%s frozen: %d %s", action, rec.Code, rec.Body)
		}
		// Only the lookup reached Dagu, not the action.
		if len(*seen) != 1 || (*seen)[0].URL.Path != "/api/v1/dag-runs" {
			t.Errorf("%s frozen: Dagu asked %d times", action, len(*seen))
		}
	}
}

// TestChecksAreFull: every permission check about an entity's runs gets the
// entity as the catalog has it, not the user's view, which leaves out refs
// to entities they may not read, such as its Environment: a change freeze
// must stop a rerun of a production service whoever asks.
func TestChecksAreFull(t *testing.T) {
	s, _ := fakes(t)
	withActions(t, s)
	const full = `{"kind": "Component", "metadata": {"name": "receipts", "namespace": "default", "labels": {"env": "Prod"}}, "spec": {"owner": "team-a", "environment": "environment:ops/prod"}}`
	fullEntities = map[string]string{"component/default/receipts": full}
	t.Cleanup(func() { fullEntities = nil })
	var want any
	json.Unmarshal([]byte(full), &want)
	const run = "ref=component:default/receipts&dag=deploy%20receipts&id=r1"
	for _, c := range []struct{ method, path, body string }{
		{"GET", "/api/catalog-dagu/permissions?ref=component:default/receipts", ""},
		{"GET", "/api/catalog-dagu/runs?ref=component:default/receipts", ""},
		{"GET", "/api/catalog-dagu/run?" + run, ""},
		{"GET", "/api/catalog-dagu/logs?" + run + "&step=build&stream=stdout", ""},
		{"POST", "/api/catalog-dagu/actions", `{"ref":"component:default/receipts","dag":"deploy receipts","id":"r1","action":"rerun"}`},
	} {
		checksSeen = nil
		rec := call(s, c.method, c.path, c.body, "X-Kigumi-Identity", "id")
		if rec.Code >= 300 || len(checksSeen) == 0 {
			t.Errorf("%s: %d %s, %d checks", c.path, rec.Code, rec.Body, len(checksSeen))
			continue
		}
		for _, ch := range checksSeen {
			if got := ch["resource"].(map[string]any)["attributes"]; !reflect.DeepEqual(got, want) {
				t.Errorf("%s %v: attributes %v", c.path, ch["permission"], got)
			}
			cx, _ := ch["context"].(map[string]any)
			if cx != nil && (!reflect.DeepEqual(cx["target"], want) || !reflect.DeepEqual(cx["entities"], []any{want})) {
				t.Errorf("%s: context %v", c.path, cx)
			}
		}
	}
}
