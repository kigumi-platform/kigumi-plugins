package main

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestRunParam(t *testing.T) {
	for _, c := range []struct {
		params, name, want string
		ok                 bool
	}{
		{"ENV=environment:default/dev TO=", "ENV", "environment:default/dev", true},
		{"ENV=environment:default/dev TO=", "TO", "", true},
		{"REASON=make smoke ENV=x", "ENV", "x", true},
		{"MYENV=a ENV=b", "ENV", "b", true},
		{"REASON=x ENV=environment:default/dev ENV=environment:default/prod", "ENV", "", false},
		{"REASON=x", "ENV", "", false},
		{"", "ENV", "", false},
	} {
		if got, ok := runParam(c.params, c.name); got != c.want || ok != c.ok {
			t.Errorf("%q %s: %q %v", c.params, c.name, got, ok)
		}
	}
}

// TestActionFields: a retry or rerun of a run workflow-dagu started reads
// the run's entity fields again, as the user, into context.fields and
// context.entities, and refuses when they cannot be read back; other
// actions do not need them.
func TestActionFields(t *testing.T) {
	s, seen := fakes(t)
	withActions(t, s)
	extraEntities = map[string]string{
		"workflow/default/promote": `{"kind": "Workflow", "metadata": {"name": "promote", "namespace": "default"},
			"spec": {"fields": {"ENV": {"entity": {"kinds": ["environment"]}}, "TO": {"entity": {"kinds": ["user", "group"]}, "multiple": true}}}}`,
		"environment/default/dev": `{"apiVersion": "kigumi/v1", "kind": "Environment", "metadata": {"name": "dev", "namespace": "default"}}`,
		"user/default/alice":      `{"apiVersion": "kigumi/v1", "kind": "User", "metadata": {"name": "alice", "namespace": "default"}}`,
		"workflow/default/secret": "403",
	}
	extraRunLabels = []string{"kigumi-workflow=default/promote"}
	t.Cleanup(func() {
		extraEntities, extraRunLabels = nil, nil
		delete(runReads, "deploy receipts/f1")
	})
	params := func(p string) {
		runReads["deploy receipts/f1"] = `{"dagRunDetails": {"name": "deploy receipts", "dagRunId": "f1", "params": "` + p + `"}}`
	}
	act := func(action string) (int, string) {
		checksSeen, *seen = nil, nil
		rec := call(s, "POST", "/api/catalog-dagu/actions", `{"ref":"component:default/receipts","dag":"deploy receipts","id":"f1","action":"`+action+`"}`, "X-Kigumi-Identity", "id")
		return rec.Code, rec.Body.String()
	}
	acted := func() bool {
		for _, r := range *seen {
			if r.Header.Get("Authorization") == "Bearer dagu-ops" {
				return true
			}
		}
		return false
	}

	params("REASON=make it so TO=user:default/alice ENV=environment:default/dev")
	for _, action := range []string{"rerun", "retry"} {
		code, body := act(action)
		if code != 204 && !(action == "retry" && code == 409 && strings.Contains(body, "still running")) {
			t.Fatalf("%s: %d %s", action, code, body)
		}
		var cx struct {
			Fields   map[string]json.RawMessage
			Entities []json.RawMessage
		}
		b, _ := json.Marshal(checksSeen[len(checksSeen)-1]["context"])
		json.Unmarshal(b, &cx)
		var to []map[string]any
		json.Unmarshal(cx.Fields["TO"], &to)
		if len(cx.Fields) != 2 || len(to) != 1 || len(cx.Entities) != 3 {
			t.Errorf("%s: context %s", action, b)
		}
	}

	// Stopping or deleting needs none of it, so a Workflow the user
	// cannot read does not stand in the way.
	extraRunLabels = []string{"kigumi-workflow=default/hidden"}
	for _, action := range []string{"stop", "delete"} {
		if code, body := act(action); code != 204 {
			t.Errorf("%s: %d %s", action, code, body)
		}
		if _, ok := checksSeen[len(checksSeen)-1]["context"].(map[string]any)["fields"]; ok {
			t.Errorf("%s: fields in context", action)
		}
	}

	// What cannot be checked again refuses the rerun, before Dagu acts.
	for _, c := range []struct {
		label, params string
		code          int
	}{
		{"kigumi-workflow=default/hidden", "", 403},
		{"kigumi-workflow=default/secret", "", 403},
		{"kigumi-workflow=nope", "", 409},
		{"kigumi-workflow=default/promote", "REASON=a ENV=environment:default/prod TO= ENV=environment:default/dev", 409},
		{"kigumi-workflow=default/promote", "TO=user:default/alice", 409},
		{"kigumi-workflow=default/promote", "TO=user:default/alice ENV=environment:default/gone", 409},
	} {
		extraRunLabels = []string{c.label}
		params(c.params)
		if code, body := act("rerun"); code != c.code || !strings.Contains(body, "fields_unresolved") || acted() {
			t.Errorf("%s %q: %d %s", c.label, c.params, code, body)
		}
	}
}
