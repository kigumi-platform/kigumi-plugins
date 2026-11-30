package entitymatch

import (
	"encoding/json"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	catalogspec "kigumi.sadman.xyz/kigumi/spec/catalog"
)

// payments is a component with a value for every field a match reads.
func payments(t *testing.T) Entity {
	t.Helper()
	e, err := FromJSON(json.RawMessage(`{
		"apiVersion": "backstage.io/v1alpha1", "kind": "Component",
		"metadata": {"name": "Payments-API", "namespace": "team-a", "tags": ["go", "pci-dss"],
			"labels": {"env": "prod-eu", "empty": ""}, "annotations": {"kigumi/created-by": "user:alice"}},
		"spec": {"type": "Service", "lifecycle": "Production", "region": "eu-west", "port": 8080, "ha": true, "nested": {"zone": "a"}, "list": ["x"]},
		"relations": [
			{"type": "ownedBy", "targetRef": "group:default/payments"},
			{"type": "partOf", "targetRef": "system:default/billing"},
			{"type": "inEnvironment", "targetRef": "environment:default/prod-eu"},
			{"type": "dependsOn", "targetRef": "resource:default/payments-db"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	e.Tier, e.TierKnown, e.ProblemsKnown = "production", true, true
	return e
}

func bare() Entity {
	return Entity{APIVersion: "kigumi/v1", Kind: "Component", Name: "x", TierKnown: true, ProblemsKnown: true}
}

func TestFromJSON(t *testing.T) {
	e := payments(t)
	if e.Name != "Payments-API" || e.Namespace != "team-a" || e.Type != "Service" || e.Lifecycle != "Production" ||
		!slices.Equal(e.Tags, []string{"go", "pci-dss"}) || e.Labels["env"] != "prod-eu" || e.Annotations["kigumi/created-by"] != "user:alice" ||
		len(e.Relations) != 4 || e.Relations[0] != (Relation{"ownedBy", "group:default/payments"}) {
		t.Errorf("%+v", e)
	}
	if _, err := FromJSON(json.RawMessage(`[1]`)); err == nil {
		t.Error("an array is not an entity")
	}
}

func alice() *Identity {
	parents := map[string][]string{
		"group:default/payments": {"group:default/billing"},
		"group:default/billing":  {"group:default/finance"},
		"group:default/finance":  {"group:default/payments"}, // a cycle
	}
	return &Identity{Ref: "user:default/alice", Groups: []string{"group:default/dev"}, Parents: func(g string) []string { return parents[g] }}
}

func TestMatchesFor(t *testing.T) {
	e := payments(t)
	who := alice()
	who.Groups = []string{"Group:Default/Payments"} // refs are lowercased
	for _, tc := range []struct {
		match string
		want  bool
		who   *Identity
	}{
		{`{}`, true, nil},
		{`{"kinds": ["COMPONENT"]}`, true, nil},
		{`{"kinds": ["api", "component"]}`, true, nil},
		{`{"kinds": ["api"]}`, false, nil},
		// types and lifecycles: glob, without regard to case
		{`{"types": ["service"]}`, true, nil},
		{`{"types": ["SERV*"]}`, true, nil},
		{`{"types": ["web-*", "*vice"]}`, true, nil},
		{`{"types": ["web"]}`, false, nil},
		{`{"lifecycles": ["prod*"]}`, true, nil},
		{`{"lifecycles": ["staging"]}`, false, nil},
		// tiers: exact
		{`{"tiers": ["staging", "production"]}`, true, nil},
		{`{"tiers": ["Production"]}`, false, nil},
		// namespaces, names, tags: glob with case
		{`{"namespaces": ["team-*"]}`, true, nil},
		{`{"namespaces": ["Team-*"]}`, false, nil},
		{`{"names": ["Payments-*"]}`, true, nil},
		{`{"names": ["payments-*"]}`, false, nil},
		{`{"tags": ["pci-*"]}`, true, nil},
		{`{"tags": ["PCI-*"]}`, false, nil},
		{`{"tags": ["java", "go"]}`, true, nil},
		// labels and annotations: every pair
		{`{"labels": {"env": "prod*"}}`, true, nil},
		{`{"labels": {"env": "prod*", "tier": "*"}}`, false, nil},
		{`{"labels": {"env": "*", "empty": "*"}}`, true, nil},
		{`{"labels": {"env": "PROD*"}}`, false, nil},
		{`{"annotations": {"kigumi/created-by": "user:*"}}`, true, nil},
		{`{"annotations": {"kigumi/created-by": "user:*", "x": "*"}}`, false, nil},
		// refs
		{`{"owners": ["payments"]}`, true, nil},
		{`{"owners": ["Group:default/Payments"]}`, true, nil},
		{`{"owners": ["user:payments"]}`, false, nil},
		{`{"owners": ["other", "payments"]}`, true, nil},
		{`{"systems": ["billing"]}`, true, nil},
		{`{"systems": ["group:billing"]}`, false, nil},
		{`{"environments": ["prod-eu"]}`, true, nil},
		{`{"environments": ["prod-us"]}`, false, nil},
		// relations: each item holds
		{`{"relations": [{"type": "dependsOn", "targets": ["resource:payments-db"]}]}`, true, nil},
		{`{"relations": [{"type": "dependsOn", "targets": ["resource:payments-db"]}, {"type": "hasMember", "targets": ["user:x"]}]}`, false, nil},
		{`{"relations": [{"type": "dependsonn", "targets": ["resource:payments-db"]}]}`, false, nil},
		// fields: text of string, number and boolean
		{`{"fields": {"spec.region": "eu-*"}}`, true, nil},
		{`{"fields": {"spec.port": "80*", "spec.ha": "true"}}`, true, nil},
		{`{"fields": {"spec.nested.zone": "a"}}`, true, nil},
		{`{"fields": {"spec.region": "EU-*"}}`, false, nil},
		{`{"fields": {"spec.list": "*"}}`, false, nil},
		{`{"fields": {"spec.nested": "*"}}`, false, nil},
		{`{"fields": {"spec.none": "*"}}`, false, nil},
		{`{"fields": {"metadata.name": "Pay*"}}`, true, nil},
		// problems
		{`{"problems": "none"}`, true, nil},
		{`{"problems": "no-errors"}`, true, nil},
		// not
		{`{"not": [{"lifecycles": ["production"]}]}`, false, nil},
		{`{"not": [{"lifecycles": ["staging"]}, {"tags": ["java"]}]}`, true, nil},
		{`{"not": [{"lifecycles": ["production"], "tags": ["java"]}]}`, true, nil},
		// me and my-groups
		{`{"owners": ["me"]}`, false, nil},
		{`{"owners": ["my-groups"]}`, true, who}, // the user is directly in payments, which owns it
		{`{"owners": ["my-groups"]}`, false, nil},
		{`{"owners": ["me"]}`, false, who},
		{`{"owners": ["me", "payments"]}`, false, nil}, // uses me: nothing without a user
		{`{"relations": [{"type": "ownedBy", "targets": ["my-groups"]}]}`, false, nil},
		{`{"not": [{"owners": ["me"]}]}`, false, nil},
	} {
		m := parse(t, tc.match)
		if got := m.MatchesFor(e, tc.who); got != tc.want {
			t.Errorf("%s: %v, want %v", tc.match, got, tc.want)
		}
	}
}

func TestMissingValueMatchesNoPattern(t *testing.T) {
	e := bare() // no type, lifecycle, tags, labels, tier
	for _, s := range []string{
		`{"types": ["*"]}`, `{"lifecycles": ["*"]}`, `{"tags": ["*"]}`, `{"labels": {"a": "*"}}`,
		`{"annotations": {"a": "*"}}`, `{"fields": {"spec.a": "*"}}`, `{"tiers": ["other"]}`,
		`{"owners": ["*"]}`, `{"names": ["y"]}`,
	} {
		m := parse(t, s)
		if m.Matches(e) {
			t.Errorf("%s matches an entity without the value", s)
		}
	}
	// An entity without a namespace is in default.
	if m := parse(t, `{"namespaces": ["default"]}`); !m.Matches(e) {
		t.Error("no namespace is default")
	}
}

func TestProblems(t *testing.T) {
	warn := bare()
	warn.Problems = 1
	bad := bare()
	bad.Problems, bad.ErrorProblems = 2, 1
	none, noErr := parse(t, `{"problems": "none"}`), parse(t, `{"problems": "no-errors"}`)
	if got := [4]bool{none.Matches(warn), none.Matches(bad), noErr.Matches(warn), noErr.Matches(bad)}; got != [4]bool{false, false, true, false} {
		t.Errorf("%v", got)
	}
}

// A match on a tier or problems the caller did not tell selects nothing,
// also through not, which would otherwise exclude nothing.
func TestUnknownFailsClosed(t *testing.T) {
	e := bare()
	e.TierKnown, e.ProblemsKnown = false, false
	for _, src := range []string{
		`{"tiers": ["production"]}`,
		`{"not": [{"tiers": ["production"]}]}`,
		`{"problems": "none"}`,
		`{"not": [{"problems": "none"}]}`,
	} {
		if m := parse(t, src); m.Matches(e) {
			t.Errorf("%s selects an entity whose tier and problems are not known", src)
		}
	}
	if m := parse(t, `{"names": ["x"]}`); !m.Matches(e) {
		t.Error("a match on neither needs them known")
	}
}

// groupDepth widens my-groups by childOf steps, and a cycle ends.
func TestGroupDepth(t *testing.T) {
	e := bare()
	e.Relations = []Relation{{"ownedBy", "group:default/finance"}}
	who := alice()
	who.Groups = []string{"group:default/payments"}
	for depth, want := range []bool{false, false, true, true, true} {
		m := Match{Owners: []string{"my-groups"}, GroupDepth: depth}
		if got := m.MatchesFor(e, who); got != want {
			t.Errorf("groupDepth %d: %v, want %v", depth, got, want)
		}
	}
	// Without Parents only the direct groups count.
	who.Parents = nil
	if m := (Match{Owners: []string{"my-groups"}, GroupDepth: 5}); m.MatchesFor(e, who) {
		t.Error("no parents")
	}
}

func TestMe(t *testing.T) {
	e := bare()
	e.Relations = []Relation{{"hasMember", "user:default/alice"}, {"ownedBy", "user:default/alice"}}
	m := parse(t, `{"relations": [{"type": "hasMember", "targets": ["me"]}], "owners": ["me"]}`)
	if m.Matches(e) {
		t.Error("me matches nothing without a user")
	}
	if !m.MatchesFor(e, alice()) {
		t.Error("me is the user")
	}
	if m.MatchesFor(e, &Identity{Ref: "user:default/bob"}) {
		t.Error("me is not bob")
	}
	// A group that is called me is not me.
	g := bare()
	g.Relations = []Relation{{"ownedBy", "group:default/me"}}
	lit := parse(t, `{"owners": ["group:default/me"]}`)
	if !lit.Matches(g) {
		t.Error("group:default/me is a ref")
	}
}

func TestCheckSelector(t *testing.T) {
	for s, want := range map[string]string{
		`{"filter": "true"}`:                                "filter is not supported here",
		`{"not": [{"filter": "true"}]}`:                     "filter is not supported here",
		`{"types": [""]}`:                                   "",
		`{"tiers": ["prod"]}`:                               "",
		`{"groupDepth": 6}`:                                 "",
		`{"groupDepth": -1}`:                                "",
		`{"problems": "some"}`:                              "",
		`{"owners": ["a b c/d/e"]}`:                         "",
		`{"relations": [{"type": "x", "targets": []}]}`:     "",
		`{"relations": [{"type": "x", "targets": ["a"]}]}`:  "", // not a full ref
		`{"fields": {"status.x": "a"}}`:                     "",
		`{"kinds": ["` + strings.Repeat("a", 257) + `"]}`:   "",
		`{"tags": [` + strings.Repeat(`"a",`, 50) + `"a"]}`: "",
		`{"labels": {"a": ""}}`:                             "",
		`{"systems": ["me"]}`:                               "",
		`{"not": [{"not": [{"kinds": ["x"]}]}]}`:            "no not of its own",
	} {
		m := parse(t, s)
		err := m.Check()
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q", s, err, want)
		}
	}
	for _, s := range []string{
		`{}`, `{"owners": ["me", "my-groups", "dev", "group:team/dev"], "groupDepth": 5}`,
		`{"relations": [{"type": "hasMember", "targets": ["me", "user:default/a"]}]}`,
		`{"fields": {"spec.region": "eu-*", "metadata.annotations.kigumi/x": "*"}}`,
	} {
		m := parse(t, s)
		if err := m.Check(); err != nil {
			t.Errorf("%s: %v", s, err)
		}
	}
}

// Every example the schema gives is a match that checks, and Match has
// exactly the schema's fields, so a field added there is added here.
func TestSchemaTie(t *testing.T) {
	b, err := catalogspec.FS.ReadFile("selector.yml")
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Properties map[string]any `yaml:"properties"`
		Examples   []any          `yaml:"examples"`
	}
	if err := yaml.Unmarshal(b, &doc); err != nil {
		t.Fatal(err)
	}
	var props []string
	for k := range doc.Properties {
		props = append(props, k)
	}
	slices.Sort(props)
	got := jsonFields(reflect.TypeFor[Match]())
	slices.Sort(got)
	if !slices.Equal(props, got) {
		t.Errorf("Match has JSON fields %v, selector.yml has %v", got, props)
	}
	// Schema() is the core schema: the same properties, no references left.
	s := Schema("d")
	sp, _ := s["properties"].(map[string]any)
	if len(sp) != len(props) || s["description"] != "d" {
		t.Errorf("Schema: %v", s)
	}
	if b, _ := json.Marshal(s); strings.Contains(string(b), `"$ref"`) || strings.Contains(string(b), `$defs`) {
		t.Errorf("Schema keeps references: %s", b)
	}
	for _, ex := range doc.Examples {
		b, _ := json.Marshal(ex)
		m := parse(t, string(b))
		err := m.Check()
		if ex.(map[string]any)["filter"] != nil {
			if err == nil || !strings.Contains(err.Error(), "filter") {
				t.Errorf("%s: %v", b, err)
			}
			continue
		}
		if err != nil {
			t.Errorf("%s: %v", b, err)
		}
	}
	// The schema in Schema() is the one used to check: a limit it has is in it.
	not := sp["not"].(map[string]any)
	if _, ok := not["items"].(map[string]any)["properties"].(map[string]any)["not"]; ok {
		t.Error("a not entry has no not")
	}
	if mi := sp["owners"].(map[string]any)["maxItems"]; mi != 50 && mi != 50.0 {
		t.Errorf("owners maxItems %v", mi)
	}
}

func jsonFields(t reflect.Type) []string {
	var out []string
	for f := range t.Fields() {
		name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		out = append(out, name)
	}
	return out
}

// bodyOnly are the fields with no query-string form.
var bodyOnly = []string{"not", "filter"}

// paramNames are the query parameters of the fields, as the docs name them.
var paramNames = map[string]string{"kinds": "kind", "types": "type", "lifecycles": "lifecycle", "tiers": "tier", "namespaces": "namespace",
	"names": "name", "tags": "tag", "labels": "label", "annotations": "annotation", "owners": "owner", "systems": "system",
	"environments": "environment", "within": "within", "relations": "relation", "fields": "field", "problems": "problems", "groupDepth": "group-depth"}

// full is a match with every field set.
func full(t *testing.T) Match {
	return parse(t, `{"kinds": ["component", "api"], "types": ["service"], "lifecycles": ["production", "exp*"], "tiers": ["production"],
		"namespaces": ["team-*"], "names": ["pay*"], "tags": ["go"], "labels": {"env": "prod*", "tier": "*"},
		"annotations": {"kigumi/created-by": "user:*"}, "owners": ["me", "my-groups", "group:a/b"], "systems": ["billing"], "environments": ["prod"], "within": ["domain:commerce"],
		"relations": [{"type": "hasMember", "targets": ["me", "user:default/a"]}, {"type": "dependsOn", "targets": ["resource:default/db"]}],
		"fields": {"spec.region": "eu-*"}, "problems": "no-errors", "groupDepth": 2,
		"not": [{"tags": ["x"]}], "filter": "true"}`)
}

// Every field of Match has a query parameter, or is listed as body only,
// and a match comes back from its parameters as it was.
func TestParamsTie(t *testing.T) {
	m := full(t)
	rv := reflect.ValueOf(m)
	q := m.Params()
	for f := range reflect.TypeFor[Match]().Fields() {
		name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		if rv.FieldByName(f.Name).IsZero() {
			t.Errorf("the full match leaves %s out", name)
		}
		if slices.Contains(bodyOnly, name) {
			continue
		}
		// Clear every other field: this one alone must make a parameter.
		one := Match{}
		reflect.ValueOf(&one).Elem().FieldByName(f.Name).Set(rv.FieldByName(f.Name))
		if p := one.Params(); len(p) != 1 || p[paramNames[name]] == nil {
			t.Errorf("%s: parameters %v, want %s", name, p, paramNames[name])
		}
		back, err := FromParams(one.Params())
		if err != nil || !reflect.DeepEqual(back, one) {
			t.Errorf("%s: %+v, %v; want %+v", name, back, err, one)
		}
	}
	back, err := FromParams(q)
	want := m
	want.Not, want.Filter = nil, ""
	if err != nil || !reflect.DeepEqual(back, want) {
		t.Errorf("round trip: %+v, %v", back, err)
	}
}

func TestFromParams(t *testing.T) {
	q, _ := url.ParseQuery("kind=component,api&kind=system&type=web-*&label=env=prod*&label=tier=*&owner=me,dev&relation=hasMember:me,user:a&relation=dependsOn:resource:db&field=spec.region=eu-*&problems=none&group-depth=1&q=ignored")
	m, err := FromParams(q)
	if err != nil {
		t.Fatal(err)
	}
	want := Match{Kinds: []string{"component", "api", "system"}, Types: []string{"web-*"}, Labels: map[string]string{"env": "prod*", "tier": "*"},
		Owners: []string{"me", "dev"}, Fields: map[string]string{"spec.region": "eu-*"}, Problems: "none", GroupDepth: 1,
		Relations: []RelationMatch{{"hasMember", []string{"me", "user:a"}}, {"dependsOn", []string{"resource:db"}}}}
	if !reflect.DeepEqual(m, want) {
		t.Errorf("%+v", m)
	}
	for _, bad := range []string{"label=novalue", "label=a=1&label=a=2", "relation=hasMember", "relation=:me", "relation=x:", "group-depth=x", "field==x"} {
		q, _ := url.ParseQuery(bad)
		if _, err := FromParams(q); err == nil {
			t.Errorf("%s: no error", bad)
		}
	}
}
