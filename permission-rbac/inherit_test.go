package main

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

// groupEnt is a catalog Group whose childOf relations name its parents.
func groupEnt(ns, name string, parents ...string) map[string]any {
	e := ent("Group", ns, name, map[string]any{"type": "team"})
	var rels []any
	for _, p := range parents {
		rels = append(rels, map[string]any{"type": "childOf", "targetRef": p})
	}
	e["relations"] = rels
	return e
}

// orgGroups is engineering > platform > infra > oncall, plus a two-group
// cycle (loop-a <-> loop-b) under engineering.
func orgGroups() []map[string]any {
	return []map[string]any{
		groupEnt("default", "engineering"),
		groupEnt("default", "platform", "group:default/engineering"),
		groupEnt("default", "infra", "group:default/platform"),
		groupEnt("default", "oncall", "group:default/infra"),
		groupEnt("default", "loop-a", "group:default/engineering", "group:default/loop-b"),
		groupEnt("default", "loop-b", "group:default/loop-a"),
		groupEnt("default", "sales"),
	}
}

func orgTree() groupTree {
	return groupTree{
		"group:default/engineering": {"group:default/loop-a", "group:default/platform"},
		"group:default/platform":    {"group:default/infra"},
		"group:default/infra":       {"group:default/oncall"},
		"group:default/loop-a":      {"group:default/loop-b"},
		"group:default/loop-b":      {"group:default/loop-a"},
	}
}

func member(group string) Identity {
	return Identity{Sub: "user:default/u", Groups: []string{"group:default/" + group}}
}

func bindingSet(t *testing.T, depth string, subjects string) *PolicySet {
	t.Helper()
	doc := "apiVersion: rbac.kigumi/v1\nkind: Role\nmetadata: {name: r}\nspec: {permissions: [a.b]}\n---\n" +
		"apiVersion: rbac.kigumi/v1\nkind: RoleBinding\nmetadata: {name: b}\nspec:\n  role: r\n  subjects: " + subjects + "\n"
	if depth != "" {
		doc += "  inheritDepth: " + depth + "\n"
	}
	docs, probs := ParseDocuments("t.yaml", []byte(doc))
	set, bp := Build(docs)
	if probs = append(probs, bp...); len(probs) > 0 {
		t.Fatalf("problems: %v", probs)
	}
	return set
}

func allowed(ps *PolicySet, id Identity) bool {
	return ps.Decide(id, Check{Permission: "a.b"}, nil).Allow
}

func TestInheritDepthBoundaries(t *testing.T) {
	cases := []struct {
		depth string
		want  map[string]bool
	}{
		{"", map[string]bool{"engineering": true, "platform": false, "infra": false, "sales": false}},
		{"0", map[string]bool{"engineering": true, "platform": false, "infra": false}},
		{"1", map[string]bool{"engineering": true, "platform": true, "infra": false, "oncall": false, "sales": false}},
		{"2", map[string]bool{"engineering": true, "platform": true, "infra": true, "oncall": false, "sales": false}},
		{"10", map[string]bool{"oncall": true, "sales": false}},
	}
	for _, tc := range cases {
		ps := bindingSet(t, tc.depth, "[group:default/engineering]")
		ps.expandInherited(orgTree())
		for g, want := range tc.want {
			if got := allowed(ps, member(g)); got != want {
				t.Errorf("depth %q, member of %s: allow = %v, want %v", tc.depth, g, got, want)
			}
		}
	}
}

func TestInheritDepthCycle(t *testing.T) {
	ps := bindingSet(t, "10", "[group:default/loop-a]")
	ps.expandInherited(orgTree())
	if !allowed(ps, member("loop-b")) || !allowed(ps, member("loop-a")) || allowed(ps, member("engineering")) {
		t.Error("cycle expanded wrongly")
	}
	// Two roots reaching the same group at different depths: each root gets
	// its full depth.
	x := expand([]string{"group:default/engineering", "group:default/infra"}, 1, orgTree(), false)
	if !x.groups["group:default/oncall"] || !x.groups["group:default/platform"] || len(x.groups) != 3 {
		t.Errorf("expansion = %v", x.groups)
	}
}

func TestInheritDepthUserAndAnySubjectsUnaffected(t *testing.T) {
	if x := expand([]string{"user:default/alice", "*"}, 3, orgTree(), false); x != nil {
		t.Errorf("expansion = %+v", x)
	}
	ps := bindingSet(t, "3", "[user:default/alice]")
	ps.expandInherited(orgTree())
	if allowed(ps, member("platform")) || !allowed(ps, Identity{Sub: "user:default/alice"}) {
		t.Error("user subject changed by inheritDepth")
	}
	// Without the hierarchy a deny rule naming only users stays as it is.
	if x := expand([]string{"user:default/alice"}, 3, nil, true); x != nil {
		t.Errorf("deny expansion = %+v", x)
	}
}

func TestInheritDepthInvalid(t *testing.T) {
	for _, v := range []string{"11", "-1", `"2"`, "1.5", "[1]", "true", "0x10", "null"} {
		doc := "apiVersion: rbac.kigumi/v1\nkind: RoleBinding\nmetadata: {name: b}\nspec:\n  role: r\n  subjects: [group:default/g]\n  inheritDepth: " + v + "\n" +
			"---\napiVersion: rbac.kigumi/v1\nkind: Policy\nmetadata: {name: p}\nspec:\n  rules:\n    - effect: allow\n      subjects: ['*']\n      permissions: [a.b]\n      inheritDepth: " + v + "\n"
		docs, probs := ParseDocuments("t.yaml", []byte(doc))
		if len(docs) != 0 || len(probs) != 2 {
			t.Fatalf("%s: docs %d, problems %v", v, len(docs), probs)
		}
		if probs[0].Line != 7 || probs[0].Message != "RoleBinding: inheritDepth must be an integer from 0 to 10" ||
			probs[1].Message != "rule 0: inheritDepth must be an integer from 0 to 10" {
			t.Errorf("%s: problems %v", v, probs)
		}
	}
}

func TestInheritDepthHierarchyUnavailable(t *testing.T) {
	doc := "apiVersion: rbac.kigumi/v1\nkind: Role\nmetadata: {name: r}\nspec: {permissions: [a.b, c.d]}\n---\n" +
		"apiVersion: rbac.kigumi/v1\nkind: RoleBinding\nmetadata: {name: b}\nspec: {role: r, subjects: [group:default/engineering], inheritDepth: 2}\n---\n" +
		"apiVersion: rbac.kigumi/v1\nkind: Policy\nmetadata: {name: p}\nspec:\n  rules:\n    - {effect: deny, subjects: [group:default/sales], inheritDepth: 1, permissions: [c.d]}\n"
	docs, _ := ParseDocuments("t.yaml", []byte(doc))
	ps, probs := Build(docs)
	if len(probs) > 0 {
		t.Fatal(probs)
	}
	ps.expandInherited(nil)
	if !allowed(ps, member("engineering")) || allowed(ps, member("platform")) {
		t.Error("allow broadened or direct members lost without the hierarchy")
	}
	cd := func(id Identity) bool { return ps.Decide(id, Check{Permission: "c.d"}, nil).Allow }
	// The deny rule cannot tell who is below sales, so it stops every group
	// member, but not an identity without groups.
	if cd(member("engineering")) || cd(member("sales")) {
		t.Error("deny with inheritDepth let a group member through without the hierarchy")
	}
	if ruleMatches(ps.Policies[0].Rules[0], Identity{Sub: "user:default/x"}, Check{Permission: "c.d"}) {
		t.Error("deny rule matched an identity without groups")
	}
}

func inheritLoader(t *testing.T, f *fakeCatalog, depth string) (*loader, string) {
	t.Helper()
	dir := t.TempDir()
	doc := "apiVersion: rbac.kigumi/v1\nkind: Role\nmetadata: {name: r}\nspec: {permissions: [a.b]}\n---\n" +
		"apiVersion: rbac.kigumi/v1\nkind: RoleBinding\nmetadata: {name: b}\nspec: {role: r, subjects: [group:default/engineering]" + depth + "}\n"
	write(t, dir+"/p.yaml", doc)
	l := newLoader(dir)
	if f != nil {
		l.core = f.client()
	}
	return l, dir
}

func groupRequests(f *fakeCatalog) int {
	n := 0
	for _, r := range f.seen() {
		if strings.Contains(r, "kind=group") {
			n++
		}
	}
	return n
}

func TestInheritDepthLoader(t *testing.T) {
	f := newFakeCatalog(t)
	f.set(orgGroups()...)
	l, _ := inheritLoader(t, f, ", inheritDepth: 1")
	ctx := context.Background()
	l.Reload(ctx)
	if p := l.Problems(); len(p) != 0 || l.Current() == nil {
		t.Fatalf("problems %v", p)
	}
	if !allowed(l.Current(), member("platform")) || allowed(l.Current(), member("infra")) {
		t.Fatal("depth 1 not applied")
	}
	// Groups of every namespace are listed.
	if reqs := f.seen(); !strings.Contains(reqs[0], "kind=group") || strings.Contains(reqs[0], "namespace=") {
		t.Errorf("requests = %v", reqs)
	}
	// Unchanged hierarchy: no reload.
	if l.Reload(ctx) {
		t.Error("reloaded without a change")
	}
	// infra moves directly under engineering: picked up on the next poll.
	gs := orgGroups()
	gs[2] = groupEnt("default", "infra", "group:default/engineering")
	f.set(gs...)
	if !l.Reload(ctx) || !allowed(l.Current(), member("infra")) {
		t.Error("changed parent not picked up")
	}
	// The catalog fails: direct members only, with a problem; the set stays
	// loaded so health is fine.
	f.fail(http.StatusInternalServerError, "x")
	if !l.Reload(ctx) {
		t.Fatal("failure not noticed")
	}
	p := l.Problems()
	if len(p) != 1 || p[0].Source != groupsSource || !strings.Contains(p[0].Message, "group hierarchy unavailable") {
		t.Fatalf("problems %v", p)
	}
	if l.Current() == nil || allowed(l.Current(), member("infra")) || !allowed(l.Current(), member("engineering")) {
		t.Error("failure broadened access or dropped the set")
	}
	if l.Reload(ctx) {
		t.Error("a persisting failure counted as a change")
	}
	// Recovery restores inheritance and clears the problem.
	f.fail(0, "")
	if !l.Reload(ctx) || len(l.Problems()) != 0 || !allowed(l.Current(), member("infra")) {
		t.Errorf("not recovered: %v", l.Problems())
	}
}

func TestInheritDepthNoProviderOrClient(t *testing.T) {
	f := newFakeCatalog(t)
	f.fail(http.StatusNotFound, "capability_not_found")
	l, _ := inheritLoader(t, f, ", inheritDepth: 2")
	l.Reload(context.Background())
	if p := l.Problems(); len(p) != 1 || !strings.Contains(p[0].Message, "no catalog.v1 provider") {
		t.Errorf("problems %v", p)
	}
	if allowed(l.Current(), member("platform")) || !allowed(l.Current(), member("engineering")) {
		t.Error("no provider: wrong fallback")
	}
	l, _ = inheritLoader(t, nil, ", inheritDepth: 2")
	l.Reload(context.Background())
	if p := l.Problems(); len(p) != 1 || l.Current() == nil || allowed(l.Current(), member("platform")) {
		t.Errorf("no client: problems %v", p)
	}
}

func TestInheritDepthFetchedOnlyWhenUsed(t *testing.T) {
	f := newFakeCatalog(t)
	f.set(orgGroups()...)
	l, dir := inheritLoader(t, f, "")
	l.Reload(context.Background())
	l.Reload(context.Background())
	if n := groupRequests(f); n != 0 {
		t.Errorf("%d group requests without inheritDepth", n)
	}
	// Adding inheritDepth starts fetching on that very reload.
	write(t, dir+"/p.yaml", "apiVersion: rbac.kigumi/v1\nkind: Role\nmetadata: {name: r}\nspec: {permissions: [a.b]}\n---\n"+
		"apiVersion: rbac.kigumi/v1\nkind: RoleBinding\nmetadata: {name: b}\nspec: {role: r, subjects: [group:default/engineering], inheritDepth: 1}\n# grown\n")
	if !l.Reload(context.Background()) || groupRequests(f) == 0 || !allowed(l.Current(), member("platform")) {
		t.Errorf("inheritDepth not applied: %v", l.Problems())
	}
}

func TestInheritDepthFromCatalogEntity(t *testing.T) {
	f := newFakeCatalog(t)
	f.set(append(orgGroups(), roleEnt("kigumi-system", "r"),
		ent("RoleBinding", "kigumi-system", "b", map[string]any{"role": "r", "subjects": []string{"group:default/engineering"}, "inheritDepth": 2}))...)
	l := catLoader(f, []string{"kigumi-system"})
	l.core = f.client()
	l.Reload(context.Background())
	if p := l.Problems(); len(p) != 0 {
		t.Fatalf("problems %v", p)
	}
	if b := l.Current().Bindings[0]; b.InheritDepth != 2 {
		t.Errorf("inheritDepth = %d", b.InheritDepth)
	}
}

func TestInheritDepthUI(t *testing.T) {
	f := newFakeCatalog(t)
	f.set(orgGroups()...)
	r := newRig(t)
	r.s.core = f.client()
	r.configure(t, map[string]string{"p.yaml": `apiVersion: rbac.kigumi/v1
kind: Role
metadata: {name: reader}
spec: {permissions: [permission-rbac.policy.read]}
---
apiVersion: rbac.kigumi/v1
kind: RoleBinding
metadata: {name: eng-read}
spec: {role: reader, subjects: [group:default/engineering], inheritDepth: 2}
---
apiVersion: rbac.kigumi/v1
kind: RoleBinding
metadata: {name: plain}
spec: {role: reader, subjects: [user:default/alice]}
---
apiVersion: rbac.kigumi/v1
kind: Policy
metadata: {name: p}
spec:
  rules:
    - {effect: allow, subjects: [group:default/sales], inheritDepth: 1, permissions: [a.b]}
`}, "")
	tok := r.token(t, "user:default/ivan", "group:default/infra") // two levels below engineering
	rec := call(r.s, "GET", "/permissions/", "", testToken, "X-Kigumi-Identity", tok)
	body := rec.Body.String()
	if rec.Code != 200 || !strings.Contains(body, "inherited 2 levels down") || !strings.Contains(body, "inherited 1 level down") ||
		strings.Count(body, "inherited ") != 2 || !strings.Contains(body, "No problems.") {
		t.Errorf("%d %s", rec.Code, body)
	}
	rec = call(r.s, "GET", "/api/permissions/policies", "", testToken, "X-Kigumi-Identity", tok)
	var v struct {
		Bindings []map[string]any
		Policies []struct{ Rules []map[string]any }
	}
	json.Unmarshal(rec.Body.Bytes(), &v)
	if len(v.Bindings) != 2 || v.Bindings[0]["inheritDepth"] != 2.0 || v.Bindings[1]["inheritDepth"] != nil ||
		v.Policies[0].Rules[0]["inheritDepth"] != 1.0 {
		t.Errorf("api = %s", rec.Body)
	}
}

func TestInheritDepthIncompleteCatalog(t *testing.T) {
	f := newFakeCatalog(t)
	f.set(orgGroups()...)
	f.setIncomplete(true)
	l, _ := inheritLoader(t, f, ", inheritDepth: 1")
	ctx := context.Background()
	// Before a complete answer the hierarchy is unavailable: direct members
	// only, and the set still loads, as when the catalog fails.
	l.Reload(ctx)
	p := l.Problems()
	if len(p) != 1 || p[0].Source != groupsSource || !strings.Contains(p[0].Message, "group hierarchy unavailable") || !strings.Contains(p[0].Message, "not read every source yet") {
		t.Fatalf("problems %v", p)
	}
	if l.Current() == nil || allowed(l.Current(), member("platform")) || !allowed(l.Current(), member("engineering")) {
		t.Fatal("incomplete hierarchy used before a complete one")
	}
	// Complete: inheritance applies.
	f.setIncomplete(false)
	if !l.Reload(ctx) || len(l.Problems()) != 0 || !allowed(l.Current(), member("platform")) {
		t.Fatalf("complete hierarchy not used: %v", l.Problems())
	}
	// Incomplete again, without platform's childOf: the last complete
	// hierarchy stays, with a problem saying so.
	gs := orgGroups()
	gs[1] = groupEnt("default", "platform")
	f.set(gs...)
	f.setIncomplete(true)
	if !l.Reload(ctx) {
		t.Fatal("incomplete answer not noticed")
	}
	p = l.Problems()
	if len(p) != 1 || p[0].Source != groupsSource || !strings.Contains(p[0].Message, "keeping the last complete group hierarchy") {
		t.Errorf("problems %v", p)
	}
	if !allowed(l.Current(), member("platform")) {
		t.Error("complete hierarchy replaced by an incomplete answer")
	}
	if l.Reload(ctx) {
		t.Error("a persisting incomplete answer counted as a change")
	}
	// Complete again: the new hierarchy replaces the kept one.
	f.setIncomplete(false)
	if !l.Reload(ctx) || len(l.Problems()) != 0 || allowed(l.Current(), member("platform")) {
		t.Errorf("complete hierarchy did not replace the kept one: %v", l.Problems())
	}
}
