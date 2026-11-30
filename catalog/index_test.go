package main

import (
	"reflect"
	"slices"
	"strings"
	"testing"
)

const relFixture = `apiVersion: kigumi/v1
kind: Domain
metadata: {name: commerce}
spec: {owner: team-a}
---
apiVersion: kigumi/v1
kind: System
metadata: {name: shop}
spec: {owner: team-a, domain: commerce}
---
apiVersion: kigumi/v1
kind: Component
metadata: {name: payments, title: Payments Service, description: Handles Cards, labels: {tier: gold, env: prod}, tags: [java, pci]}
spec:
  type: service
  lifecycle: production
  owner: team-a
  system: shop
  dependsOn: [ledger, resource:default/pg]
  providesApis: [pay-api]
  consumesApis: [bank-api]
---
apiVersion: kigumi/v1
kind: Component
metadata: {name: ledger, labels: {tier: silver}, tags: [java]}
spec: {owner: user:alice, type: Library, lifecycle: Experimental}
---
apiVersion: kigumi/v1
kind: Resource
metadata: {name: pg}
spec: {owner: team-a}
---
apiVersion: kigumi/v1
kind: API
metadata: {name: pay-api}
spec: {owner: team-a}
---
apiVersion: kigumi/v1
kind: API
metadata: {name: bank-api, namespace: ext}
spec: {owner: team-a}
---
apiVersion: kigumi/v1
kind: Group
metadata: {name: team-a}
spec: {parent: org, members: [alice]}
---
apiVersion: kigumi/v1
kind: Group
metadata: {name: org}
---
apiVersion: kigumi/v1
kind: User
metadata: {name: alice}
spec: {memberOf: [team-a], profile: {displayName: Alice}}
---
apiVersion: kigumi/v1
kind: User
metadata: {name: bob}
spec: {memberOf: [team-a]}
`

func fixtureIndex(t *testing.T) *index {
	t.Helper()
	root := t.TempDir()
	writeFile(t, root, "all.yaml", relFixture)
	return loadAll(root, []string{"**/*.yaml"}, nil)
}

func rels(x *index, ref string) []Relation {
	e := x.get(ref)
	if e == nil {
		return nil
	}
	return e.Relations
}

// TestContainmentLoops: an entity inside itself through parents,
// subdomains or systems is a problem on each link of the loop, naming the
// whole loop; a hierarchy without one, and a dangling parent, are not.
func TestContainmentLoops(t *testing.T) {
	root := t.TempDir()
	writeFile(t, root, "all.yaml", `apiVersion: kigumi/v1
kind: Domain
metadata: {name: a}
spec: {subdomainOf: b}
---
apiVersion: kigumi/v1
kind: Domain
metadata: {name: b}
spec: {subdomainOf: a}
---
apiVersion: kigumi/v1
kind: Domain
metadata: {name: c}
spec: {subdomainOf: a}
---
apiVersion: kigumi/v1
kind: Domain
metadata: {name: top}
---
apiVersion: kigumi/v1
kind: Domain
metadata: {name: mid}
spec: {subdomainOf: top}
---
apiVersion: kigumi/v1
kind: Group
metadata: {name: g}
spec: {parent: g}
---
apiVersion: kigumi/v1
kind: Group
metadata: {name: h}
spec: {parent: gone}
`)
	x := loadAll(root, []string{"**/*.yaml"}, nil)
	var got []string
	for _, p := range x.problems {
		if strings.Contains(p.Message, "inside itself") {
			got = append(got, p.Entity+" "+p.Field+": "+p.Message)
		}
	}
	slices.Sort(got)
	want := []string{
		"domain:default/a spec.subdomainOf: is inside itself: domain:default/a → domain:default/b → domain:default/a",
		"domain:default/b spec.subdomainOf: is inside itself: domain:default/a → domain:default/b → domain:default/a",
		"group:default/g spec.parent: is inside itself: group:default/g → group:default/g",
	}
	if !slices.Equal(got, want) {
		t.Errorf("got\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if !slices.Contains(rels(x, "domain:default/top"), Relation{"hasPart", "domain:default/mid"}) {
		t.Errorf("top: %v", rels(x, "domain:default/top"))
	}
}

// TestAncestors: each entity knows every entity it is inside, nearest
// first, through domains, systems, components and groups, however deep;
// not itself, even on a loop; a missing parent ends the chain. Nesting
// deeper than warnDepth is a warning, and within still follows it.
func TestAncestors(t *testing.T) {
	root := t.TempDir()
	writeFile(t, root, "all.yaml", `apiVersion: kigumi/v1
kind: Domain
metadata: {name: top}
---
apiVersion: kigumi/v1
kind: Domain
metadata: {name: mid}
spec: {subdomainOf: top}
---
apiVersion: kigumi/v1
kind: System
metadata: {name: big}
spec: {domain: mid}
---
apiVersion: kigumi/v1
kind: System
metadata: {name: part}
spec: {subsystemOf: big}
---
apiVersion: kigumi/v1
kind: Component
metadata: {name: svc}
spec: {system: part}
---
apiVersion: kigumi/v1
kind: Component
metadata: {name: worker}
spec: {subcomponentOf: svc, system: part, dependsOn: [other]}
---
apiVersion: kigumi/v1
kind: Component
metadata: {name: other}
---
apiVersion: kigumi/v1
kind: Group
metadata: {name: team}
spec: {parent: org}
---
apiVersion: kigumi/v1
kind: Group
metadata: {name: org}
---
apiVersion: kigumi/v1
kind: Domain
metadata: {name: a}
spec: {subdomainOf: b}
---
apiVersion: kigumi/v1
kind: Domain
metadata: {name: b}
spec: {subdomainOf: a}
---
apiVersion: kigumi/v1
kind: Domain
metadata: {name: lost}
spec: {subdomainOf: gone}
`)
	x := loadAll(root, []string{"**/*.yaml"}, nil)
	for ref, want := range map[string]string{
		"component:default/worker": "system:default/part component:default/svc system:default/big domain:default/mid domain:default/top", // two parents, nearest first
		"component:default/svc":    "system:default/part system:default/big domain:default/mid domain:default/top",
		"domain:default/top":       "",
		"group:default/team":       "group:default/org",
		"domain:default/a":         "domain:default/b",
		"domain:default/lost":      "",
		"component:default/other":  "",
	} {
		if got := strings.Join(x.get(ref).ancestors, " "); got != want {
			t.Errorf("%s: %q, want %q", ref, got, want)
		}
	}
	// Depth is the steps to the farthest, by the shortest way.
	if d := x.get("component:default/worker").depth; d != 4 {
		t.Errorf("worker depth %d", d)
	}
	x.warnDeep(3)
	var deep []string
	for _, p := range x.problems {
		if strings.Contains(p.Message, "hierarchy.warnDepth") {
			deep = append(deep, p.Severity+" "+p.Entity+": "+p.Message)
		}
	}
	slices.Sort(deep)
	if want := []string{
		"warning component:default/svc: is nested 4 deep, more than hierarchy.warnDepth (3): is that meant?",
		"warning component:default/worker: is nested 4 deep, more than hierarchy.warnDepth (3): is that meant?",
	}; !slices.Equal(deep, want) {
		t.Errorf("deep: %q", deep)
	}
}

func TestRelationsBothDirections(t *testing.T) {
	x := fixtureIndex(t)
	// bank-api is in namespace ext, so the short consumesApis ref dangles.
	want := map[string][]Relation{
		"component:default/payments": {
			{"consumesApi", "api:default/bank-api"},
			{"dependsOn", "component:default/ledger"},
			{"dependsOn", "resource:default/pg"},
			{"ownedBy", "group:default/team-a"},
			{"partOf", "system:default/shop"},
			{"providesApi", "api:default/pay-api"},
		},
		"component:default/ledger": {
			{"dependencyOf", "component:default/payments"},
			{"ownedBy", "user:default/alice"},
		},
		"resource:default/pg": {
			{"dependencyOf", "component:default/payments"},
			{"ownedBy", "group:default/team-a"},
		},
		"api:default/pay-api": {
			{"apiProvidedBy", "component:default/payments"},
			{"ownedBy", "group:default/team-a"},
		},
		"system:default/shop": {
			{"hasPart", "component:default/payments"},
			{"ownedBy", "group:default/team-a"},
			{"partOf", "domain:default/commerce"},
		},
		"domain:default/commerce": {
			{"hasPart", "system:default/shop"},
			{"ownedBy", "group:default/team-a"},
		},
		"group:default/team-a": {
			{"childOf", "group:default/org"},
			{"hasMember", "user:default/alice"}, // declared on both sides: listed once
			{"hasMember", "user:default/bob"},
			{"ownerOf", "api:default/pay-api"},
			{"ownerOf", "api:ext/bank-api"},
			{"ownerOf", "component:default/payments"},
			{"ownerOf", "domain:default/commerce"},
			{"ownerOf", "resource:default/pg"},
			{"ownerOf", "system:default/shop"},
		},
		"group:default/org": {{"parentOf", "group:default/team-a"}},
		"user:default/alice": {
			{"memberOf", "group:default/team-a"},
			{"ownerOf", "component:default/ledger"},
		},
		"user:default/bob": {{"memberOf", "group:default/team-a"}},
	}
	for ref, w := range want {
		if got := rels(x, ref); !reflect.DeepEqual(got, w) {
			t.Errorf("%s relations:\n got %v\nwant %v", ref, got, w)
		}
	}
	// ext/bank-api exists but has no incoming consumer, because the ref was default/bank-api.
	if got := rels(x, "api:ext/bank-api"); !reflect.DeepEqual(got, []Relation{{"ownedBy", "group:default/team-a"}}) {
		t.Errorf("ext bank-api: %v", got)
	}
}

func TestDanglingRefsAreProblemsAndStillListed(t *testing.T) {
	x := fixtureIndex(t)
	var got []string
	for _, p := range x.problems {
		got = append(got, p.Source+":"+itoa(p.Line)+" "+p.Message)
	}
	if len(got) != 1 || !strings.Contains(got[0], "all.yaml:11 ") || !strings.Contains(got[0], "api:default/bank-api") {
		t.Fatalf("problems: %v", got)
	}
}

func TestEntitiesSortedByKindNamespaceName(t *testing.T) {
	x := fixtureIndex(t)
	var got []string
	for _, e := range x.entities {
		got = append(got, e.Ref())
	}
	if got[0] != "api:default/pay-api" || got[1] != "api:ext/bank-api" || got[2] != "component:default/ledger" || got[3] != "component:default/payments" {
		t.Fatalf("%v", got)
	}
}

func refs(es []*Entity) []string {
	var out []string
	for _, e := range es {
		out = append(out, e.Ref())
	}
	return out
}

func TestQueryFilters(t *testing.T) {
	x := fixtureIndex(t)
	cases := []struct {
		name string
		f    Filter
		want []string
	}{
		{"kind case-insensitive", Filter{Kind: "COMPONENT"}, []string{"component:default/ledger", "component:default/payments"}},
		{"namespace", Filter{Namespace: "ext"}, []string{"api:ext/bank-api"}},
		{"owner", Filter{Owner: "user:default/alice"}, []string{"component:default/ledger"}},
		{"owner and kind", Filter{Owner: "group:default/team-a", Kind: "api"}, []string{"api:default/pay-api", "api:ext/bank-api"}},
		{"label", Filter{Labels: [][2]string{{"tier", "gold"}}}, []string{"component:default/payments"}},
		{"two labels AND", Filter{Labels: [][2]string{{"tier", "gold"}, {"env", "dev"}}}, nil},
		{"type case-insensitive", Filter{Type: "SERVICE"}, []string{"component:default/payments"}},
		{"type and kind", Filter{Type: "library", Kind: "api"}, nil},
		{"lifecycle case-insensitive", Filter{Lifecycle: "experimental"}, []string{"component:default/ledger"}},
		{"lifecycle exact, not substring", Filter{Lifecycle: "prod"}, nil},
		{"tag", Filter{Tag: "java"}, []string{"component:default/ledger", "component:default/payments"}},
		{"tag exact", Filter{Tag: "JAVA"}, nil},
		{"tag and type", Filter{Tag: "java", Type: "service"}, []string{"component:default/payments"}},
		{"q name", Filter{Q: "LEDG"}, []string{"component:default/ledger"}},
		{"q title", Filter{Q: "payments service"}, []string{"component:default/payments"}},
		{"q description", Filter{Q: "cards"}, []string{"component:default/payments"}},
		{"no match", Filter{Kind: "domain", Q: "zzz"}, nil},
	}
	for _, c := range cases {
		if got := refs(x.query(c.f)); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
	}
	if n := len(x.query(Filter{})); n != 11 {
		t.Errorf("unfiltered: %d", n)
	}
}

// q finds Users and Groups by their profile's display name and email too.
func TestQueryMatchesProfile(t *testing.T) {
	e := &Entity{Kind: "User", Metadata: Metadata{Name: "asmith"},
		Spec: map[string]any{"profile": map[string]any{"displayName": "Alice Smith", "email": "alice@corp.example"}}}
	for q, want := range map[string]bool{"alice smith": true, "corp.example": true, "asmith": true, "bob": false} {
		if got := textMatches(e, q); got != want {
			t.Errorf("%q: %v", q, got)
		}
	}
	if textMatches(&Entity{Kind: "Component", Metadata: Metadata{Name: "x"}, Spec: map[string]any{"profile": "odd"}}, "odd") {
		t.Error("a profile that is no object matched")
	}
}

func TestDocumentationRelations(t *testing.T) {
	root := t.TempDir()
	writeFile(t, root, "all.yaml", `apiVersion: kigumi/v1
kind: Component
metadata: {name: receipts}
spec: {owner: dev}
---
apiVersion: kigumi/v1
kind: Group
metadata: {name: dev}
---
apiVersion: kigumi/v1
kind: Documentation
metadata: {name: receipts-runbook}
spec:
  type: runbook
  owner: dev
  source: fs:handbook/receipts
  documents: [receipts, "group:dev"]
`)
	x := loadAll(root, nil, nil)
	if got := x.get("documentation:default/receipts-runbook").Relations; !reflect.DeepEqual(got, []Relation{
		{"documents", "component:default/receipts"}, {"documents", "group:default/dev"}, {"ownedBy", "group:default/dev"},
	}) {
		t.Errorf("documentation: %v", got)
	}
	if got := x.get("component:default/receipts").Relations; !slices.Contains(got, Relation{"documentedBy", "documentation:default/receipts-runbook"}) {
		t.Errorf("component: %v", got)
	}
	if got := x.get("group:default/dev").Relations; !slices.Contains(got, Relation{"documentedBy", "documentation:default/receipts-runbook"}) ||
		!slices.Contains(got, Relation{"ownerOf", "documentation:default/receipts-runbook"}) {
		t.Errorf("group: %v", got)
	}
	if len(x.problems) != 0 {
		t.Errorf("problems: %v", x.problems)
	}
}
