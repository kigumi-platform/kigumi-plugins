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
	"kigumi.sadman.xyz/kigumi/spec"
	catalogspec "kigumi.sadman.xyz/kigumi/spec/catalog"
)

type schemaNode struct {
	Required   []string               `yaml:"required"`
	Properties map[string]*schemaNode `yaml:"properties"`
	Pattern    string                 `yaml:"pattern"`
	MaxLength  int                    `yaml:"maxLength"`
	MaxItems   int                    `yaml:"maxItems"`
	Maximum    int                    `yaml:"maximum"`
	Enum       []string               `yaml:"enum"`
	Items      *schemaNode            `yaml:"items"`
}

var kinds = map[string]string{"Scorecard": "scorecard", "RatingScale": "ratingscale", "ScorecardExemption": "scorecardexemption"}

func readSchema(t *testing.T, kind string) *schemaNode {
	t.Helper()
	b, err := os.ReadFile("schemas/" + kinds[kind] + ".yml")
	if err != nil {
		t.Fatal(err)
	}
	var s schemaNode
	if err := yaml.Unmarshal(b, &s); err != nil {
		t.Fatal(err)
	}
	return &s
}

// at is the schema of a path such as checks[].title.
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

// The schemas the catalog checks state the limits the code enforces, so an
// author sees them in review.
func TestSchemasMatchCode(t *testing.T) {
	c, s, x := readSchema(t, "Scorecard"), readSchema(t, "RatingScale"), readSchema(t, "ScorecardExemption")
	var doc struct {
		Components struct {
			Schemas map[string]*schemaNode
		}
	}
	b, err := spec.FS.ReadFile("capabilities/scorecard.v1/openapi.yml")
	if err != nil {
		t.Fatal(err)
	}
	if err := yaml.Unmarshal(b, &doc); err != nil {
		t.Fatal(err)
	}
	names := strings.Join(colors, ",")
	for name, v := range map[string]struct{ got, want any }{
		"match kinds":           {c.at(t, "match.kinds[]").Pattern, kindRefRE.String()},
		"match kinds count":     {c.at(t, "match.kinds").MaxItems, maxKinds},
		"exemption kinds":       {x.at(t, "match.kinds[]").Pattern, kindRefRE.String()},
		"exemption kinds count": {x.at(t, "match.kinds").MaxItems, maxKinds},
		"methods":               {strings.Join(c.at(t, "method").Enum, ","), byChecks + "," + byScore},
		"checks":                {c.at(t, "checks").MaxItems, maxChecks},
		"check id":              {c.at(t, "checks[].id").Pattern, idRE.String()},
		"check title":           {c.at(t, "checks[].title").MaxLength, maxTitle},
		"check message":         {c.at(t, "checks[].message").MaxLength, maxMessage},
		"check expression":      {c.at(t, "checks[].expression").MaxLength, maxExpression},
		"check when":            {c.at(t, "checks[].when").MaxLength, maxExpression},
		"check weight":          {c.at(t, "checks[].weight").Maximum, maxWeight},
		"goals":                 {c.at(t, "goals").MaxItems, maxGoals},
		"goal id":               {c.at(t, "goals[].id").Pattern, idRE.String()},
		"goal title":            {c.at(t, "goals[].title").MaxLength, maxTitle},
		"exempt checks":         {x.at(t, "checks").MaxItems, maxChecks},
		"exempt check id":       {x.at(t, "checks[]").Pattern, idRE.String()},
		"reason":                {x.at(t, "reason").MaxLength, maxReason},
		"levels":                {s.at(t, "levels").MaxItems, maxLevels},
		"level id":              {s.at(t, "levels[].id").Pattern, levelIDRE.String()},
		"level title":           {s.at(t, "levels[].title").MaxLength, maxLevelTitle},
		"unrated":               {s.at(t, "unrated").MaxLength, maxLevelTitle},
		"colors":                {strings.Join(s.at(t, "levels[].color").Enum, ","), names},
		"own levels":            {c.at(t, "scale.levels").MaxItems, maxLevels},
		"own level id":          {c.at(t, "scale.levels[].id").Pattern, levelIDRE.String()},
		"own level title":       {c.at(t, "scale.levels[].title").MaxLength, maxLevelTitle},
		"own colors":            {strings.Join(c.at(t, "scale.levels[].color").Enum, ","), names},
		"contract's colors":     {strings.Join(doc.Components.Schemas["Level"].at(t, "color").Enum, ","), names},
		"contract's checks":     {doc.Components.Schemas["Scorecard"].at(t, "checks").MaxItems, maxChecks},
		"contract's levels":     {doc.Components.Schemas["Scorecard"].at(t, "levels").MaxItems, maxLevels},
		"scorecard required":    {strings.Join(c.Required, ","), "owner,match,checks"},
		"scale required":        {strings.Join(s.Required, ","), "owner,levels"},
		"exemption required":    {strings.Join(x.Required, ","), "owner,scorecard,checks,match,reason,expires"},
	} {
		if v.got != v.want {
			t.Errorf("%s: schema %v, code %v", name, v.got, v.want)
		}
	}
	presetsInSchema := slices.Sorted(slices.Values(c.at(t, "scale.preset").Enum))
	if strings.Join(presetsInSchema, ", ") != presetNames() {
		t.Errorf("presets: schema %v, code %s", presetsInSchema, presetNames())
	}
}

func readme(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile("README.md")
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// fields are the paths of n's fields, without a selector's own but kinds.
func fields(n *schemaNode, at string) (out []string) {
	for k, v := range n.Properties {
		p := at + "." + k
		out = append(out, p)
		if k == "match" {
			continue
		}
		if v.Items != nil && v.Items.Properties != nil {
			// The levels of a scorecard are a RatingScale's.
			if p != "spec.scale.levels" {
				out = append(out, fields(v.Items, p+"[]")...)
			}
			continue
		}
		out = append(out, fields(v, p)...)
	}
	return out
}

// The README has a table for each kind with a row for each field, and none
// other.
func TestReadmeFields(t *testing.T) {
	for kind := range kinds {
		want := slices.Sorted(slices.Values(fields(readSchema(t, kind), "spec")))
		_, section, _ := strings.Cut(readme(t), "\n### "+kind+"\n")
		section, _, _ = strings.Cut(section, "\n## ")
		section, _, _ = strings.Cut(section, "\n### ")
		var got []string
		for _, m := range regexp.MustCompile("(?m)^\\| `([^`]+)` \\|").FindAllStringSubmatch(section, -1) {
			got = append(got, m[1])
		}
		slices.Sort(got)
		if !slices.Equal(got, want) {
			t.Errorf("%s: README rows %v\nschema fields %v", kind, got, want)
		}
	}
}

// The README names every built-in scale, as it is.
func TestReadmePresets(t *testing.T) {
	doc := readme(t)
	for name, s := range presets {
		if row := "| `" + name + "` | " + strings.Join(titles(s), ", ") + " |"; !strings.Contains(doc, row) {
			t.Errorf("README.md has no row %s", row)
		}
		if err := s.checkScores(); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// Every example, the README's and the built-in scales too, is taken by the
// catalog's schema and has no problem.
func TestExamples(t *testing.T) {
	var ks []catalogspec.Kind
	for _, f := range kinds {
		b, err := os.ReadFile("schemas/" + f + ".yml")
		if err != nil {
			t.Fatal(err)
		}
		k, err := catalogspec.ParseKind(b)
		if err != nil {
			t.Fatal(err)
		}
		ks = append(ks, k)
	}
	ksSet, err := catalogspec.NewKindSet(ks...)
	if err != nil {
		t.Fatal(err)
	}
	schema, err := ksSet.Compile()
	if err != nil {
		t.Fatal(err)
	}
	check := func(name, text string, min int) {
		dec, es, n := yaml.NewDecoder(strings.NewReader(text)), map[string]*entity{}, 0
		for {
			var doc map[string]any
			if err := dec.Decode(&doc); errors.Is(err, io.EOF) {
				break
			} else if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			n++
			// YAML reads a date as a time; the catalog gives it back as written.
			raw, _ := json.Marshal(doc)
			raw = regexp.MustCompile(`"(\d{4}-\d\d-\d\d)T00:00:00Z"`).ReplaceAll(raw, []byte(`"$1"`))
			var again map[string]any
			json.Unmarshal(raw, &again)
			if p := schema.Validate(again); len(p) > 0 {
				t.Errorf("%s: %v: %v", name, doc["metadata"], p)
			}
			if again["metadata"].(map[string]any)["namespace"] == nil {
				again["metadata"].(map[string]any)["namespace"] = "default"
				raw, _ = json.Marshal(again)
			}
			e, err := readEntity(raw)
			if err != nil {
				t.Fatal(err)
			}
			es[e.ref()] = e
		}
		if n < min {
			t.Errorf("%s: %d entities, want %d", name, n, min)
		}
		known := map[string]bool{"deployments.lastSucceededAt": true, "vulnerabilities.critical": true, "endOfLife.daysLeft": true, "endOfLife.softwareKnown": true}
		reg := &registry{facts: exampleFacts}
		st := newSet(es, reg, &config{GlobalNamespaces: []string{"kigumi-system"}}, testNow)
		for ref, fs := range st.findings {
			if len(fs) > 0 {
				t.Errorf("%s: %s: %+v", name, ref, fs)
			}
		}
		for _, c := range st.cards {
			for _, f := range c.facts() {
				if !known[f] {
					t.Errorf("%s: %s reads facts.%s", name, c.ref, f)
				}
			}
		}
	}
	b, err := os.ReadFile("examples/scorecards.yaml")
	if err != nil {
		t.Fatal(err)
	}
	check("examples/scorecards.yaml", string(b), 4)
	const support = "../end-of-life/examples/scorecard.yaml"
	if b, err = os.ReadFile(support); err != nil {
		t.Fatal(err)
	}
	check(support, string(b), 2)
	var docs [][]byte
	for _, m := range regexp.MustCompile("(?s)```yaml\n(apiVersion: scorecard.*?)```").FindAllStringSubmatch(readme(t), -1) {
		docs = append(docs, []byte(m[1]))
	}
	check("README.md", string(bytes.Join(docs, []byte("---\n"))), 3)
	files, _ := scaleFiles.ReadDir("scales")
	for _, f := range files {
		b, _ := scaleFiles.ReadFile("scales/" + f.Name())
		check(f.Name(), string(b), 1)
	}
}

// The README's expressions compile.
func TestReadmeExpressions(t *testing.T) {
	n := 0
	for _, m := range regexp.MustCompile("(?s)```cel\n(.*?)```").FindAllStringSubmatch(readme(t), -1) {
		for line := range strings.Lines(m[1]) {
			if line = strings.TrimSpace(line); line == "" || strings.HasPrefix(line, "//") {
				continue
			}
			n++
			if _, err := compile(line, exampleFacts); err != nil {
				t.Errorf("%s: %v", line, err)
			}
		}
	}
	if n < 5 {
		t.Errorf("%d expressions", n)
	}
}

// TestMetricsDocumented: every metric the plugin serves has a row in the
// README, and every row a metric.
func TestMetricsDocumented(t *testing.T) {
	h := newHarness(t)
	h.s.metrics.asked("scan", nil)
	h.s.metrics.read(&set{})
	missing, extra := metrics.Undocumented(h.s.metrics.reg, readme(t))
	if len(missing)+len(extra) > 0 {
		t.Errorf("README.md: no row for %v; a row but no metric for %v", missing, extra)
	}
}
