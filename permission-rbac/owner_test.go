package main

import (
	"context"
	"strings"
	"testing"
)

// owned is a catalog entity check on an entity owned by owner.
func owned(owner any) Check {
	return Check{Permission: "a.b", Resource: &Resource{Type: "catalog-entity", Ref: "component:default/x",
		Attributes: map[string]any{"spec": map[string]any{"owner": owner}}}}
}

// ownerSet allows a.b when cond holds.
func ownerSet(t *testing.T, cond string) *PolicySet {
	t.Helper()
	doc := "apiVersion: rbac.kigumi/v1\nkind: Policy\nmetadata: {name: p}\nspec:\n  rules:\n    - effect: allow\n      subjects: [\"*\"]\n" +
		"      permissions: [a.b]\n      when: '" + cond + "'\n"
	docs, probs := ParseDocuments("t.yaml", []byte(doc))
	set, bp := Build(docs)
	if probs = append(probs, bp...); len(probs) > 0 {
		t.Fatalf("problems: %v", probs)
	}
	return set
}

// ownerDepth counts the levels from the owner up to one of the caller's
// groups: engineering > platform > infra > oncall.
func TestOwnerDepth(t *testing.T) {
	ps := &PolicySet{}
	ps.expandInherited(orgTree())
	u := Identity{Sub: "user:default/u", Groups: []string{"group:default/platform"}}
	for _, tc := range []struct {
		owner any
		want  int
	}{
		{"platform", 0},
		{"group:default/platform", 0},
		{"Group:platform", 0},
		{"infra", 1},
		{"oncall", 2},
		{"engineering", -1}, // above, not below
		{"sales", -1},
		{"loop-a", -1}, // a cycle ends
		{"user:u", 0},
		{"user:default/v", -1},
		{"group:other/platform", -1},
		{"", -1},
		{42, -1},
		{nil, -1},
	} {
		if got := ps.ownerDepth(u, owned(tc.owner).Resource.Attributes); got != tc.want {
			t.Errorf("owner %v: %d, want %d", tc.owner, got, tc.want)
		}
	}
	if got := ps.ownerDepth(u, map[string]any{}); got != -1 {
		t.Errorf("no spec: %d", got)
	}
	if got := ps.ownerDepth(Identity{}, owned("").Resource.Attributes); got != -1 {
		t.Errorf("no owner and no sub: %d", got)
	}
	// Without the hierarchy, only direct ownership.
	var none *PolicySet
	if none.ownerDepth(u, owned("platform").Resource.Attributes) != 0 || none.ownerDepth(u, owned("infra").Resource.Attributes) != -1 {
		t.Error("without hierarchy")
	}
	// Through a cycle above the owner: loop-b's parent loop-a, whose parent
	// engineering is the caller's.
	eng := Identity{Sub: "user:default/e", Groups: []string{"group:default/engineering"}}
	if got := ps.ownerDepth(eng, owned("loop-b").Resource.Attributes); got != 2 {
		t.Errorf("loop-b for engineering: %d, want 2", got)
	}
}

// Conditions read ownerDepth; a set that does needs the group hierarchy.
func TestOwnerDepthCondition(t *testing.T) {
	ps := ownerSet(t, "ownerDepth >= 0 && ownerDepth <= 1")
	if !ps.needsGroups() {
		t.Error("ownerDepth does not ask for the hierarchy")
	}
	ps.expandInherited(orgTree())
	u := member("platform")
	for owner, want := range map[string]bool{"platform": true, "infra": true, "oncall": false, "sales": false} {
		if got := ps.Decide(u, owned(owner), nil).Allow; got != want {
			t.Errorf("owner %s: %v, want %v", owner, got, want)
		}
	}
	if ps.Decide(u, Check{Permission: "a.b"}, nil).Allow {
		t.Error("allowed without a resource")
	}
	if ownerSet(t, `user.sub != ""`).needsGroups() {
		t.Error("needs the hierarchy without ownerDepth")
	}
	// A later condition without ownerDepth does not hide an earlier one's.
	docs, _ := ParseDocuments("t.yaml", []byte("apiVersion: rbac.kigumi/v1\nkind: Policy\nmetadata: {name: p}\nspec:\n  rules:\n"+
		"    - {effect: allow, subjects: [\"*\"], permissions: [a.b], when: \"ownerDepth == 0\"}\n"+
		"    - {effect: allow, subjects: [\"*\"], permissions: [a.b], when: \"true\"}\n"))
	if set, probs := Build(docs); len(probs) > 0 || !set.needsGroups() {
		t.Errorf("two conditions: problems %v, needs groups %v", probs, set.needsGroups())
	}
}

// The loader fetches the hierarchy for ownerDepth and falls back to direct
// ownership without it.
func TestOwnerDepthLoader(t *testing.T) {
	f := newFakeCatalog(t)
	f.set(orgGroups()...)
	dir := t.TempDir()
	write(t, dir+"/p.yaml", "apiVersion: rbac.kigumi/v1\nkind: Policy\nmetadata: {name: p}\nspec:\n  rules:\n"+
		"    - {effect: allow, subjects: [\"*\"], permissions: [a.b], when: \"ownerDepth >= 0\"}\n")
	l := newLoader(dir)
	l.core = f.client()
	ctx := context.Background()
	l.Reload(ctx)
	u := member("engineering")
	if p := l.Problems(); len(p) != 0 || groupRequests(f) == 0 || !l.Current().Decide(u, owned("oncall"), nil).Allow {
		t.Fatalf("problems %v", p)
	}
	f.fail(500, "x")
	l.Reload(ctx)
	if p := l.Problems(); len(p) != 1 || !strings.Contains(p[0].Message, "ownerDepth") {
		t.Errorf("problems %v", p)
	}
	if l.Current().Decide(u, owned("oncall"), nil).Allow || !l.Current().Decide(u, owned("engineering"), nil).Allow {
		t.Error("without the hierarchy: not direct ownership only")
	}
}
