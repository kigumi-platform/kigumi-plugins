package entitytemplate

import (
	"encoding/json"
	"strings"
	"testing"
)

func entity(t *testing.T) *Entity {
	t.Helper()
	var e Entity
	err := json.Unmarshal([]byte(`{"apiVersion": "kigumi/v1", "kind": "Component", "metadata": {"name": "receipts",
		"labels": {"env": "prod"}, "annotations": {"kigumi/created-by": "user:alice"}},
		"spec": {"type": "service", "replicas": 3, "profile": {"email": "a@example.com"}}}`), &e)
	if err != nil {
		t.Fatal(err)
	}
	return &e
}

func TestExpand(t *testing.T) {
	e := entity(t)
	values := map[string]string{"region": "eu"}
	for _, c := range []struct {
		tmpl, want string
		ok         bool
	}{
		{"{name}", "receipts", true},
		{"{namespace}/{name}", "default/receipts", true},
		{"{kind}:{name}", "component:receipts", true},
		{"svc-{spec.type}", "svc-service", true},
		{"{spec.profile.email}", "a@example.com", true},
		{"{labels.env}", "prod", true},
		{"{annotations.kigumi/created-by}", "user:alice", true},
		{"{values.region}", "eu", true},
		{"plain", "plain", true},
		{"{labels.team}", "", false},
		{"{spec.replicas}", "", false}, // not a string
		{"{spec.profile}", "", false},
		{"{spec.type.x}", "", false},
		{"{values.zone}", "", false},
	} {
		tmpl, err := Parse(c.tmpl, Values)
		if err != nil {
			t.Errorf("%s: %v", c.tmpl, err)
			continue
		}
		if v, ok := tmpl.Expand(e, values); v != c.want || ok != c.ok {
			t.Errorf("%s: %q %v, want %q %v", c.tmpl, v, ok, c.want, c.ok)
		}
		if tmpl.String() != c.tmpl {
			t.Errorf("String: %q", tmpl.String())
		}
	}
	e.Metadata.Namespace = "payments"
	if v, _ := mustParse(t, "{namespace}").Expand(e, nil); v != "payments" {
		t.Errorf("namespace: %q", v)
	}
	e.Metadata.Name = ""
	if _, ok := mustParse(t, "x{name}").Expand(e, nil); ok {
		t.Errorf("an empty name expands")
	}
}

func mustParse(t *testing.T, s string) *Template {
	t.Helper()
	tmpl, err := Parse(s)
	if err != nil {
		t.Fatal(err)
	}
	return tmpl
}

func TestParseErrors(t *testing.T) {
	for _, c := range []struct{ tmpl, err string }{
		{"", "empty"},
		{strings.Repeat("a", maxTemplate+1), "longer than"},
		{"{name", "'{' without '}'"},
		{"name}", "'}' without '{'"},
		{"{nmae}", "unknown field {nmae}: want name, namespace, kind, spec.<path>, labels.<key> or annotations.<key>"},
		{"{values.x}", "unknown field {values.x}"}, // values only where offered
		{"{name.x}", "unknown field"},
		{"{spec}", "unknown field"},
		{"{labels.}", "unknown field"},
		{"{labels.-x}", "unknown field"},
		{"{spec.a b}", "unknown field"},
		{"{}", "unknown field {}"},
	} {
		_, err := Parse(c.tmpl)
		if err == nil || !strings.Contains(err.Error(), c.err) {
			t.Errorf("%.20s: %v, want %q", c.tmpl, err, c.err)
		}
	}
	if _, err := Parse("{nmae}", Values); err == nil || !strings.HasSuffix(err.Error(), "annotations.<key> or values.<field>") {
		t.Errorf("with values: %v", err)
	}
	if _, err := Parse(strings.Repeat("a", maxTemplate)); err != nil {
		t.Errorf("at the limit: %v", err)
	}
}

// Fields and Sole say what a template is made of, and a template filled with
// no entity has the form's values only.
func TestTemplateParts(t *testing.T) {
	tmpl, err := Parse("{values.TEAM}-{spec.system}-{values.TEAM}", Values)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(tmpl.Fields(), " "); got != "values.TEAM spec.system" {
		t.Errorf("Fields: %q", got)
	}
	if f, ok := tmpl.Sole(); ok {
		t.Errorf("Sole: %q for a template of three fields", f)
	}
	one, _ := Parse("{values.TEAM}", Values)
	if f, ok := one.Sole(); !ok || f != "values.TEAM" {
		t.Errorf("Sole: %q %v", f, ok)
	}
	text, _ := Parse("x{values.TEAM}", Values)
	if _, ok := text.Sole(); ok {
		t.Error("Sole: a template with text")
	}
	if v, ok := one.Expand(nil, map[string]string{"TEAM": "dev"}); !ok || v != "dev" {
		t.Errorf("no entity, a value: %q %v", v, ok)
	}
	if _, ok := mustParse(t, "{name}").Expand(nil, nil); ok {
		t.Error("no entity, a name: expanded")
	}
	v, ok := tmpl.ExpandWith(func(f string) string { return map[string]string{"values.TEAM": "a", "spec.system": "b"}[f] })
	if !ok || v != "a-b-a" {
		t.Errorf("ExpandWith: %q %v", v, ok)
	}
}

// A field followed by a part takes that part of the one entity ref it holds,
// and no value when it holds anything else; Fields and Sole see the field
// without its part, so what a template depends on stays the field.
func TestRefParts(t *testing.T) {
	values := map[string]string{
		"SERVICE": "component:default/receipts", "SHORT": "dev", "NS": "team-a/payments",
		"MANY": "group:default/a, group:default/b", "MAIL": "alice.smith@corp.com", "REPO": "org/sub/repo", "EMPTY": "", "BAD": "component:/x", "NOKIND": ":default/x",
	}
	e := entity(t)
	e.Spec["owner"] = "group:default/dev"
	for _, c := range []struct {
		tmpl, want string
		ok         bool
	}{
		{"{values.SERVICE|name}", "receipts", true},
		{"{values.SERVICE|namespace}", "default", true},
		{"{values.SERVICE|kind}", "component", true},
		{"{values.SHORT|name}", "dev", true},
		{"{values.SHORT|namespace}", "default", true},
		{"{values.SHORT|kind}", "", false},
		{"{values.NS|namespace}/{values.NS|name}", "team-a/payments", true},
		{"{values.MANY|name}", "", false},
		{"{values.EMPTY|name}", "", false},
		{"{values.BAD|name}", "", false},
		{"{values.NOKIND|name}", "", false},
		{"{spec.owner|name}", "dev", true},
		{"svc-{values.SERVICE|name}", "svc-receipts", true},
	} {
		tm, err := Parse(c.tmpl, Values)
		if err != nil {
			t.Errorf("%s: %v", c.tmpl, err)
			continue
		}
		if got, ok := tm.Expand(e, values); got != c.want || ok != c.ok {
			t.Errorf("%s = %q, %v; want %q, %v", c.tmpl, got, ok, c.want, c.ok)
		}
	}
	tm, _ := Parse("{values.SERVICE|name}-{values.SERVICE}", Values)
	if got := tm.Fields(); len(got) != 1 || got[0] != "values.SERVICE" {
		t.Errorf("Fields = %q, want [values.SERVICE]", got)
	}
	tm, _ = Parse("{values.SERVICE|name}", Values)
	if _, ok := tm.Sole(); ok {
		t.Error("a field with a part is the sole field, so a multiple field's refs would be split before the part is taken")
	}
	for _, bad := range []string{"{values.SERVICE|title}", "{name|}", "{values.SERVICE| name}"} {
		if _, err := Parse(bad, Values); err == nil {
			t.Errorf("%s parses", bad)
		}
	}
}

// Pipes change a value in turn, left to right; a pipe that answers ""
// leaves the template without a value.
func TestPipes(t *testing.T) {
	values := map[string]string{
		"SERVICE": "component:team-a/Payments-API", "TEXT": "  Payments API v2 ", "LONG": strings.Repeat("ab-", 30),
		"UNI": "über_Größe", "DASH": "--", "64": strings.Repeat("a", 64), "MANY": "group:default/a, group:default/b", "MAIL": "alice.smith@corp.com", "REPO": "org/sub/repo",
	}
	for _, c := range []struct {
		tmpl, want string
		ok         bool
	}{
		{"{values.TEXT|trim}", "Payments API v2", true},
		{"{values.TEXT|trim|lowercase}", "payments api v2", true},
		{"{values.TEXT|uppercase}", "  PAYMENTS API V2 ", true},
		{"{values.SERVICE|name|titlecase}", "Payments API", true},
		{"{values.UNI|titlecase}", "Über Größe", true},
		{"{values.TEXT|titlecase}", "Payments API V2", true},
		{"{values.SERVICE|name|snakecase}", "payments_api", true},
		{"{values.SERVICE|name|snakecase|uppercase}", "PAYMENTS_API", true},
		{"{values.TEXT|snakecase}", "payments_api_v2", true},
		{"{values.TEXT|slug}", "payments-api-v2", true},
		{"{values.UNI|slug}", "ber-gr-e", true},
		{"{values.LONG|slug}", strings.TrimSuffix(strings.Repeat("ab-", 21), "-"), true},
		{"{values.DASH|slug}", "", false},
		{"{values.64|slug}", strings.Repeat("a", 63), true},
		{"{values.SERVICE|name|first:3}", "Pay", true},
		{"{values.SERVICE|name|last:3}", "API", true},
		{"{values.SERVICE|name|first:100}", "Payments-API", true},
		{"{values.SERVICE|name|first:5|last:3}", "yme", true},
		{"{values.UNI|first:2}", "üb", true},
		{"{values.UNI|last:2}", "ße", true},
		{"{values.SERVICE|namespace|uppercase}-{values.SERVICE|name|slug}", "TEAM-A-payments-api", true},
		{"{values.SERVICE|name|kind}", "", false},
		{"{values.MANY|lowercase}", "group:default/a, group:default/b", true},
		{"{values.MANY|name|uppercase}", "", false},
		{"{values.MAIL|before:@}", "alice.smith", true},
		{"{values.MAIL|after:@}", "corp.com", true},
		{"{values.MAIL|after:.}", "smith@corp.com", true},
		{"{values.MAIL|before:.}", "alice", true},
		{"{values.MAIL|before:#}", "", false},
		{"{values.MAIL|after:#}", "", false},
		{"{values.MAIL|after:com}", "", false},
		{"{values.REPO|after:/}", "sub/repo", true},
		{"{values.REPO|after:/|after:/}", "repo", true},
		{"{values.REPO|afterlast:/}", "repo", true},
		{"{values.REPO|beforelast:/}", "org/sub", true},
		{"{values.REPO|beforelast:/|afterlast:/}", "sub", true},
		{"{values.MAIL|afterlast:.}", "com", true},
		{"{values.MAIL|beforelast:.}", "alice.smith@corp", true},
		{"{values.MAIL|afterlast:#}", "", false},
		{"{values.MAIL|beforelast:#}", "", false},
		{"{values.MAIL|beforelast:alice}", "", false},
		{"{values.REPO|afterlast:/s}", "ub/repo", true},
		{"{values.SERVICE|before::}", "component", true},
		{"{values.TEXT|trim|before: }", "Payments", true},
		{"{values.TEXT|after:API |uppercase}", "V2 ", true},
	} {
		tm, err := Parse(c.tmpl, Values)
		if err != nil {
			t.Errorf("%s: %v", c.tmpl, err)
			continue
		}
		if got, ok := tm.Expand(nil, values); got != c.want || ok != c.ok {
			t.Errorf("%s = %q, %v; want %q, %v", c.tmpl, got, ok, c.want, c.ok)
		}
	}
	if got, _ := Parse("{values.LONG|slug}", Values); len(must(got.Expand(nil, values))) > 63 {
		t.Error("a DNS label longer than 63")
	}
	for _, bad := range []string{
		"{name|first}", "{name|first:}", "{name|first:0}", "{name|first:1001}", "{name|first:-1}", "{name|first:+3}",
		"{name|first:03}", "{name|first:3:4}", "{name|last:x}", "{name|uppercase:3}", "{name|name:1}", "{name|lowercase|}",
		"{name|lower}", "{name|upper}", "{name|dnslabel}", "{name|title}", "{name|join}", "{name|split}",
		"{name|before}", "{name|after:}", "{name|afterlast}", "{name|beforelast:}", "{name|before:{}", "{name|after:" + strings.Repeat("é", 65) + "}",
	} {
		if _, err := Parse(bad, Values); err == nil {
			t.Errorf("%s parses", bad)
		}
	}
	if _, err := Parse("{name|first:1000}", Values); err != nil {
		t.Errorf("first:1000: %v", err)
	}
	if _, err := Parse("{name|after:"+strings.Repeat("é", 64)+"}", Values); err != nil {
		t.Errorf("after: 64 characters: %v", err)
	}
	if tm, _ := Parse("{values.TEXT|trim}", Values); tm == nil {
		t.Error("{values.TEXT|trim} does not parse")
	} else if _, ok := tm.Sole(); ok {
		t.Error("a field with a pipe is the sole field")
	}
}

func must(v string, _ bool) string { return v }

// A field of the group Entities reads a field of the entity an entity field
// holds, one hop, and only where the plugin offers the group; pipes follow.
func TestEntities(t *testing.T) {
	svc := &Entity{Kind: "Component", Spec: map[string]any{"system": "Payments Core", "owner": "group:default/dev"}}
	svc.Metadata.Name = "receipts"
	svc.Metadata.Labels = map[string]string{"team": "dev"}
	entities := map[string]*Entity{"SERVICE": svc}
	for _, c := range []struct {
		tmpl, want string
		ok         bool
	}{
		{"{entities.SERVICE.spec.system}", "Payments Core", true},
		{"{entities.SERVICE.spec.system|slug}", "payments-core", true},
		{"{entities.SERVICE.name}", "receipts", true},
		{"{entities.SERVICE.namespace}", "default", true},
		{"{entities.SERVICE.kind}", "component", true},
		{"{entities.SERVICE.labels.team}", "dev", true},
		{"{entities.SERVICE.spec.owner|name}", "dev", true},
		{"{entities.SERVICE.spec.missing}", "", false},
		{"{entities.OTHER.name}", "", false},
		{"{values.SERVICE}/{entities.SERVICE.name}", "component:default/receipts/receipts", true},
	} {
		tm, err := Parse(c.tmpl, Values, Entities)
		if err != nil {
			t.Errorf("%s: %v", c.tmpl, err)
			continue
		}
		got, ok := tm.ExpandRun(nil, map[string]string{"SERVICE": "component:default/receipts"}, entities)
		if got != c.want || ok != c.ok {
			t.Errorf("%s = %q, %v; want %q, %v", c.tmpl, got, ok, c.want, c.ok)
		}
		if got, ok := tm.Expand(nil, map[string]string{"SERVICE": "x"}); ok && strings.Contains(c.tmpl, "entities.") {
			t.Errorf("%s without entities = %q", c.tmpl, got)
		}
	}
	if _, err := Parse("{entities.SERVICE.name}", Values); err == nil {
		t.Error("entities parse where the plugin does not offer them")
	}
	for _, bad := range []string{
		"{entities.SERVICE}", "{entities.SERVICE.}", "{entities.SERVICE.spec}", "{entities.SERVICE.values.X}",
		"{entities.SERVICE.entities.TEAM.name}", "{entities.SERVICE.title}", "{entities.9X.name}", "{entities.SER_VICE.name}",
		"{entities..name}",
	} {
		if _, err := Parse(bad, Values, Entities); err == nil {
			t.Errorf("%s parses", bad)
		}
	}
	if name, of, ok := EntityField("entities.SERVICE.spec.a.b"); !ok || name != "SERVICE" || of != "spec.a.b" {
		t.Errorf("EntityField = %q %q %v", name, of, ok)
	}
	if _, _, ok := EntityField("values.SERVICE"); ok {
		t.Error("EntityField of a value")
	}
}
