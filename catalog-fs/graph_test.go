package main

import (
	"fmt"
	"math"
	"strings"
	"testing"
)

func relIndex(t *testing.T, extra string) *index {
	t.Helper()
	root := t.TempDir()
	writeFile(t, root, "all.yaml", relFixture+extra)
	return loadAll(root, defaultInclude, nil)
}

func nodeRefs(g *graphView) map[string]*graphNode {
	m := map[string]*graphNode{}
	for _, n := range g.Nodes {
		m[n.Ref] = n
	}
	return m
}

func TestGraphDepth(t *testing.T) {
	x := relIndex(t, "")
	open := &readSet{}
	g := buildGraph(x, open, x.get("component:default/payments"), 1, "/catalog")
	got := nodeRefs(g)
	want := []string{"component:default/payments", "group:default/team-a", "system:default/shop",
		"component:default/ledger", "resource:default/pg", "api:default/pay-api", "api:default/bank-api"}
	if len(got) != len(want) {
		t.Fatalf("nodes %v", got)
	}
	for _, ref := range want {
		if got[ref] == nil {
			t.Errorf("missing %s", ref)
		}
	}
	if n := got["api:default/bank-api"]; !n.Missing || n.Href != "" {
		t.Errorf("dangling ref should be a missing node: %+v", n)
	}
	if !got["component:default/payments"].Center || got["component:default/payments"].X != 0 {
		t.Error("center node")
	}
	if n := got["group:default/team-a"]; n.Href != "/catalog/group/default/team-a" || n.Kind != "Group" {
		t.Errorf("team-a node %+v", n)
	}
	// One arrow per relation pair, pointing the forward way.
	edges := map[string]bool{}
	for _, e := range g.Edges {
		edges[e.from.Ref+" "+e.Type+" "+e.to.Ref] = true
	}
	for _, e := range []string{
		"component:default/payments ownedBy group:default/team-a",
		"component:default/payments partOf system:default/shop",
		"component:default/payments dependsOn component:default/ledger",
		"component:default/payments providesApi api:default/pay-api",
	} {
		if !edges[e] {
			t.Errorf("missing edge %s in %v", e, edges)
		}
	}
	// One edge per node besides the centre, none between two neighbours.
	if len(edges) != len(g.Nodes)-1 || edges["system:default/shop ownedBy group:default/team-a"] {
		t.Errorf("edges: %v", edges)
	}
	if strings.Join(g.Kinds, ",") != "API,Component,Group,Resource,System" {
		t.Errorf("kinds %v", g.Kinds)
	}

	g = buildGraph(x, open, x.get("component:default/payments"), 2, "/catalog")
	got = nodeRefs(g)
	for _, ref := range []string{"domain:default/commerce", "group:default/org", "user:default/alice", "user:default/bob"} {
		if n := got[ref]; n == nil || n.depth != 2 {
			t.Errorf("depth 2: %s = %+v", ref, n)
		}
	}
	noOverlap(t, g)
}

func noOverlap(t *testing.T, g *graphView) {
	t.Helper()
	for i, a := range g.Nodes {
		for _, b := range g.Nodes[i+1:] {
			if math.Abs(a.X-b.X) < nodeW && math.Abs(a.Y-b.Y) < nodeH {
				t.Errorf("%s at (%g,%g) overlaps %s at (%g,%g)", a.Ref, a.X, a.Y, b.Ref, b.X, b.Y)
			}
		}
	}
}

func TestGraphMissingAndCap(t *testing.T) {
	var b strings.Builder
	b.WriteString("---\napiVersion: kigumi/v1\nkind: Group\nmetadata: {name: big}\nspec:\n  members: [ghost-user")
	for i := range 100 {
		fmt.Fprintf(&b, ", u%d", i)
	}
	b.WriteString("]\n")
	for i := range 100 {
		fmt.Fprintf(&b, "---\napiVersion: kigumi/v1\nkind: User\nmetadata: {name: u%d}\nspec: {}\n", i)
	}
	x := relIndex(t, b.String())
	g := buildGraph(x, &readSet{}, x.get("group:default/big"), 1, "/catalog")
	if len(g.Nodes) != maxGraphNodes || g.Hidden != 101+1-maxGraphNodes {
		t.Fatalf("nodes %d hidden %d", len(g.Nodes), g.Hidden)
	}
	n := nodeRefs(g)["user:default/ghost-user"]
	if n == nil || !n.Missing || n.Href != "" || n.Kind != "User" {
		t.Fatalf("missing node %+v", n)
	}
	noOverlap(t, g)
}

func TestGraphSkipsUnreadable(t *testing.T) {
	x := relIndex(t, "")
	rs := &readSet{enforced: true, ok: map[string]bool{}}
	for _, e := range x.entities {
		rs.ok[e.Ref()] = e.Ref() != "group:default/team-a"
	}
	g := buildGraph(x, rs, x.get("component:default/payments"), 2, "/catalog")
	got := nodeRefs(g)
	// team-a is hidden, and so is what is only reachable through it.
	for _, ref := range []string{"group:default/team-a", "group:default/org", "user:default/bob"} {
		if got[ref] != nil {
			t.Errorf("%s shown", ref)
		}
	}
	// alice is reachable through ledger's owner.
	if got["user:default/alice"] == nil || got["system:default/shop"] == nil {
		t.Errorf("readable nodes missing: %v", got)
	}
	for _, e := range g.Edges {
		if e.from.Ref == "group:default/team-a" || e.to.Ref == "group:default/team-a" {
			t.Errorf("edge to hidden node: %+v", e)
		}
	}
}
