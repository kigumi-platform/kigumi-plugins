package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"regexp"
	"slices"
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
	Kinds      []string               `yaml:"x-kigumi-allowed-kinds"`
	Ref        string                 `yaml:"$ref"`
}

func (n *schemaNode) fields(at string) (out []string) {
	for k, v := range n.Properties {
		out = append(out, at+"."+k)
		if v.Ref == "" { // the selector has its own docs
			out = append(out, v.fields(at+"."+k)...)
		}
	}
	return out
}

func readFile(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// The schema the catalog checks states the limits the code has, and the
// README has a row for each of its fields.
func TestSchemaMatchesCode(t *testing.T) {
	var s schemaNode
	if err := yaml.Unmarshal([]byte(readFile(t, "schemas/riskacceptance.yml")), &s); err != nil {
		t.Fatal(err)
	}
	p, to := s.Properties, s.Properties["appliesTo"].Properties
	list := func(l []string) string { return strings.Join(l, ",") }
	for name, v := range map[string]struct{ got, want any }{
		"problem":   {p["problem"].Pattern, problemRE.String()},
		"package":   {p["packages"].Items.Pattern, packageRE.String()},
		"packages":  {p["packages"].MaxItems, maxAccepted},
		"file":      {p["files"].Items.Pattern, fileRE.String()},
		"files":     {p["files"].MaxItems, maxAccepted},
		"entities":  {to["entities"].MaxItems, maxAccepted},
		"kinds":     {list(to["entities"].Kinds), list(acceptKinds)},
		"selected":  {list(to["match"].Properties["kinds"].Items.Enum), list(acceptKinds)},
		"decisions": {list(p["decision"].Enum), list(decisions)},
		"reason":    {p["reason"].MaxLength, maxReason},
		"link":      {p["link"].MaxLength, maxLink},
		"required":  {list(s.Required), "owner,problem,appliesTo,decision,reason"},
	} {
		if v.got != v.want {
			t.Errorf("%s: schema %v, code %v", name, v.got, v.want)
		}
	}
	_, section, _ := strings.Cut(readFile(t, "README.md"), "\n### RiskAcceptance\n")
	section, _, _ = strings.Cut(section, "\n### ")
	var got []string
	for _, m := range regexp.MustCompile("(?m)^\\| `(spec[^`]*)` \\|").FindAllStringSubmatch(section, -1) {
		got = append(got, m[1])
	}
	slices.Sort(got)
	if want := slices.Sorted(slices.Values(s.fields("spec"))); !slices.Equal(got, want) {
		t.Errorf("README rows %v\nschema fields %v", got, want)
	}
}

// Every example, the README's too, is taken by the catalog's schema and by
// the plugin.
func TestExamples(t *testing.T) {
	k, err := catalogspec.ParseKind([]byte(readFile(t, "schemas/riskacceptance.yml")))
	if err != nil {
		t.Fatal(err)
	}
	set, err := catalogspec.NewKindSet(k)
	if err != nil {
		t.Fatal(err)
	}
	schema, err := set.Compile()
	if err != nil {
		t.Fatal(err)
	}
	c, err := parseConfig([]byte(`{"globalNamespaces": ["kigumi-system"]}`))
	if err != nil {
		t.Fatal(err)
	}
	today, _ := parseDay("2027-02-01")
	var docs [][]byte
	for _, m := range regexp.MustCompile("(?s)```yaml\n(apiVersion: security.*?)```").FindAllStringSubmatch(readFile(t, "README.md"), -1) {
		docs = append(docs, []byte(m[1]))
	}
	for name, of := range map[string]struct {
		text string
		n    int
	}{"examples": {readFile(t, "examples/riskacceptance.yaml"), 3}, "README.md": {string(bytes.Join(docs, []byte("---\n"))), 2}} {
		dec, n := yaml.NewDecoder(strings.NewReader(of.text)), 0
		for ; ; n++ {
			var doc map[string]any
			if err := dec.Decode(&doc); errors.Is(err, io.EOF) {
				break
			} else if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			if p := schema.Validate(doc); len(p) > 0 {
				t.Errorf("%s: %v: %v", name, doc["metadata"], p)
			}
			raw, _ := json.Marshal(doc)
			e, err := readEntity(raw)
			if err != nil {
				t.Fatal(err)
			}
			if _, fs := readAcceptance(e, c, today); len(fs) > 0 {
				t.Errorf("%s: %s: %+v", name, e.ref(), fs)
			}
		}
		if n != of.n {
			t.Errorf("%s has %d, want %d", name, n, of.n)
		}
	}
}
