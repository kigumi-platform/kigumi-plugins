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
