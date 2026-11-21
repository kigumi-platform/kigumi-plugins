package workflowfields

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/entitymatch"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/entitytemplate"
)

func parseErr(t *testing.T, fields string) error {
	t.Helper()
	var spec map[string]any
	if err := json.Unmarshal([]byte(`{"fields":`+fields+`}`), &spec); err != nil {
		t.Fatal(err)
	}
	_, err := Parse(spec)
	return err
}

func target(t *testing.T, doc string) *entitytemplate.Entity {
	t.Helper()
	e := new(entitytemplate.Entity)
	if err := json.Unmarshal([]byte(doc), e); err != nil {
		t.Fatal(err)
	}
	return e
}

const svcTarget = `{"apiVersion":"kigumi/v1","kind":"System","metadata":{"name":"shop","namespace":"retail"},"spec":{"owner":"group:default/dev","region":"eu"}}`

// A where that is fine parses, and one that is not says what is wrong.
func TestParseWhere(t *testing.T) {
	good := `{"SVC":{"entity":{"kinds":["component"],"types":["service"]},"where":{"owners":["{values.TEAM}"],"systems":["system:{namespace}/{name}"],
	  "labels":{"env":"{values.ENV}"},"relations":[{"type":"dependsOn","targets":["{values.DB}"]}],"fields":{"spec.region":"{spec.region}"}}},
	  "TEAM":{"entity":{"kinds":["group"]}},"DB":{"entity":{"kinds":["resource"]},"multiple":true},"ENV":{"entity":{"kinds":["environment"]}}}`
	fs := mustParse(t, good)
	if got := strings.Join(fs["SVC"].DependsOn(), " "); got != "DB ENV TEAM" {
		t.Errorf("depends on %q", got)
	}
	if fs["TEAM"].Where != nil || fs["TEAM"].DependsOn() != nil {
		t.Errorf("a field without where: %+v", fs["TEAM"])
	}
	// TargetFields are what a run for no entity waits for, whatever the
	// form gives.
	if got := strings.Join(fs["SVC"].TargetFields(), " "); got != "name namespace spec.region" {
		t.Errorf("target fields %q", got)
	}
	all := map[string]string{"TEAM": "group:default/dev", "ENV": "environment:default/prod", "DB": "resource:default/db"}
	for name, f := range fs {
		_, waiting, _ := f.Selector(nil, all, nil)
		if slices.Contains(waiting, Target) != (len(f.TargetFields()) > 0) {
			t.Errorf("%s waits on %q, but reads %q of the target", name, waiting, f.TargetFields())
		}
	}
	// relations may be in both, and are added.
	mustParse(t, `{"A":{"entity":{"kinds":["group"],"relations":[{"type":"hasMember","targets":["me"]}]},"where":{"relations":[{"type":"childOf","targets":["{values.B}"]}]}},"B":{"entity":{"kinds":["group"]}}}`)
	// me and my-groups stay allowed, and a value of a field that is not an entity field is fine.
	mustParse(t, `{"A":{"entity":{"kinds":["group"]},"where":{"owners":["my-groups","{values.PLAIN}"]}}}`)

	for bad, want := range map[string]string{
		`{"A":{"entity":{"kinds":["user"]},"where":{"kinds":["group"]}}}`:                                        "where.kinds: not allowed",
		`{"A":{"entity":{"kinds":["user"]},"where":{"tiers":["production"]}}}`:                                   "where.tiers: not allowed",
		`{"A":{"entity":{"kinds":["user"]},"where":{"problems":"none"}}}`:                                        "where.problems: not allowed",
		`{"A":{"entity":{"kinds":["user"]},"where":{"groupDepth":1}}}`:                                           "where.groupDepth: not allowed",
		`{"A":{"entity":{"kinds":["user"]},"where":{"not":[{}]}}}`:                                               "where.not: not allowed",
		`{"A":{"entity":{"kinds":["user"]},"where":{"filter":"true"}}}`:                                          "where.filter: not allowed",
		`{"A":{"entity":{"kinds":["user"]},"where":{"colour":["red"]}}}`:                                         "where.colour: not a field",
		`{"A":{"entity":{"kinds":["user"],"owners":["me"]},"where":{"owners":["{name}"]}}}`:                      "where.owners: entity has owners too",
		`{"A":{"entity":{"kinds":["user"],"labels":{"a":"b"}},"where":{"labels":{"c":"{name}"}}}}`:               "where.labels: entity has labels too",
		`{"A":{"entity":{"kinds":["user"]},"where":{"owners":["{nmae}"]}}}`:                                      "unknown field {nmae}",
		`{"A":{"entity":{"kinds":["user"]},"where":{"owners":["{name"]}}}`:                                       "'{' without '}'",
		`{"A":{"entity":{"kinds":["user"]},"where":{"owners":[""]}}}`:                                            "empty",
		`{"A":{"entity":{"kinds":["user"]},"where":{"names":["` + strings.Repeat("a", 1001) + `"]}}}`:            "longer than",
		`{"A":{"entity":{"kinds":["user"]},"where":{"owners":"{name}"}}}`:                                        "where.owners:",
		`{"A":{"entity":{"kinds":["user"]},"where":{"owners":["a b"]}}}`:                                         "owners[0]",
		`{"A":{"entity":{"kinds":["user"]},"where":{"relations":[{"type":"dependsOn","targets":[]}]}}}`:          "type and targets are required",
		`{"A":{"entity":{"kinds":["user"]},"where":{"relations":[{"type":"depends on","targets":["{name}"]}]}}}`: "relations",
		`{"A":{"entity":{"kinds":["user"]},"where":{"owners":["{values.A}"]}}}`:                                  "A -> A",
		`{"A":{"entity":{"kinds":["user"]},"where":{"owners":["{values.B}"]}},"B":{"entity":{"kinds":["user"]},"where":{"owners":["{values.C}"]}},"C":{"entity":{"kinds":["user"]},"where":{"owners":["{values.A}"]}}}`: "A -> B -> C -> A",
	} {
		if err := parseErr(t, bad); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%.90s: %v, want %q", bad, err, want)
		}
	}
	// A plain field (not an entity field) naming itself is no circle.
	if err := parseErr(t, `{"A":{"entity":{"kinds":["user"]},"where":{"labels":{"x":"{values.OTHER}"}}}}`); err != nil {
		t.Errorf("a plain field: %v", err)
	}
}

// Selector fills the where in from the target and the values, the one way
// every caller does, and says what it waits on.
func TestSelector(t *testing.T) {
	fs := mustParse(t, `{
	  "SVC":{"entity":{"kinds":["component"],"types":["service"]},"where":{
	    "owners":["{values.TEAM}"],"namespaces":["{namespace}"],"systems":["system:{namespace}/{name}"],
	    "labels":{"tier":"{labels.tier}"},"relations":[{"type":"dependsOn","targets":["{values.DB}"]}]}},
	  "PLAIN":{"entity":{"kinds":["component"],"types":["service"]}}}`)
	svc := fs["SVC"]
	sys := target(t, svcTarget)
	sys.Metadata.Labels = map[string]string{"tier": "gold"}
	full := map[string]string{"TEAM": "group:default/dev", "DB": "resource:default/a, resource:default/b,,"}

	m, waiting, err := svc.Selector(sys, full, nil)
	if err != nil || len(waiting) > 0 {
		t.Fatal(waiting, err)
	}
	want := entitymatch.Match{
		Kinds: []string{"component"}, Types: []string{"service"},
		Owners: []string{"group:default/dev"}, Namespaces: []string{"retail"}, Systems: []string{"system:retail/shop"},
		Labels:    map[string]string{"tier": "gold"},
		Relations: []entitymatch.RelationMatch{{Type: "dependsOn", Targets: []string{"resource:default/a", "resource:default/b"}}},
	}
	if !reflect.DeepEqual(m, want) {
		t.Errorf("selector %+v, want %+v", m, want)
	}
	// What the entity selector said is not changed for the next call.
	if len(svc.Match.Owners) != 0 || len(svc.Match.Relations) != 0 {
		t.Errorf("the field's own selector changed: %+v", svc.Match)
	}

	for _, c := range []struct {
		name    string
		target  *entitytemplate.Entity
		values  map[string]string
		waiting []string
		err     string
	}{
		{"no target", nil, full, []string{Target}, ""},
		{"empty team", sys, map[string]string{"TEAM": "", "DB": "resource:default/a"}, []string{"TEAM"}, ""},
		{"no team", sys, map[string]string{"DB": "resource:default/a"}, []string{"TEAM"}, ""},
		{"no target, no team", nil, map[string]string{"DB": "resource:default/a"}, []string{Target, "TEAM"}, ""},
		{"target without the label", target(t, svcTarget), full, []string{Target + ".labels.tier"}, ""},
		{"nothing but commas", sys, map[string]string{"TEAM": " , ", "DB": "resource:default/a"}, nil, "filled in to nothing"},
		{"not a ref", sys, map[string]string{"TEAM": "a b", "DB": "resource:default/a"}, nil, "owners[0]"},
		{"relation target that is no ref", sys, map[string]string{"TEAM": "dev", "DB": "db"}, nil, "relations"},
	} {
		if c.name == "target without the label" {
			c.target.Metadata.Labels = nil
		}
		m, waiting, err := svc.Selector(c.target, c.values, nil)
		if !reflect.DeepEqual(waiting, c.waiting) || (c.err == "") != (err == nil) || err != nil && !strings.Contains(err.Error(), c.err) {
			t.Errorf("%s: waiting %v, err %v; want %v, %q", c.name, waiting, err, c.waiting, c.err)
		}
		if !reflect.DeepEqual(m, entitymatch.Match{}) {
			t.Errorf("%s: a selector for a field that takes nothing: %+v", c.name, m)
		}
	}
	// A field without where is its own selector, whatever it is given.
	if m, waiting, err := fs["PLAIN"].Selector(nil, nil, nil); err != nil || waiting != nil || !reflect.DeepEqual(m, fs["PLAIN"].Match) {
		t.Errorf("plain: %+v %v %v", m, waiting, err)
	}
	// A text with a comma in it is one item, unless it is nothing but the placeholder.
	text := mustParse(t, `{"A":{"entity":{"kinds":["component"]},"where":{"names":["a-{values.X}"]}}}`)["A"]
	if m, _, err := text.Selector(nil, map[string]string{"X": "b,c"}, nil); err != nil || !reflect.DeepEqual(m.Names, []string{"a-b,c"}) {
		t.Errorf("text: %+v %v", m.Names, err)
	}
	if !IsTarget(Target) || IsTarget("TEAM") {
		t.Error("IsTarget")
	}
}

func TestWaiting(t *testing.T) {
	for _, c := range []struct {
		in   []string
		want string
	}{
		{[]string{"TEAM"}, "depends on TEAM, which is empty"},
		{[]string{"A", "B"}, "depends on A and B, which is empty"},
		{[]string{Target}, "needs a target"},
		{[]string{Target + ".spec.system"}, "needs spec.system of the entity"},
		{[]string{"TEAM", Target}, "depends on TEAM, which is empty"},
		{[]string{"SERVICE.spec.env"}, "the entity in SERVICE has no spec.env"},
		{[]string{"TEAM", "SERVICE.spec.env"}, "depends on TEAM, which is empty"},
	} {
		if got := Waiting(c.in); !strings.HasPrefix(got, c.want) {
			t.Errorf("%v: %q, want %q", c.in, got, c.want)
		}
	}
}

// Fields resolve in the order they depend on each other, a field taking the
// full refs of the one it depends on, and the catalog is asked with the filled
// selector, the one Selector gives.
func TestResolveDependent(t *testing.T) {
	fs := mustParse(t, `{
	  "SVC":{"entity":{"kinds":["component"]},"where":{"owners":["{values.TEAM}"],"systems":["{spec.system}"]}},
	  "TEAM":{"entity":{"kinds":["group"]}}}`)
	if order, err := Order(fs); err != nil || !reflect.DeepEqual(order, []string{"TEAM", "SVC"}) {
		t.Fatalf("order %v %v", order, err)
	}
	cat := newCatalog(t)
	comp := func(name, owner, system string) string {
		return `{"apiVersion":"kigumi/v1","kind":"Component","metadata":{"name":"` + name + `"},"relations":[{"type":"ownedBy","targetRef":"` + owner + `"},{"type":"partOf","targetRef":"` + system + `"}]}`
	}
	cat.entities["component:default/pay"] = comp("pay", "group:default/ops", "system:default/shop")
	cat.entities["component:default/cart"] = comp("cart", "group:default/admins", "system:default/shop")
	cat.entities["component:default/blog"] = comp("blog", "group:default/ops", "system:default/blog")
	ctx := context.Background()
	shop := json.RawMessage(`{"apiVersion":"kigumi/v1","kind":"System","metadata":{"name":"shop"},"spec":{"system":"system:default/shop"}}`)
	run := func(values map[string]any, cx Context) (*Resolved, map[string]string) {
		t.Helper()
		got, problems, err := Resolve(ctx, fs, values, cat, nil, "alice", cx)
		if err != nil {
			t.Fatal(err)
		}
		return got, problems
	}

	got, problems := run(map[string]any{"TEAM": "ops", "SVC": "pay"}, Context{Target: shop})
	if len(problems) > 0 || got.Values["SVC"] != "component:default/pay" || got.Values["TEAM"] != "group:default/ops" {
		t.Fatalf("%v %v", got, problems)
	}
	// The catalog was asked with what Selector gives for the full refs of the team.
	var asked entitymatch.Match
	for _, q := range cat.queries {
		if len(q.Selector.Kinds) == 1 && q.Selector.Kinds[0] == "component" {
			asked = q.Selector
		}
	}
	sel, _, err := fs["SVC"].Selector(target(t, string(shop)), map[string]string{"TEAM": "group:default/ops"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	sel.Names, sel.Namespaces = []string{"pay"}, []string{"default"}
	if !reflect.DeepEqual(asked, sel) {
		t.Errorf("the catalog was asked %+v, want %+v", asked, sel)
	}

	// A component another team owns, or of another system, is not taken.
	for svc, why := range map[string]string{"cart": "not one this field takes", "blog": "not one this field takes"} {
		if _, problems := run(map[string]any{"TEAM": "ops", "SVC": svc}, Context{Target: shop}); !strings.Contains(problems["SVC"], why) {
			t.Errorf("%s: %v", svc, problems)
		}
	}
	// A value for a field that waits is refused, saying on what; an empty one is no problem.
	if _, problems := run(map[string]any{"SVC": "pay"}, Context{Target: shop}); problems["SVC"] != "depends on TEAM, which is empty" {
		t.Errorf("no team: %v", problems)
	}
	if _, problems := run(map[string]any{"TEAM": "ops", "SVC": "pay"}, Context{}); !strings.HasPrefix(problems["SVC"], "needs a target") {
		t.Errorf("no target: %v", problems)
	}
	if got, problems := run(map[string]any{"TEAM": "ops"}, Context{}); len(problems) > 0 || got.Values["SVC"] != "" {
		t.Errorf("empty SVC: %v %v", got, problems)
	}
	// The field it depends on is refused: that is said, and not a second thing about SVC.
	if _, problems := run(map[string]any{"TEAM": "nobody", "SVC": "pay"}, Context{Target: shop}); len(problems) != 1 || !strings.Contains(problems["TEAM"], "no entity") {
		t.Errorf("team refused: %v", problems)
	}
}

// A where may read a field of the entity another field holds, one hop:
// from the entity as the person sees it, never in full. The field depends
// on the one it reads, and waits while that is empty or its entity lacks
// the field.
func TestEntitiesOneHop(t *testing.T) {
	fs := mustParse(t, `{
	  "SERVICE":{"entity":{"kinds":["component"]}},
	  "ENV":{"entity":{"kinds":["environment"]},"where":{"names":["{entities.SERVICE.spec.env|lowercase}"]}}}`)
	if order, err := Order(fs); err != nil || !reflect.DeepEqual(order, []string{"SERVICE", "ENV"}) {
		t.Fatalf("order %v %v", order, err)
	}
	if got := fs["ENV"].DependsOn(); !reflect.DeepEqual(got, []string{"SERVICE"}) {
		t.Errorf("DependsOn = %v", got)
	}
	if got := fs["ENV"].Reads(); !reflect.DeepEqual(got, []string{"SERVICE"}) {
		t.Errorf("Reads = %v", got)
	}
	if got := fs["ENV"].TargetFields(); len(got) != 0 {
		t.Errorf("TargetFields = %v", got)
	}
	cat := newCatalog(t)
	cat.entities["component:default/pay"] = `{"apiVersion":"kigumi/v1","kind":"Component","metadata":{"name":"pay"},"spec":{"env":"prod"}}`
	cat.views = map[string]string{"component:default/pay": `{"apiVersion":"kigumi/v1","kind":"Component","metadata":{"name":"pay"},"spec":{"env":"PROD"}}`}
	// What the person may not see of it, the field reads as missing.
	cat.entities["component:default/shy"] = `{"apiVersion":"kigumi/v1","kind":"Component","metadata":{"name":"shy"},"spec":{"env":"staging"}}`
	cat.views["component:default/shy"] = `{"apiVersion":"kigumi/v1","kind":"Component","metadata":{"name":"shy"},"spec":{}}`
	ctx := context.Background()
	run := func(values map[string]any) (*Resolved, map[string]string) {
		t.Helper()
		got, problems, err := Resolve(ctx, fs, values, cat, nil, "alice", Context{})
		if err != nil {
			t.Fatal(err)
		}
		return got, problems
	}
	got, problems := run(map[string]any{"SERVICE": "pay", "ENV": "prod"})
	if len(problems) > 0 || got.Values["ENV"] != "environment:default/prod" {
		t.Fatalf("%v %v", got, problems)
	}
	if e := got.AsUser["SERVICE"]; e == nil || e.Spec["env"] != "PROD" {
		t.Errorf("AsUser = %+v, want the person's view", got.AsUser)
	}
	if _, problems := run(map[string]any{"SERVICE": "pay", "ENV": "staging"}); !strings.Contains(problems["ENV"], "not one this field takes") {
		t.Errorf("staging: %v", problems)
	}
	if _, problems := run(map[string]any{"SERVICE": "shy", "ENV": "staging"}); problems["ENV"] != "the entity in SERVICE has no spec.env" {
		t.Errorf("redacted: %v", problems)
	}
	if _, problems := run(map[string]any{"ENV": "prod"}); problems["ENV"] != "depends on SERVICE, which is empty" {
		t.Errorf("no service: %v", problems)
	}
	if _, problems := run(map[string]any{"SERVICE": "nothing", "ENV": "prod"}); len(problems) != 1 || problems["SERVICE"] == "" {
		t.Errorf("service refused: %v", problems)
	}

	// The picker reads the same entities, as the person, from the form's values.
	seen, err := fs["ENV"].ReadEntities(ctx, cat, "alice", fs, map[string]string{"SERVICE": "pay"})
	if err != nil || seen["SERVICE"] == nil || seen["SERVICE"].Spec["env"] != "PROD" {
		t.Fatalf("ReadEntities = %+v %v", seen, err)
	}
	if m, waiting, err := fs["ENV"].Selector(nil, nil, seen); err != nil || len(waiting) > 0 || !reflect.DeepEqual(m.Names, []string{"prod"}) {
		t.Errorf("Selector = %+v %v %v", m, waiting, err)
	}
	for name, values := range map[string]map[string]string{
		"empty": {"SERVICE": ""}, "unreadable": {"SERVICE": "nothing"}, "two": {"SERVICE": "pay,shy"},
	} {
		if seen, err := fs["ENV"].ReadEntities(ctx, cat, "alice", fs, values); err != nil || len(seen) != 0 {
			t.Errorf("%s: %+v %v", name, seen, err)
		}
	}
	if _, waiting, _ := fs["ENV"].Selector(nil, nil, nil); !reflect.DeepEqual(waiting, []string{"SERVICE"}) {
		t.Errorf("no entity read: waiting %v", waiting)
	}
	cat.down = errors.New("down")
	if _, err := fs["ENV"].ReadEntities(ctx, cat, "alice", fs, map[string]string{"SERVICE": "pay"}); err == nil {
		t.Error("a catalog that cannot answer is no error")
	}
}

// A where reads only a field that takes one entity it shows: not a field
// that is not there, a multiple one, one that discovers, or itself.
func TestEntitiesRefused(t *testing.T) {
	for want, fields := range map[string]string{
		"is not an entity field": `{"ENV":{"entity":{"kinds":["environment"]},"where":{"names":["{entities.NOPE.name}"]}}}`,
		"is multiple": `{"S":{"entity":{"kinds":["component"]},"multiple":true},
			"ENV":{"entity":{"kinds":["environment"]},"where":{"names":["{entities.S.name}"]}}}`,
		"discovers": `{"S":{"entity":{"kinds":["component"]},"discover":true},
			"ENV":{"entity":{"kinds":["environment"]},"where":{"names":["{entities.S.name}"]}}}`,
		"circle": `{"ENV":{"entity":{"kinds":["environment"]},"where":{"names":["{entities.ENV.name}"]}}}`,
		"unknown field": `{"S":{"entity":{"kinds":["component"]}},
			"ENV":{"entity":{"kinds":["environment"]},"where":{"names":["{entities.S.title}"]}}}`,
	} {
		if err := parseErr(t, fields); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", want, err)
		}
	}
}
