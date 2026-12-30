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

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/metrics"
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

func schemaFile(t *testing.T) []byte {
	t.Helper()
	b, err := os.ReadFile("schemas/softwaresupport.yml")
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// at is the schema of a path such as versions[].version.
func (n *schemaNode) at(t *testing.T, path string) *schemaNode {
	t.Helper()
	for _, p := range strings.Split(path, ".") {
		name, list := strings.CutSuffix(p, "[]")
		if n = n.Properties[name]; n != nil && list {
			n = n.Items
		}
		if n == nil {
			t.Fatalf("the schema has no %s", path)
		}
	}
	return n
}

func (n *schemaNode) fields(at string) (out []string) {
	for k, v := range n.Properties {
		p := at + "." + k
		out = append(out, p)
		if v.Items != nil && v.Items.Properties != nil {
			v, p = v.Items, p+"[]"
		}
		out = append(out, v.fields(p)...)
	}
	return out
}

func readme(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile("README.md")
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// The schema the catalog checks states the limits the code has, and the
// README has a row for each of its fields.
func TestSchemaMatchesCode(t *testing.T) {
	var s schemaNode
	if err := yaml.Unmarshal(schemaFile(t), &s); err != nil {
		t.Fatal(err)
	}
	for name, v := range map[string]struct{ got, want any }{
		"software":          {s.at(t, "software").Pattern, softwareRE.String()},
		"title":             {s.at(t, "title").MaxLength, maxTitle},
		"categories":        {strings.Join(s.at(t, "category").Enum, ","), strings.Join(categories, ",")},
		"packages":          {s.at(t, "match.packages").MaxItems, maxPatterns},
		"package":           {s.at(t, "match.packages[]").MaxLength, maxPattern},
		"images":            {s.at(t, "match.images").MaxItems, maxPatterns},
		"image":             {s.at(t, "match.images[]").MaxLength, maxPattern},
		"versions":          {s.at(t, "versions").MaxItems, maxVersions},
		"version":           {s.at(t, "versions[].version").Pattern, versionRE.String()},
		"replaced by":       {s.at(t, "versions[].replacedBy").Pattern, versionRE.String()},
		"version's reason":  {s.at(t, "versions[].reason").MaxLength, maxReason},
		"reason":            {s.at(t, "reason").MaxLength, maxReason},
		"required":          {strings.Join(s.Required, ","), "owner,software"},
		"version, required": {strings.Join(s.at(t, "versions[]").Required, ","), "version,supportedUntil,reason"},
	} {
		if v.got != v.want {
			t.Errorf("%s: schema %v, code %v", name, v.got, v.want)
		}
	}
	_, section, _ := strings.Cut(readme(t), "\n### SoftwareSupport\n")
	section, _, _ = strings.Cut(section, "\n## ")
	var got []string
	for _, m := range regexp.MustCompile("(?m)^\\| `(spec[^`]*)` \\|").FindAllStringSubmatch(section, -1) {
		got = append(got, m[1])
	}
	slices.Sort(got)
	if want := slices.Sorted(slices.Values(s.fields("spec"))); !slices.Equal(got, want) {
		t.Errorf("README rows %v\nschema fields %v", got, want)
	}
	if want := "`[" + strings.Join(defaultCounts, ", ") + "]`"; !strings.Contains(readme(t), "| `count.categories` | "+want+" |") {
		t.Errorf("README.md has another default than %s for count.categories", want)
	}
}

// Every example, the README's too, is taken by the catalog's schema and has
// no problem.
func TestExamples(t *testing.T) {
	k, err := catalogspec.ParseKind(schemaFile(t))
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
	check := func(name, text string, want int) {
		dec := yaml.NewDecoder(strings.NewReader(text))
		var es []*entity
		for {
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
			es = append(es, e)
		}
		if len(es) != want {
			t.Errorf("%s: %d entities, want %d", name, len(es), want)
		}
		rs := compile(es, &config{GlobalNamespaces: []string{"kigumi-system"}}, testDates(t))
		if len(rs.findings) > 0 || len(rs.inOrder) != want {
			t.Errorf("%s: %d apply, %+v", name, len(rs.inOrder), rs.findings)
		}
	}
	b, err := os.ReadFile("examples/softwaresupport.yaml")
	if err != nil {
		t.Fatal(err)
	}
	check("examples/softwaresupport.yaml", string(b), 4)
	var docs [][]byte
	for _, m := range regexp.MustCompile("(?s)```yaml\n(apiVersion: endoflife.*?)```").FindAllStringSubmatch(readme(t), -1) {
		docs = append(docs, []byte(m[1]))
	}
	check("README.md", string(bytes.Join(docs, []byte("---\n"))), 2)
}

func TestMetricsDocumented(t *testing.T) {
	h := newHarness(t)
	h.s.metrics.read(&rules{})
	missing, extra := metrics.Undocumented(h.s.metrics.reg, readme(t))
	if len(missing)+len(extra) > 0 {
		t.Errorf("README.md: no row for %v; a row but no metric for %v", missing, extra)
	}
}
