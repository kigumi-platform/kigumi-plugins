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
	Enum       []string               `yaml:"enum"`
	Items      *schemaNode            `yaml:"items"`
}

func readSchema(t *testing.T) *schemaNode {
	t.Helper()
	raw, err := os.ReadFile("schemas/validationrule.yml")
	if err != nil {
		t.Fatal(err)
	}
	var s schemaNode
	if err := yaml.Unmarshal(raw, &s); err != nil {
		t.Fatal(err)
	}
	return &s
}

// The schema the catalog checks states the limits readRule enforces, so an
// author sees them in review, from the same numbers.
func TestSchemaMatchesCode(t *testing.T) {
	s := readSchema(t)
	p := s.Properties
	for name, c := range map[string]struct{ got, want any }{
		"match.kinds pattern":  {p["match"].Properties["kinds"].Items.Pattern, kindRefRE.String()},
		"match.kinds maxItems": {p["match"].Properties["kinds"].MaxItems, maxKinds},
		"field pattern":        {p["field"].Pattern, fieldRE.String()},
		"expression maxLength": {p["expression"].MaxLength, maxExpression},
		"message maxLength":    {p["message"].MaxLength, maxMessage},
		"severity":             {strings.Join(p["severity"].Enum, ","), "error,warning"},
		"required":             {strings.Join(s.Required, ","), "owner,match,expression,message"},
		"match required":       {strings.Join(p["match"].Required, ","), "kinds"},
	} {
		if c.got != c.want {
			t.Errorf("%s: schema %v, code %v", name, c.got, c.want)
		}
	}
}

// The README's ValidationRule table has a row for each field of the schema,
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
	_, section, _ := strings.Cut(string(b), "\n## ValidationRule\n")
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

// The README's examples are rules that work: the quick start's checks what
// it says, and each expression compiles.
func TestReadmeExamples(t *testing.T) {
	b, err := os.ReadFile("README.md")
	if err != nil {
		t.Fatal(err)
	}
	doc := string(b)
	i := strings.Index(doc, "kind: ValidationRule\n")
	start := strings.LastIndex(doc[:i], "```yaml\n") + len("```yaml\n")
	end := i + strings.Index(doc[i:], "```")
	var e map[string]any
	if err := yaml.Unmarshal([]byte(doc[start:end]), &e); err != nil {
		t.Fatal(err)
	}
	e["metadata"].(map[string]any)["labels"] = map[string]any{}
	h := newHarness(t)
	h.cat.set(e)
	got := h.validate("load", e, comp("default", "c", "service", ""), comp("default", "d", "service", "environment:default/prod"), comp("default", "l", "library", ""))
	if len(got) != 1 || got["component:default/c"] == nil {
		t.Errorf("quick start rule: %v", got)
	}
	_, cel, _ := strings.Cut(doc, "```cel\n")
	cel, _, _ = strings.Cut(cel, "```")
	n := 0
	for line := range strings.Lines(cel) {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "//") {
			continue
		}
		n++
		if _, _, err := compile(line); err != nil {
			t.Errorf("%s: %v", line, err)
		}
	}
	if n != 3 {
		t.Errorf("%d expressions", n)
	}
}

// The schema takes every rule the README and examples show, which the
// plugin applies, and refuses what readRule refuses.
func TestSchemaTakesWhatApplies(t *testing.T) {
	b, err := os.ReadFile("schemas/validationrule.yml")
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
	ex, err := os.ReadFile("examples/rules.yaml")
	if err != nil {
		t.Fatal(err)
	}
	dec := yaml.NewDecoder(bytes.NewReader(ex))
	n := 0
	for {
		var doc map[string]any
		if err := dec.Decode(&doc); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			t.Fatal(err)
		}
		n++
		if p := s.Validate(doc); len(p) > 0 {
			t.Errorf("%v: %v", doc["metadata"], p)
		}
		raw, _ := json.Marshal(doc)
		e, err := readEntity(raw)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := readRule(e); err != nil {
			t.Errorf("%v: %v", doc["metadata"], err)
		}
	}
	if n != 3 {
		t.Errorf("%d examples", n)
	}
	for name, spec := range map[string]map[string]any{
		"kind not a kind ref": {"owner": "admins", "match": map[string]any{"kinds": []any{"Component"}}, "expression": "true", "message": "x"},
		"no kinds":            {"owner": "admins", "match": map[string]any{"kinds": []any{}}, "expression": "true", "message": "x"},
		"bad severity":        {"owner": "admins", "match": map[string]any{"kinds": []any{"component"}}, "expression": "true", "message": "x", "severity": "fatal"},
		"bad field":           {"owner": "admins", "match": map[string]any{"kinds": []any{"component"}}, "expression": "true", "message": "x", "field": "spec environment"},
		"no owner":            {"match": map[string]any{"kinds": []any{"component"}}, "expression": "true", "message": "x"},
		"unknown match key":   {"owner": "admins", "match": map[string]any{"kinds": []any{"component"}, "nmes": []any{"x"}}, "expression": "true", "message": "x"},
		"unknown spec key":    {"owner": "admins", "match": map[string]any{"kinds": []any{"component"}}, "expression": "true", "message": "x", "severty": "warning"},
	} {
		doc := map[string]any{"apiVersion": "validation.kigumi/v1", "kind": "ValidationRule", "metadata": map[string]any{"name": "r"}, "spec": spec}
		raw, _ := json.Marshal(doc)
		e, _ := readEntity(raw)
		_, ruleErr := readRule(e)
		if p := s.Validate(doc); len(p) == 0 || ruleErr == nil {
			t.Errorf("%s: schema %v, readRule %v", name, p, ruleErr)
		}
	}
}
