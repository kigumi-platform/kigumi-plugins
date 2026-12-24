package entitymatch

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
)

func parse(t *testing.T, s string) Match {
	t.Helper()
	var m Match
	if err := json.Unmarshal([]byte(s), &m); err != nil {
		t.Fatal(err)
	}
	return m
}

// A kind that is not built in is matched with its group, never by its
// name alone.
func TestMatchesGroupKinds(t *testing.T) {
	pol := Entity{APIVersion: "rbac.kigumi/v1", Kind: "Policy"}
	other := Entity{APIVersion: "opa.acme.com/v1", Kind: "Policy"}
	for match, want := range map[string][2]bool{
		`{"kinds": ["policy.rbac.kigumi"]}`:  {true, false},
		`{"kinds": ["Policy.RBAC.kigumi"]}`:  {true, false},
		`{"kinds": ["policy"]}`:              {false, false},
		`{"kinds": ["policy.opa.acme.com"]}`: {false, true},
	} {
		m := parse(t, match)
		if got := [2]bool{m.Matches(pol), m.Matches(other)}; got != want {
			t.Errorf("%s: %v, want %v", match, got, want)
		}
	}
}

// CheckKindRefs refuses exactly the kinds Matches never takes for an entity
// of the kind they name, so a caller that applies matches itself reports
// what selects nothing; in not too.
func TestCheckKindRefsTiesMatches(t *testing.T) {
	universe := []Entity{
		{APIVersion: "kigumi/v1", Kind: "Component"}, {APIVersion: "backstage.io/v1alpha1", Kind: "Component"},
		{APIVersion: "kigumi/v1", Kind: "Group"}, {APIVersion: "rbac.kigumi/v1", Kind: "Policy"},
		{APIVersion: "opa.acme.com/v1", Kind: "Policy"},
	}
	for _, k := range []string{"component", "Component", "component.kigumi", "group", "Group.Kigumi",
		"policy", "Policy", "policy.rbac.kigumi", "Policy.RBAC.kigumi", "policy.opa.acme.com"} {
		m := Match{Kinds: []string{k}}
		selects := false
		for _, e := range universe {
			selects = selects || m.Matches(e)
		}
		err := m.CheckKindRefs()
		if (err == nil) != selects {
			t.Errorf("%s: CheckKindRefs %v, but Matches selects some entity: %v", k, err, selects)
		}
		n := Match{Not: []Match{m}}
		if (n.CheckKindRefs() == nil) != selects {
			t.Errorf("not %s: CheckKindRefs %v", k, n.CheckKindRefs())
		}
		if err != nil && !strings.HasPrefix(n.CheckKindRefs().Error(), "not[0].kinds[0]: ") {
			t.Errorf("not %s: %v, want the path", k, n.CheckKindRefs())
		}
	}
}

// Asks names what Matches cannot tell of an entity that does not say its
// tier and problems, for no user: exactly the matches it then selects
// nothing of, though the entity has all they ask of its own fields.
func TestAsksTiesMatches(t *testing.T) {
	e := Entity{APIVersion: "kigumi/v1", Kind: "Component", Name: "pay", Relations: []Relation{{"ownedBy", "group:default/dev"}}}
	for match, want := range map[string]string{
		`{"kinds": ["component"]}`:                       "",
		`{"owners": ["dev"], "not": [{"names": ["x"]}]}`: "",
		`{"owners": ["me"]}`:                             "user",
		`{"not": [{"relations": [{"type": "ownedBy", "targets": ["my-groups"]}]}]}`: "user",
		`{"tiers": ["production"]}`:                                    "tiers",
		`{"not": [{"tiers": ["staging"]}]}`:                            "tiers",
		`{"problems": "none"}`:                                         "problems",
		`{"not": [{"problems": "no-errors"}], "kinds": ["component"]}`: "problems",
		`{"within": ["domain:commerce"]}`:                              "within",
		`{"not": [{"within": ["system:x"]}]}`:                          "within",
	} {
		m := parse(t, match)
		if got := m.Asks(); got != want {
			t.Errorf("%s: Asks %q, want %q", match, got, want)
		}
		if m.Matches(e) != (want == "") {
			t.Errorf("%s: Matches %v, but Asks %q", match, m.Matches(e), want)
		}
	}
}

// TestWithin: within takes an entity inside any of the refs, at any depth,
// by the ancestors the caller says it knows; never the entity itself, and
// nothing when they are not known, even through not.
func TestWithin(t *testing.T) {
	worker := Entity{APIVersion: "kigumi/v1", Kind: "Component", Name: "payments-worker", AncestorsKnown: true,
		Ancestors: []string{"component:default/payments", "system:default/billing", "domain:default/sales", "domain:default/commerce"}}
	commerce := Entity{APIVersion: "kigumi/v1", Kind: "Domain", Name: "commerce", AncestorsKnown: true}
	for _, c := range []struct {
		match string
		e     Entity
		want  bool
	}{
		{`{"within": ["domain:commerce"]}`, worker, true},
		{`{"within": ["Domain:default/Commerce "]}`, worker, true}, // as refs are written
		{`{"within": ["component:payments"]}`, worker, true},
		{`{"within": ["domain:other", "system:billing"]}`, worker, true},
		{`{"within": ["domain:other"]}`, worker, false},
		{`{"within": ["domain:commerce"]}`, commerce, false}, // not itself
		{`{"not": [{"within": ["domain:sales"]}]}`, worker, false},
		{`{"not": [{"within": ["domain:sales"]}]}`, commerce, true},
		{`{"within": ["domain:commerce"]}`, Entity{APIVersion: "kigumi/v1", Kind: "Component", Name: "x", Ancestors: worker.Ancestors}, false},
		{`{"not": [{"within": ["domain:other"]}]}`, Entity{APIVersion: "kigumi/v1", Kind: "Component", Name: "x"}, false},
	} {
		m := parse(t, c.match)
		if got := m.Matches(c.e); got != c.want {
			t.Errorf("%s on %s: %v, want %v", c.match, c.e.Name, got, c.want)
		}
	}
	// A ref without its kind is not one within takes.
	if m := parse(t, `{"within": ["commerce"]}`); m.Check() == nil {
		t.Error("within took a ref without a kind")
	}
}

func TestMatches(t *testing.T) {
	svc := Entity{APIVersion: "kigumi/v1", Kind: "Component", Type: "service", Annotations: map[string]string{"argocd/app": "pay"}}
	lib := Entity{APIVersion: "backstage.io/v1alpha1", Kind: "Component", Type: "library"}
	doc := Entity{APIVersion: "kigumi/v1", Kind: "Documentation", Type: "guide"}
	for _, tc := range []struct {
		match string
		want  [3]bool // svc, lib, doc
	}{
		{`{}`, [3]bool{true, true, true}},
		{`{"kinds": ["component"]}`, [3]bool{true, true, false}},
		{`{"types": ["service", "guide"]}`, [3]bool{true, false, true}},
		{`{"annotations": {"argocd/app": "*"}}`, [3]bool{true, false, false}},
		{`{"annotations": {"argocd/app": "other"}}`, [3]bool{false, false, false}},
		{`{"not": [{"kinds": ["Documentation"]}]}`, [3]bool{true, true, false}},
		{`{"kinds": ["component"], "not": [{"types": ["library"]}]}`, [3]bool{true, false, false}},
		{`{"not": [{"kinds": ["component"], "types": ["library"]}]}`, [3]bool{true, false, true}}, // both must match to leave out
		{`{"not": [{"types": ["library"]}, {"annotations": {"argocd/app": "*"}}]}`, [3]bool{false, false, true}},
	} {
		m := parse(t, tc.match)
		if err := m.Check(); err != nil {
			t.Fatalf("%s: %v", tc.match, err)
		}
		got := [3]bool{m.Matches(svc), m.Matches(lib), m.Matches(doc)}
		if got != tc.want {
			t.Errorf("%s: %v, want %v", tc.match, got, tc.want)
		}
	}
}

func TestCheck(t *testing.T) {
	for s, want := range map[string]string{
		`{"not": [{}]}`:                          "empty entry",
		`{"not": [{"not": [{"kinds": ["x"]}]}]}`: "no not of its own",
		`{"not": [` + strings.Repeat(`{"kinds": ["x"]},`, MaxNot) + `{"kinds": ["x"]}]}`: "at most",
	} {
		m := parse(t, s)
		if err := m.Check(); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q", s, err, want)
		}
	}
}

func TestExclude(t *testing.T) {
	m := parse(t, `{"kinds": ["component"], "not": [{"types": ["library"]}]}`)
	x := m.Exclude(Match{Kinds: []string{"Documentation"}})
	if len(x.Not) != 2 || len(m.Not) != 1 {
		t.Fatalf("Exclude: %+v, original %+v", x.Not, m.Not)
	}
	b, _ := json.Marshal(x)
	if string(b) != `{"kinds":["component"],"not":[{"types":["library"]},{"kinds":["Documentation"]}]}` {
		t.Errorf("%s", b)
	}
}

func TestSupports(t *testing.T) {
	r := httptest.NewRequest("GET", "/", nil)
	if Supports(r, "not") {
		t.Fatal("no header")
	}
	r.Header.Set(Header, "other, not")
	if !Supports(r, "not") || Supports(r, "no") {
		t.Fatal("listed")
	}
}

// TestMayMatchRef checks the first cut from a ref alone: kind, namespace
// and name rule an entity out; other fields need the entity.
func TestMayMatchRef(t *testing.T) {
	m := Match{Kinds: []string{"component"}, Namespaces: []string{"default"}, Names: []string{"pay*"}, Owners: []string{"dev"}}
	for ref, want := range map[string]bool{
		"component:default/payments": true,
		"Component:default/payments": true,
		"group:default/payments":     false,
		"component:other/payments":   false,
		"component:default/ledger":   false,
		"not-a-ref":                  true,
	} {
		if got := m.MayMatchRef(ref); got != want {
			t.Errorf("MayMatchRef(%s) = %v", ref, got)
		}
	}
	if !(&Match{}).MayMatchRef("group:default/dev") {
		t.Error("an empty match rules nothing out")
	}
}
