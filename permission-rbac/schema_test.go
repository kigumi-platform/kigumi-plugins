package main

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode"

	"gopkg.in/yaml.v3"

	catalogspec "kigumi.sadman.xyz/kigumi/spec/catalog"
)

// The schemas in schemas/ are what kigumi catalog validate --extra-kind-schemas and
// editors check Role, RoleBinding and Policy entities with. They must take
// every document this plugin loads and reject what it rejects in spec.

func compileSchemas(t *testing.T) *catalogspec.Schema {
	t.Helper()
	files, _ := filepath.Glob("schemas/*.yml")
	var kinds []catalogspec.Kind
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		k, err := catalogspec.ParseKind(b)
		if err != nil {
			t.Fatalf("%s: %v", f, err)
		}
		kinds = append(kinds, k)
	}
	if len(kinds) != 3 {
		t.Fatalf("schemas for %d kinds, want Role, RoleBinding and Policy", len(kinds))
	}
	set, err := catalogspec.NewKindSet(kinds...)
	if err != nil {
		t.Fatal(err)
	}
	s, err := set.Compile()
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// docsOf decodes every document of src.
func docsOf(t *testing.T, src []byte) []any {
	t.Helper()
	var out []any
	dec := yaml.NewDecoder(bytes.NewReader(src))
	for {
		var v any
		err := dec.Decode(&v)
		if errors.Is(err, io.EOF) {
			return out
		}
		if err != nil {
			t.Fatal(err)
		}
		if v != nil {
			out = append(out, v)
		}
	}
}

func TestSchemasTakeWhatLoads(t *testing.T) {
	s := compileSchemas(t)
	files, _ := filepath.Glob("examples/policies/*.yaml")
	more, _ := filepath.Glob("../examples/demo/policies/*.yaml")
	fs, _ := filepath.Glob("../catalog-source-fs/examples/catalog/kigumi-system/policies.yaml")
	srcs := map[string][]byte{"validDocs": []byte(validDocs)}
	viaCatalog := map[string]bool{}
	for _, f := range fs {
		viaCatalog[f] = true // with metadata.namespace, as catalog entities have
	}
	for _, f := range append(append(files, more...), fs...) {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		srcs[f] = b
	}
	n := 0
	for name, src := range srcs {
		if _, probs := ParseDocuments(name, src); len(probs) > 0 && !viaCatalog[name] {
			t.Fatalf("%s does not load: %v", name, probs)
		}
		for i, doc := range docsOf(t, src) {
			n++
			for _, p := range s.Validate(doc) {
				t.Errorf("%s document %d: %s", name, i, p)
			}
		}
	}
	if n < 10 {
		t.Errorf("only %d documents checked", n)
	}
}

func TestSchemasRejectWhatDoesNotLoad(t *testing.T) {
	s := compileSchemas(t)
	// Problems outside spec: the entity contract, not these schemas, says
	// what holds there, and this plugin is stricter than the catalog.
	outside := map[string]bool{
		"unknown kind": true, "missing kind": true, "bad apiVersion": true, "missing apiVersion": true,
		"bad name upper": true, "bad name leading dash": true, "bad name too long": true, "missing name": true,
		"missing spec": true, "unknown field top": true, "unknown field metadata": true,
		"invalid yaml": true, "not a mapping": true,
	}
	for _, tt := range parseProblemTests {
		if outside[tt.name] {
			continue
		}
		t.Run(tt.name, func(t *testing.T) {
			for _, doc := range docsOf(t, []byte(tt.doc)) {
				if len(s.Validate(doc)) > 0 {
					return
				}
			}
			t.Errorf("schema takes what does not load (%s):\n%s", tt.msg, tt.doc)
		})
	}
}

// kindPattern is the pattern a selector's kinds take: a built-in kind, in
// any letter case, or a kind ref with its group. The built-in kinds are
// core's (catalogspec.Kinds), so a kind core adds is taken here too.
func kindPattern() string {
	var alts []string
	for _, k := range catalogspec.Kinds {
		var b strings.Builder
		for _, r := range strings.ToLower(k) {
			if unicode.IsLetter(r) {
				b.WriteString("[" + string(unicode.ToUpper(r)) + string(r) + "]")
			} else {
				b.WriteRune(r)
			}
		}
		alts = append(alts, b.String())
	}
	return "^(" + strings.Join(alts, "|") + `|[A-Za-z][A-Za-z0-9]*(\\.[A-Za-z0-9-]+)+)$`
}

// The schemas' kinds pattern names every built-in kind core has.
func TestSchemaKindsAreCores(t *testing.T) {
	want := `pattern: "` + kindPattern() + `"`
	for _, f := range []string{"schemas/policy.yml", "schemas/rolebinding.yml"} {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(b), want) {
			t.Errorf("%s: the kinds pattern is not core's built-in kinds; it should be\n%s", f, want)
		}
	}
}
