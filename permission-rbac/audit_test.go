package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/audit"
)

// Which policies decide is in the audit trail: at start, on a change, and
// on a change rejected for problems; a set built again from the same
// documents is not recorded again.
func TestAuditPolicyLoad(t *testing.T) {
	r := newRig(t)
	core := httptest.NewServer(contracts.Core(http.NotFoundHandler()))
	t.Cleanup(core.Close)
	r.s.audit = audit.New(core.URL, testToken)
	before := len(contracts.AuditEvents())

	dir := r.configure(t, map[string]string{"p.yaml": testPolicies}, "")
	r.push(t, dir, "") // the same documents again
	r.configure(t, map[string]string{"p.yaml": testPolicies, "q.yaml": "kind: Nope\n"}, "")
	r.configure(t, map[string]string{"p.yaml": testPolicies + "\n---\napiVersion: rbac.kigumi/v1\nkind: Role\nmetadata: {name: extra}\nspec:\n  permissions: [catalog.entity.read]\n"}, "")
	if err := r.s.audit.Flush(context.Background()); err != nil {
		t.Fatal(err)
	}
	var got []string
	digests := map[string]bool{}
	for _, e := range contracts.AuditEvents()[before:] {
		got = append(got, e.Type+" "+e.Outcome+" "+e.Reason)
		digests[e.Data["digest"].(string)] = true
		if n, _ := e.Data["documents"].(float64); n < 2 {
			t.Errorf("%v documents", e.Data["documents"])
		}
		if e.Identity != "" || e.Actor != nil {
			t.Errorf("not the plugin's own: %+v", e)
		}
	}
	want := []string{
		"permission-rbac.policy.load success ",
		"permission-rbac.policy.load failure invalid",
		"permission-rbac.policy.load success ",
	}
	if !slices.Equal(got, want) || len(digests) != 3 {
		t.Errorf("events %q, %d digests", got, len(digests))
	}
}

// The same documents have the same digest; any change makes another.
func TestDigestOf(t *testing.T) {
	a := []any{map[string]any{"kind": "Role", "b": 1, "a": 2}}
	b := []any{map[string]any{"a": 2, "kind": "Role", "b": 1}}
	c := []any{map[string]any{"kind": "Role", "b": 1, "a": 3}}
	if digestOf(a) != digestOf(b) || digestOf(a) == digestOf(c) {
		t.Error("digest")
	}
}
