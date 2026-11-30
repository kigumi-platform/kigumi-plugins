package main

import (
	"context"
	"strings"
	"testing"
)

// commerceHierarchy is a catalog's hierarchy: a worker of the payments
// service, in billing, in the sales subdomain of commerce.
var commerceHierarchy = map[string][]string{
	"component:default/worker":   {"component:default/payments", "system:default/billing", "domain:default/sales", "domain:default/commerce"},
	"component:default/payments": {"system:default/billing", "domain:default/sales", "domain:default/commerce"},
	"system:default/billing":     {"domain:default/sales", "domain:default/commerce"},
	"domain:default/sales":       {"domain:default/commerce"},
	"domain:default/commerce":    {},
}

// entityIn is a catalog entity resource whose relations put it in parents.
func entityIn(ref string, parents ...string) *Resource {
	rels := []any{map[string]any{"type": "ownedBy", "targetRef": "group:default/dev"}}
	for _, p := range parents {
		rels = append(rels, map[string]any{"type": "partOf", "targetRef": p})
	}
	return &Resource{Type: entityResource, Ref: ref, Attributes: map[string]any{"relations": rels}}
}

func TestWithin(t *testing.T) {
	f := newFakeCatalog(t)
	f.hierarchy = commerceHierarchy
	c := f.client()
	set, tag, complete, err := c.feed(context.Background(), hierarchyFeed)
	if err != nil || !complete || tag == "" || len(set) != 5 {
		t.Fatalf("%v %q %v %v", set, tag, complete, err)
	}
	// Asked again, unchanged: the same set, not sent again.
	if again, tag2, _, err := c.feed(context.Background(), hierarchyFeed); err != nil || tag2 != tag || len(again) != 5 || f.unchanged != 1 {
		t.Errorf("unchanged: %v %q %d", err, tag2, f.unchanged)
	}
	prog, uses, err := compileWhen(`within(context.of)`)
	if err != nil || len(uses.feeds) != 1 || uses.feeds[0] != hierarchyFeed {
		t.Fatalf("%v %v", uses, err)
	}
	loaded := &PolicySet{feedData: map[*feed]feedSet{hierarchyFeed: set}}
	for _, c := range []struct {
		name string
		ps   *PolicySet
		r    *Resource
		in   string
		want bool
		err  string
	}{
		{"four deep", loaded, entityIn("component:default/worker", "component:default/payments"), "domain:commerce", true, ""},
		{"its own parent", loaded, entityIn("component:default/worker", "component:default/payments"), "component:payments", true, ""},
		{"as refs are written", loaded, entityIn("component:default/worker", "component:default/payments"), " Domain:default/Commerce", true, ""},
		{"not itself", loaded, entityIn("domain:default/commerce"), "domain:commerce", false, ""},
		{"elsewhere", loaded, entityIn("component:default/worker", "component:default/payments"), "domain:other", false, ""},
		// Its relations are current: one just moved in is inside at once.
		{"just moved in", loaded, entityIn("component:default/new", "system:default/billing"), "domain:sales", true, ""},
		{"just moved out", loaded, entityIn("component:default/payments"), "domain:commerce", false, ""},
		{"without its relations", loaded, &Resource{Type: entityResource, Ref: "component:default/worker"}, "system:billing", true, ""},
		{"not an entity", loaded, &Resource{Type: "workflow-run", Ref: "x"}, "domain:commerce", false, ""},
		{"no resource", loaded, nil, "domain:commerce", false, ""},
		{"a ref without its kind", loaded, entityIn("component:default/worker"), "commerce", false, `within: "commerce" is not a ref with its kind`},
		{"without the hierarchy", &PolicySet{}, entityIn("component:default/worker"), "domain:commerce", false, "the catalog's hierarchy is unavailable"},
	} {
		ok, err := c.ps.evalWhen(prog, Identity{}, Check{Resource: c.r, Context: map[string]any{"of": c.in}})
		if (err == nil) != (c.err == "") || err != nil && !strings.Contains(err.Error(), c.err) || ok != c.want {
			t.Errorf("%s: %v %v, want %v %q", c.name, ok, err, c.want, c.err)
		}
	}
}

// celx's within(e, s) and within(r, s) read the same hierarchy: of the
// entities a check's context names, such as a run's target, and of refs,
// such as what the resource depends on.
func TestWithinOfOthers(t *testing.T) {
	f := newFakeCatalog(t)
	f.hierarchy = commerceHierarchy
	set, _, _, err := f.client().feed(context.Background(), hierarchyFeed)
	if err != nil {
		t.Fatal(err)
	}
	loaded := &PolicySet{feedData: map[*feed]feedSet{hierarchyFeed: set}}
	target := entityIn("component:default/new", "system:default/billing").Attributes
	for expr, want := range map[string]bool{
		`within(context.target, "domain:commerce")`:                               true,
		`within("component:payments", "domain:sales")`:                            true,
		`within("component:payments", "domain:other")`:                            false,
		`within(context.target, "domain:other") || within("x:y", "domain:sales")`: false,
	} {
		prog, _, err := compileWhen(expr)
		if err != nil {
			t.Fatal(err)
		}
		ok, err := loaded.evalWhen(prog, Identity{}, Check{Context: map[string]any{"target": target}})
		if err != nil || ok != want {
			t.Errorf("%s: %v %v, want %v", expr, ok, err, want)
		}
	}
	prog, _, _ := compileWhen(`within(context.target, "domain:commerce")`)
	if _, err := (&PolicySet{}).evalWhen(prog, Identity{}, Check{Context: map[string]any{"target": target}}); err == nil || !strings.Contains(err.Error(), "unavailable") {
		t.Errorf("without the hierarchy: %v", err)
	}
	// The literal ref of within(e, s) is checked when the policies load.
	if _, uses, _ := compileWhen(`within(context.target, "domain:sale")`); len(uses.refs) != 1 || uses.refs[0].ref != "domain:sale" {
		t.Errorf("literal: %+v", uses.refs)
	}
}

// A deny rule on what is inside a domain applies as the catalog's
// hierarchy says, is a problem for a literal nothing is inside, and denies
// while the hierarchy is unavailable.
func TestWithinLoader(t *testing.T) {
	f := newFakeCatalog(t)
	f.hierarchy = commerceHierarchy
	dir := t.TempDir()
	policy := func(when string) string {
		return "apiVersion: rbac.kigumi/v1\nkind: Role\nmetadata: {name: r}\nspec: {permissions: [a.b]}\n---\n" +
			"apiVersion: rbac.kigumi/v1\nkind: RoleBinding\nmetadata: {name: b}\nspec: {role: r, subjects: [\"*\"]}\n---\n" +
			"apiVersion: rbac.kigumi/v1\nkind: Policy\nmetadata: {name: p}\nspec:\n  rules:\n    - effect: deny\n      subjects: [\"*\"]\n" +
			"      permissions: [a.b]\n      when: '" + when + "'\n"
	}
	write(t, dir+"/p.yaml", policy(`within("domain:sales")`))
	l := newLoader(dir)
	l.core = f.client()
	ctx := context.Background()
	if !l.Reload(ctx) || len(l.Problems()) != 0 {
		t.Fatalf("load: %v", l.Problems())
	}
	denied := func(r *Resource) bool {
		return !l.Current().Decide(member("x"), Check{Permission: "a.b", Resource: r}, nil).Allow
	}
	if !denied(entityIn("component:default/worker", "component:default/payments")) || denied(entityIn("component:default/other", "system:default/elsewhere")) {
		t.Error("within not applied")
	}
	write(t, dir+"/p.yaml", policy(`within("domain:sale")`))
	l.Reload(ctx)
	if p := l.Problems(); len(p) != 1 || !strings.Contains(p[0].Message, `within("domain:sale"): nothing in the catalog is inside it`) {
		t.Errorf("typo: %v", p)
	}
	write(t, dir+"/p.yaml", policy(`within("domain:sales")`))
	f.fail(500, "x")
	l.Reload(ctx)
	if p := l.Problems(); len(p) != 1 || p[0].Source != hierarchyFeed.source() || !strings.Contains(p[0].Message, "Ancestors unavailable; within is an error") ||
		!denied(entityIn("component:default/other", "system:default/elsewhere")) {
		t.Errorf("failure: %v", p)
	}
}
