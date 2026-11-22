package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"regexp"
	"slices"
	"sort"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	catalogspec "kigumi.sadman.xyz/kigumi/spec/catalog"
)

type schemaNode struct {
	Required   []string               `yaml:"required"`
	Properties map[string]*schemaNode `yaml:"properties"`
	Pattern    string                 `yaml:"pattern"`
	MaxLength  int                    `yaml:"maxLength"`
	MaxItems   int                    `yaml:"maxItems"`
	Items      *schemaNode            `yaml:"items"`
}

func readSchema(t *testing.T) *schemaNode {
	t.Helper()
	raw, err := os.ReadFile("schemas/defaultrule.yml")
	if err != nil {
		t.Fatal(err)
	}
	var s schemaNode
	if err := yaml.Unmarshal(raw, &s); err != nil {
		t.Fatal(err)
	}
	return &s
}

func compileSchema(t *testing.T) *catalogspec.Schema {
	t.Helper()
	b, err := os.ReadFile("schemas/defaultrule.yml")
	if err != nil {
		t.Fatal(err)
	}
	k, err := catalogspec.ParseKind(b)
	if err != nil {
		t.Fatal(err)
	}
	set, err := catalogspec.NewKindSet(k)
	if err != nil {
		t.Fatal(err)
	}
	s, err := set.Compile()
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// The schema the catalog checks states the limits readRule enforces, so an
// author sees them in review, from the same numbers.
func TestSchemaMatchesCode(t *testing.T) {
	s := readSchema(t)
	p := s.Properties
	var meta []string
	for k := range p["set"].Properties["metadata"].Properties {
		meta = append(meta, k)
	}
	sort.Strings(meta)
	for name, c := range map[string]struct{ got, want any }{
		"match.kinds pattern":  {p["match"].Properties["kinds"].Items.Pattern, kindRefRE.String()},
		"match.kinds maxItems": {p["match"].Properties["kinds"].MaxItems, maxKinds},
		"when maxLength":       {p["when"].MaxLength, maxWhen},
		"required":             {strings.Join(s.Required, ","), "owner,match,set"},
		"match required":       {strings.Join(p["match"].Required, ","), "kinds"},
		"set roots":            {strings.Join(sortedKeys(p["set"].Properties), ","), "metadata,spec"},
		"set.metadata":         {strings.Join(meta, ","), "access,annotations,description,labels,links,tags,title"},
	} {
		if c.got != c.want {
			t.Errorf("%s: schema %v, code %v", name, c.got, c.want)
		}
	}
	// Every metadata field the schema takes is one readLeaf sets, and
	// readLeaf sets no other.
	for _, f := range meta {
		v := any("x")
		switch f {
		case "tags", "links":
			v = []any{"x"}
		case "labels", "annotations", "access":
			if msg := allowed([]string{"metadata", f, "k"}, "x"); msg != "" {
				t.Errorf("metadata.%s.k: %s", f, msg)
			}
			continue
		}
		if msg := allowed([]string{"metadata", f}, v); msg != "" {
			t.Errorf("metadata.%s: %s", f, msg)
		}
	}
	for _, f := range []string{"name", "namespace", "uid", "etag"} {
		if allowed([]string{"metadata", f}, "x") == "" {
			t.Errorf("metadata.%s is allowed", f)
		}
	}
}

func sortedKeys[V any](m map[string]V) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// The README's DefaultRule table has a row for each field of the schema,
// and none other.
func TestReadmeFields(t *testing.T) {
	s := readSchema(t)
	var want []string
	for k, v := range s.Properties {
		want = append(want, "spec."+k)
		for kk := range v.Properties {
			want = append(want, "spec."+k+"."+kk)
		}
	}
	b, err := os.ReadFile("README.md")
	if err != nil {
		t.Fatal(err)
	}
	_, section, _ := strings.Cut(string(b), "\n## DefaultRule\n")
	section, _, _ = strings.Cut(section, "\n## ")
	var got []string
	for _, m := range regexp.MustCompile("(?m)^\\| `([^`]+)` \\|").FindAllStringSubmatch(section, -1) {
		got = append(got, m[1])
	}
	sort.Strings(want)
	sort.Strings(got)
	if !slices.Equal(got, want) {
		t.Errorf("README rows %v\nschema fields %v", got, want)
	}
}

// readmeRules are the DefaultRules of the README's YAML blocks, in order.
func readmeRules(t *testing.T) []map[string]any {
	t.Helper()
	b, err := os.ReadFile("README.md")
	if err != nil {
		t.Fatal(err)
	}
	var out []map[string]any
	for _, block := range strings.Split(string(b), "```yaml\n")[1:] {
		block, _, _ = strings.Cut(block, "```")
		if !strings.Contains(block, "kind: DefaultRule\n") {
			continue
		}
		var e map[string]any
		if err := yaml.Unmarshal([]byte(block), &e); err != nil {
			t.Fatal(err)
		}
		out = append(out, e)
	}
	return out
}

// The README's examples are rules that do what it says they do, and each
// expression compiles.
func TestReadmeExamples(t *testing.T) {
	rules := readmeRules(t)
	if len(rules) != 2 {
		t.Fatalf("%d rules", len(rules))
	}
	h := newHarness(t)
	// The quick start: env from a <team>-<env> namespace, and the
	// lifecycle, where the namespace has a "-".
	a := h.defaults("load", rules[:1], comp("payments-prod", "receipts", "service"), comp("default", "lib", "library"))
	want := map[string][]string{"component:payments-prod/receipts": {
		`metadata.labels.env="prod" (kigumi-system/env-from-namespace)`,
		`spec.lifecycle="production" (kigumi-system/env-from-namespace)`,
	}}
	if got := a.fills(); !equalFills(got, want) || len(a.Problems) != 0 {
		t.Errorf("quick start: %v %v", got, a.Problems)
	}
	// Templates: the runbook from the system, which one without a system
	// does not get.
	api := comp("default", "payments-api", "service")
	api["spec"].(map[string]any)["system"] = "system:default/payments"
	a = h.defaults("load", rules[1:2], api, comp("default", "lonely", "service"), comp("default", "lib", "library"))
	want = map[string][]string{
		"component:default/payments-api": {
			`metadata.annotations.kigumi/runbook="https://runbooks.example.com/payments/payments-api" (kigumi-system/runbooks)`,
			`metadata.tags=["service"] (kigumi-system/runbooks)`,
			`metadata.title="Payments Api" (kigumi-system/runbooks)`,
			`spec.tier=2 (kigumi-system/runbooks)`,
		},
		"component:default/lonely": {
			`metadata.tags=["service"] (kigumi-system/runbooks)`,
			`metadata.title="Lonely" (kigumi-system/runbooks)`,
			`spec.tier=2 (kigumi-system/runbooks)`,
		},
	}
	if got := a.fills(); !equalFills(got, want) || len(a.Problems) != 0 {
		t.Errorf("templates: %v %v", got, a.Problems)
	}
	// What the README says does not parse does not.
	b, _ := os.ReadFile("README.md")
	if !strings.Contains(string(b), "`{namespace | afterlast:-}` does not parse") {
		t.Error("the README no longer says spaces around | do not parse")
	}
	bad := defaultRule("kigumi-system", "spaced", []any{"component"}, labels("env", "{namespace | afterlast:-}"), nil)
	if a := h.defaults("load", []map[string]any{bad}, comp("payments-prod", "x", "service")); len(a.problemsOf(rref("kigumi-system", "spaced"))) != 1 {
		t.Errorf("spaced: %v", a.Problems)
	}
	_, cel, _ := strings.Cut(string(b), "```cel\n")
	cel, _, _ = strings.Cut(cel, "```")
	n := 0
	for line := range strings.Lines(cel) {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "//") {
			continue
		}
		n++
		if _, err := compile(line); err != nil {
			t.Errorf("%s: %v", line, err)
		}
	}
	if n != 3 {
		t.Errorf("%d expressions", n)
	}
}

// The schema takes every rule the README and examples show, which the
// plugin applies, and refuses what readRule refuses or leaves out.
func TestSchemaTakesWhatApplies(t *testing.T) {
	s := compileSchema(t)
	ex, err := os.ReadFile("examples/rules.yaml")
	if err != nil {
		t.Fatal(err)
	}
	docs := readmeRules(t)
	dec := yaml.NewDecoder(bytes.NewReader(ex))
	for {
		var doc map[string]any
		if err := dec.Decode(&doc); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			t.Fatal(err)
		}
		docs = append(docs, doc)
	}
	if len(docs) != 5 {
		t.Errorf("%d examples", len(docs))
	}
	globals := []string{"kigumi-system"}
	for _, doc := range docs {
		if p := s.Validate(doc); len(p) > 0 {
			t.Errorf("%v: %v", doc["metadata"], p)
		}
		raw, _ := json.Marshal(doc)
		e, err := readEntity(raw)
		if err != nil {
			t.Fatal(err)
		}
		if r, ps := readRule(e, true, globals); r == nil || len(ps) > 0 {
			t.Errorf("%v: %v", doc["metadata"], ps)
		}
	}
	kinds := map[string]any{"kinds": []any{"component"}}
	for name, spec := range map[string]map[string]any{
		"kind not a kind ref": {"owner": "admins", "match": map[string]any{"kinds": []any{"Component"}}, "set": specSet("a", "b")},
		"no kinds":            {"owner": "admins", "match": map[string]any{"kinds": []any{}}, "set": specSet("a", "b")},
		"no owner":            {"match": kinds, "set": specSet("a", "b")},
		"no set":              {"owner": "admins", "match": kinds},
		"empty set":           {"owner": "admins", "match": kinds, "set": map[string]any{}},
		"long when":           {"owner": "admins", "match": kinds, "set": specSet("a", "b"), "when": strings.Repeat("x", maxWhen+1)},
		"unknown match key":   {"owner": "admins", "match": map[string]any{"kinds": []any{"component"}, "nmes": []any{"x"}}, "set": specSet("a", "b")},
		"unknown spec key":    {"owner": "admins", "match": kinds, "set": specSet("a", "b"), "sett": 1},
	} {
		doc := map[string]any{"apiVersion": "defaults.kigumi/v1", "kind": "DefaultRule", "metadata": map[string]any{"name": "r", "namespace": "kigumi-system"}, "spec": spec}
		raw, _ := json.Marshal(doc)
		e, err := readEntity(raw)
		if err != nil {
			t.Fatal(err)
		}
		r, _ := readRule(e, true, globals)
		if p := s.Validate(doc); len(p) == 0 || r != nil {
			t.Errorf("%s: schema %v, rule applied %v", name, p, r != nil)
		}
	}
	// A field readRule leaves out with an error, the schema refuses too.
	for name, set := range map[string]map[string]any{
		"kind":             {"kind": "X"},
		"metadata.name":    {"metadata": map[string]any{"name": "x"}},
		"metadata.uid":     {"metadata": map[string]any{"uid": "x"}},
		"label not string": {"metadata": map[string]any{"labels": map[string]any{"a": 1}}},
		"labels not a map": {"metadata": map[string]any{"labels": "x"}},
		"title not string": {"metadata": map[string]any{"title": 1}},
		"tags not strings": {"metadata": map[string]any{"tags": []any{1}}},
		"links not a list": {"metadata": map[string]any{"links": "x"}},
		"access not a map": {"metadata": map[string]any{"access": "x"}},
		"spec not a map":   {"spec": "x"},
		"empty spec":       {"spec": map[string]any{}},
		"empty labels":     {"metadata": map[string]any{"labels": map[string]any{}}},
	} {
		doc := map[string]any{"apiVersion": "defaults.kigumi/v1", "kind": "DefaultRule", "metadata": map[string]any{"name": "r", "namespace": "kigumi-system"},
			"spec": map[string]any{"owner": "admins", "match": kinds, "set": set}}
		raw, _ := json.Marshal(doc)
		e, _ := readEntity(raw)
		r, ps := readRule(e, true, globals)
		if p := s.Validate(doc); len(p) == 0 || len(ps) != 1 || ps[0].Severity != "error" || r != nil && len(r.set) != 0 {
			t.Errorf("%s: schema %v, readRule %v", name, p, ps)
		}
	}
}
