package main

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	catalogspec "kigumi.sadman.xyz/kigumi/spec/catalog"
)

// The entity contract (kigumi/spec/catalog) and this plugin must agree: the
// catalogs and docs that show entities fit the schemas, and the fields the
// plugin reads as refs are the fields the schemas say hold refs.

// TestFilesFitSchema checks the example and demo catalogs and the YAML
// examples in the docs.
func TestFilesFitSchema(t *testing.T) {
	s, err := catalogspec.Compile()
	if err != nil {
		t.Fatal(err)
	}
	var checked int
	check := func(where string, src []byte) {
		dec := yaml.NewDecoder(bytes.NewReader(src))
		for i := 0; ; i++ {
			var doc any
			err := dec.Decode(&doc)
			if errors.Is(err, io.EOF) {
				return
			}
			if err != nil {
				t.Errorf("%s: %v", where, err)
				return
			}
			if m, ok := doc.(map[string]any); !ok || m["apiVersion"] == nil {
				continue // a config example, not an entity
			}
			checked++
			for _, p := range s.Validate(doc) {
				t.Errorf("%s document %d: %s", where, i, p)
			}
		}
	}
	for _, dir := range []string{examples, "../examples/demo/git-catalog", "../examples/demo/policies", "../permission-rbac/examples/policies"} {
		files, _ := filepath.Glob(filepath.Join(dir, "*.yaml"))
		sub, _ := filepath.Glob(filepath.Join(dir, "*", "*.yaml"))
		for _, f := range append(files, sub...) {
			b, err := os.ReadFile(f)
			if err != nil {
				t.Fatal(err)
			}
			check(f, b)
		}
	}
	block := regexp.MustCompile("(?s)```yaml\n(.*?)```")
	for _, f := range []string{"README.md", "docs/kinds.md", "docs/file-format.md"} {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range block.FindAllSubmatch(b, -1) {
			if bytes.Contains(m[1], []byte("apiVersion:")) && bytes.Contains(m[1], []byte("kind:")) {
				check(f, m[1])
			}
		}
	}
	if checked < 20 {
		t.Errorf("only %d entities checked: are the examples still where this test looks?", checked)
	}
}

// TestRefFieldsMatchSchema checks refFields against each kind's schema,
// both ways.
func TestRefFieldsMatchSchema(t *testing.T) {
	const ref, refs = "../entity.yml#/$defs/ref", "../entity.yml#/$defs/refs"
	want := map[string]string{} // kind/field -> the $ref it must have
	for _, f := range refFields {
		for _, k := range f.onKinds {
			want[k+"/"+f.name] = map[bool]string{false: ref, true: refs}[f.list]
		}
	}
	for _, kind := range []string{"Component", "API", "Resource", "System", "Domain", "Group", "User", "Workflow", "Documentation"} {
		b, err := catalogspec.FS.ReadFile("kinds/" + strings.ToLower(kind) + ".yml")
		if err != nil {
			t.Fatal(err)
		}
		var schema struct {
			Properties map[string]struct {
				Ref string `yaml:"$ref"`
			} `yaml:"properties"`
		}
		if err := yaml.Unmarshal(b, &schema); err != nil {
			t.Fatal(err)
		}
		for name, p := range schema.Properties {
			key := kind + "/" + name
			if p.Ref == ref || p.Ref == refs {
				if want[key] != p.Ref {
					t.Errorf("%s: the schema says %s, refFields says %q", key, p.Ref, want[key])
				}
				delete(want, key)
			}
		}
	}
	for key := range want {
		t.Errorf("%s: a ref field the schema does not have", key)
	}
}
