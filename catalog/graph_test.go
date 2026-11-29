package main

import (
	"fmt"
	catalogspec "kigumi.sadman.xyz/kigumi/spec/catalog"
	"math"
	"strings"
	"testing"
)

func relIndex(t *testing.T, extra string) *index {
	t.Helper()
	root := t.TempDir()
	writeFile(t, root, "all.yaml", relFixture+extra)
	return loadAll(root, nil, nil)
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
	g := buildGraph(x, open, x.get("component:default/payments"), 1, "/catalog", nil)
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
	// One main edge per node besides the centre; others between neighbours
	// stay in the background.
	main := 0
	for _, e := range g.Edges {
		if !e.Extra {
			main++
		} else if e.from.Center || e.to.Center {
			t.Errorf("extra edge at the centre: %+v", e)
		}
	}
	if main != len(g.Nodes)-1 {
		t.Errorf("main edges %d of %d nodes", main, len(g.Nodes))
	}
	if !edges["system:default/shop ownedBy group:default/team-a"] {
		t.Errorf("edge between neighbours missing: %v", edges)
	}
	// What it points at goes right, what points at it left.
	if n := got["group:default/team-a"]; n.X <= 0 {
		t.Errorf("owner at %g", n.X)
	}
	if strings.Join(g.Kinds, ",") != "api,component,group,resource,system" {
		t.Errorf("kinds %v", g.Kinds)
	}

	g = buildGraph(x, open, x.get("component:default/payments"), 2, "/catalog", nil)
	got = nodeRefs(g)
	for _, ref := range []string{"domain:default/commerce", "group:default/org", "user:default/alice", "user:default/bob"} {
		if n := got[ref]; n == nil || n.depth != 2 {
			t.Errorf("depth 2: %s = %+v", ref, n)
		}
	}
	noOverlap(t, g)
}

func TestGraphSides(t *testing.T) {
	x := relIndex(t, `---
apiVersion: kigumi/v1
kind: Component
metadata: {name: consumer}
spec: {dependsOn: [payments]}
---
apiVersion: kigumi/v1
kind: Component
metadata: {name: consumer2}
spec: {dependsOn: [consumer]}
`)
	g := buildGraph(x, &readSet{}, x.get("component:default/payments"), 2, "/catalog", nil)
	got := nodeRefs(g)
	if a, b := got["component:default/consumer"], got["component:default/consumer2"]; a == nil || b == nil || a.X >= 0 || b.X >= a.X {
		t.Fatalf("what depends on the entity goes left, further at two hops: %+v %+v", a, b)
	}
	noOverlap(t, g)
}

func TestGraphHide(t *testing.T) {
	x := relIndex(t, `---
apiVersion: kigumi/v1
kind: Resource
metadata: {name: gate}
spec: {type: database, dependsOn: [payments]}
---
apiVersion: kigumi/v1
kind: Component
metadata: {name: behind-gate}
spec: {dependsOn: [resource:default/gate]}
`)
	center := x.get("component:default/payments")
	all := buildGraph(x, &readSet{}, center, 2, "/catalog", nil)
	if nodeRefs(all)["component:default/behind-gate"] == nil {
		t.Fatal("no entity behind the gate to hide")
	}
	g := buildGraph(x, &readSet{}, center, 2, "/catalog", []string{"resource", "nonsense"})
	got := nodeRefs(g)
	if got["resource:default/gate"] != nil || got["component:default/behind-gate"] != nil {
		t.Errorf("a hidden kind and what is reached only through it stay: %v", got)
	}
	if got[center.Ref()] == nil {
		t.Error("the centre went")
	}
	for _, e := range g.Edges {
		if got[e.from.Ref] == nil || got[e.to.Ref] == nil {
			t.Errorf("edge to a hidden node: %s %s", e.from.Ref, e.to.Ref)
		}
	}
	noOverlap(t, g)
	if g.Height >= all.Height {
		t.Errorf("rows did not close up: %g, all %g", g.Height, all.Height)
	}
	if strings.Join(g.Kinds, ",") != strings.Join(all.Kinds, ",") {
		t.Errorf("legend %v, want %v", g.Kinds, all.Kinds)
	}
	if !g.Off("resource") || g.Off("nonsense") || g.Off("group") || g.KindLabel("api") != "API" {
		t.Errorf("hide %v", g.hide)
	}
	if q := g.Toggle("resource"); q != "?depth=2" {
		t.Errorf("toggle off %q", q)
	}
	if q := g.Toggle("group"); q != "?depth=2&hide=group,resource" {
		t.Errorf("toggle on %q", q)
	}
	if q := g.AtDepth(1); q != "?hide=resource" {
		t.Errorf("depth %q", q)
	}
}

func TestGraphGroupsLabels(t *testing.T) {
	var b strings.Builder
	b.WriteString("---\napiVersion: kigumi/v1\nkind: Group\nmetadata: {name: big}\nspec:\n  members: [u0, u1, u2]\n")
	for i := range 3 {
		fmt.Fprintf(&b, "---\napiVersion: kigumi/v1\nkind: User\nmetadata: {name: u%d}\nspec: {}\n", i)
	}
	x := relIndex(t, b.String())
	g := buildGraph(x, &readSet{}, x.get("group:default/big"), 1, "/catalog", nil)
	if len(g.Labels) != 1 || !strings.HasSuffix(g.Labels[0].Text, " ×3") {
		t.Fatalf("labels %+v", g.Labels)
	}
	for _, e := range g.Edges {
		if e.Labelled {
			t.Errorf("grouped edge has its own label: %+v", e)
		}
	}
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
	g := buildGraph(x, &readSet{}, x.get("group:default/big"), 1, "/catalog", nil)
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
	g := buildGraph(x, rs, x.get("component:default/payments"), 2, "/catalog", nil)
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

// Every relation pair the built-in kinds declare is drawn as one arrow:
// canonical names one of the two as the forward way.
func TestCanonicalCoversRelations(t *testing.T) {
	for _, f := range catalogspec.RefFields {
		fwd, inv := canonical[f.Inverse], canonical[f.Relation]
		if fwd != f.Relation && inv != f.Inverse {
			t.Errorf("%s.%s: neither %s nor %s is in canonical", f.Kind, f.Name, f.Relation, f.Inverse)
		}
	}
}
