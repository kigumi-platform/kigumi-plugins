package workflowfields

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"reflect"
	"regexp"
	"strings"
	"testing"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/entitytemplate"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/picker"
)

func specOf(t *testing.T, fields string) map[string]any {
	t.Helper()
	var spec map[string]any
	if err := json.Unmarshal([]byte(`{"fields":`+fields+`}`), &spec); err != nil {
		t.Fatal(err)
	}
	return spec
}

func TestParsePickers(t *testing.T) {
	spec := specOf(t, `{
		"REGION": {"picker": {"source": "picker-static/regions", "params": {"cloud": "{spec.cloud}", "tier": ["a", "b"]}, "depends": ["ENV"]}, "multiple": true},
		"WINDOW": {"picker": {"name": "maintenance-window"}},
		"SERVICE": {"entity": {"kinds": ["component"]}}
	}`)
	ps, err := ParsePickers(spec)
	if err != nil {
		t.Fatal(err)
	}
	r, w := ps["REGION"], ps["WINDOW"]
	if len(ps) != 2 || r.Source != "picker-static/regions" || !r.Multiple || r.MaxItems != DefaultMaxItems || len(r.Params["tier"]) != 2 || !reflect.DeepEqual(r.Depends, []string{"ENV"}) {
		t.Errorf("REGION = %+v", r)
	}
	if w.Named != "maintenance-window" || w.MaxItems != 1 || w.Multiple {
		t.Errorf("WINDOW = %+v", w)
	}
	// Parse reads the entity fields only.
	es, err := Parse(spec)
	if err != nil || len(es) != 1 || es["SERVICE"].Name != "SERVICE" {
		t.Errorf("entity fields %v, %v", es, err)
	}
}

func TestParsePickersRefuses(t *testing.T) {
	for fields, want := range map[string]string{
		`{"A": {"picker": {}}}`:                                                   "spec.fields.A.picker: name or source",
		`{"A": {"picker": {"name": "x", "source": "a/b"}}}`:                       "spec.fields.A.picker: name or source",
		`{"A": {"picker": {"name": "X"}}}`:                                        "spec.fields.A.picker.name:",
		`{"A": {"picker": {"name": "x", "params": {"a": "b"}}}}`:                  "spec.fields.A.picker.params: a named picker",
		`{"A": {"picker": {"source": "regions"}}}`:                                "spec.fields.A.picker.source:",
		`{"A": {"picker": {"source": "a/b", "params": {"q": "x"}}}}`:              "spec.fields.A.picker.params.q: q is the caller's",
		`{"A": {"picker": {"source": "a/b", "params": {"values": "x"}}}}`:         "spec.fields.A.picker.params.values:",
		`{"A": {"picker": {"source": "a/b", "params": {"Cloud": "x"}}}}`:          "spec.fields.A.picker.params.Cloud: not a parameter name",
		`{"A": {"picker": {"source": "a/b", "params": {"c": 1}}}}`:                "spec.fields.A.picker.params.c: a string",
		`{"A": {"picker": {"source": "a/b", "params": {"c": []}}}}`:               "spec.fields.A.picker.params.c: 1 to 50",
		`{"A": {"picker": {"source": "a/b", "params": {"c": "{nope}"}}}}`:         "spec.fields.A.picker.params.c:",
		`{"A": {"picker": {"source": "a/b", "params": {"c": "{values.B}"}}}}`:     "spec.fields.A.picker.params.c:",
		`{"A": {"picker": {"source": "a/b", "depends": ["A"]}}}`:                  "depend on itself",
		`{"A": {"picker": {"source": "a/b", "depends": ["B", "B"]}}}`:             "B twice",
		`{"A": {"picker": {"source": "a/b", "depends": ["a b"]}}}`:                "not a field name",
		`{"A": {"picker": {"source": "a/b", "colour": "red"}}}`:                   "spec.fields.A.picker:",
		`{"A": {"picker": {"source": "a/b"}, "multiple": true, "maxItems": 51}}`:  "spec.fields.A.maxItems",
		`{"A": {"picker": {"source": "a/b"}, "entity": {"kinds": ["user"]}}}`:     "entity and picker together",
		`{"A": {"picker": {"source": "a/b"}, "requires": "workflows.field.use"}}`: "are for entity fields",
		`{"A": {"picker": {"source": "a/b"}, "where": {"owners": ["x"]}}}`:        "are for entity fields",
		`{"A": {"multiple": true}}`:                                               "spec.fields.A: entity or picker: required",
	} {
		spec := specOf(t, fields)
		_, err := ParsePickers(spec)
		if err == nil {
			_, err = Parse(spec)
		}
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q", fields, err, want)
		}
	}
}

func TestPickerValues(t *testing.T) {
	one := PickerField{MaxItems: 1}
	many := PickerField{Multiple: true, MaxItems: 2}
	for _, c := range []struct {
		f       PickerField
		in      any
		want    []string
		problem string
	}{
		{one, " eu-west-1 ", []string{"eu-west-1"}, ""},
		{one, "a,b", []string{"a,b"}, ""},
		{many, "a, b,,a", []string{"a", "b"}, ""},
		{many, "a,b,c", nil, "at most 2 values"},
		{one, 3, nil, "must be text"},
		{one, "", nil, ""},
		{one, strings.Repeat("x", picker.MaxValue+1), nil, "at most 512 characters"},
	} {
		got, problem := c.f.Values(c.in)
		if !reflect.DeepEqual(got, c.want) || !strings.Contains(problem, c.problem) || (c.problem == "") != (problem == "") {
			t.Errorf("%v: %v %q, want %v %q", c.in, got, problem, c.want, c.problem)
		}
	}
}

func TestPickerFill(t *testing.T) {
	ps, err := ParsePickers(specOf(t, `{"R": {"picker": {"source": "a/b", "params": {"cloud": "{spec.cloud}", "tier": ["x", "{labels.tier}"]}}}}`))
	if err != nil {
		t.Fatal(err)
	}
	f := ps["R"]
	target := &entitytemplate.Entity{Spec: map[string]any{"cloud": "aws"}}
	target.Metadata.Labels = map[string]string{"tier": "gold"}
	params, missing := f.Fill(target)
	if missing != "" || params.Get("cloud") != "aws" || params.Get("tier") != "x,gold" {
		t.Errorf("params %v, missing %q", params, missing)
	}
	if _, missing := f.Fill(nil); missing != "{spec.cloud}" {
		t.Errorf("no target: missing %q", missing)
	}
}

type fakeLookup struct {
	named  map[string]picker.Named
	known  map[string]string // value -> disabled ("" for pickable); others missing
	err    error
	asked  []url.Values
	source []string
	who    []string
}

func (f *fakeLookup) Named(ctx context.Context, identity string) (map[string]picker.Named, error) {
	return f.named, nil
}

func (f *fakeLookup) Lookup(ctx context.Context, identity, source string, params url.Values, values []string) ([]picker.LookupItem, error) {
	f.asked, f.source, f.who = append(f.asked, params), append(f.source, source), append(f.who, identity)
	if f.err != nil {
		return nil, f.err
	}
	var out []picker.LookupItem
	for _, v := range values {
		d, ok := f.known[v]
		if !ok {
			out = append(out, picker.Missing(v))
			continue
		}
		out = append(out, picker.Found(picker.Suggestion{Value: v, Label: v, Disabled: d}))
	}
	return out, nil
}

func TestResolvePickers(t *testing.T) {
	ps, err := ParsePickers(specOf(t, `{
		"REGION": {"picker": {"source": "regions/regions", "params": {"cloud": "{spec.cloud}"}, "depends": ["ENV"]}, "multiple": true},
		"WINDOW": {"picker": {"name": "window"}},
		"GONE":   {"picker": {"name": "gone"}}
	}`))
	if err != nil {
		t.Fatal(err)
	}
	l := &fakeLookup{
		named: map[string]picker.Named{"window": {Name: "window", Source: "cal/windows", Params: map[string][]string{"team": {"a", "b"}}}},
		known: map[string]string{"eu-west-1": "", "us-east-1": "", "sun": "", "cn-north-1": "Not offered here"},
	}
	target := &entitytemplate.Entity{Spec: map[string]any{"cloud": "aws"}}
	ctx := context.Background()

	got, problems, err := ResolvePickers(ctx, ps, map[string]any{"REGION": "eu-west-1, us-east-1", "WINDOW": "sun", "ENV": "prod"}, l, "tok-alice", target)
	if err != nil || len(problems) != 0 || got["REGION"] != "eu-west-1,us-east-1" || got["WINDOW"] != "sun" {
		t.Fatalf("got %v, problems %v, err %v", got, problems, err)
	}
	if l.source[0] != "regions/regions" || l.asked[0].Get("cloud") != "aws" || l.asked[0].Get("values") != "ENV=prod" || l.who[0] != "tok-alice" {
		t.Errorf("REGION asked %s %v as %s", l.source[0], l.asked[0], l.who[0])
	}
	if l.source[1] != "cal/windows" || l.asked[1].Get("team") != "a,b" {
		t.Errorf("WINDOW asked %s %v", l.source[1], l.asked[1])
	}

	_, problems, err = ResolvePickers(ctx, ps, map[string]any{"REGION": "eu-west-1,mars-1", "WINDOW": "sun", "GONE": "x"}, l, "tok", target)
	if err != nil || !strings.Contains(problems["REGION"], `"mars-1" isn't a value you can pick`) || !strings.Contains(problems["GONE"], "isn't available") || problems["WINDOW"] != "" {
		t.Errorf("problems %v, err %v", problems, err)
	}
	_, problems, _ = ResolvePickers(ctx, ps, map[string]any{"REGION": "cn-north-1"}, l, "tok", target)
	if problems["REGION"] != `"cn-north-1" can't be picked: Not offered here` {
		t.Errorf("disabled: %v", problems)
	}
	// No entity to fill the parameters from: the field takes nothing.
	_, problems, _ = ResolvePickers(ctx, ps, map[string]any{"REGION": "eu-west-1"}, l, "tok", nil)
	if !strings.Contains(problems["REGION"], "{spec.cloud}") {
		t.Errorf("no target: %v", problems)
	}
	// Left out or empty: nothing to check, nothing asked.
	n := len(l.asked)
	if got, problems, err := ResolvePickers(ctx, ps, map[string]any{"REGION": ""}, l, "tok", target); err != nil || len(got)+len(problems) != 0 || len(l.asked) != n {
		t.Errorf("empty: %v %v %v", got, problems, err)
	}
	// A picker that cannot answer refuses the run; one without lookup too.
	for _, e := range []error{errors.New("timeout"), picker.ErrNoLookup} {
		l.err = e
		if _, _, err := ResolvePickers(ctx, ps, map[string]any{"REGION": "eu-west-1"}, l, "tok", target); err == nil {
			t.Errorf("%v: no error", e)
		}
	}
	l.err = picker.ErrNotFound
	if _, problems, err := ResolvePickers(ctx, ps, map[string]any{"REGION": "eu-west-1"}, l, "tok", target); err != nil || !strings.Contains(problems["REGION"], "isn't available") {
		t.Errorf("not found: %v %v", problems, err)
	}
}

// The parameters a Workflow may not name are those the form's picker element
// keeps for itself: ui-shell's picker.js lists them.
func TestElementAttrsMatchPickerJS(t *testing.T) {
	src, err := os.ReadFile("../../../ui-shell/web/picker.js")
	if err != nil {
		t.Fatal(err)
	}
	var want []string
	for _, name := range []string{"SOURCE_ATTRS", "GLOBAL_ATTRS"} {
		m := regexp.MustCompile(`(?s)const ` + name + ` = \[(.*?)\];`).FindSubmatch(src)
		if m == nil {
			t.Fatalf("picker.js has no %s", name)
		}
		for _, q := range regexp.MustCompile(`"([^"]+)"`).FindAllSubmatch(m[1], -1) {
			want = append(want, string(q[1]))
		}
	}
	if !reflect.DeepEqual(want, elementAttrs) {
		t.Errorf("elementAttrs = %q, picker.js has %q", elementAttrs, want)
	}
}
