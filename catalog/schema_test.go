package main

import (
	"bytes"
	"errors"
	"flag"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	catalogspec "kigumi.sadman.xyz/kigumi/spec/catalog"
)

// The catalogs and docs that show entities must fit the entity contract
// (kigumi/spec/catalog), and the field tables in the docs are made from it.

// TestFilesFitSchema checks the example and demo catalogs and the YAML
// examples in the docs.
func TestFilesFitSchema(t *testing.T) {
	s, err := demoKinds(t).Compile() // the examples have the demo's extra kinds too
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

var update = flag.Bool("update", false, "write the field tables of docs/kinds.md from the entity contract")

// fieldsRE is a field table docs/kinds.md takes from the contract.
var fieldsRE = regexp.MustCompile(`(?s)<!-- fields: ([\w.]+) -->\n.*?<!-- /fields -->`)

// TestKindsDocTables checks that the field tables in docs/kinds.md are
// what the contract says. go test -run TestKindsDocTables -update writes
// them.
func TestKindsDocTables(t *testing.T) {
	const doc = "docs/kinds.md"
	old, err := os.ReadFile(doc)
	if err != nil {
		t.Fatal(err)
	}
	got := fieldsRE.ReplaceAllStringFunc(string(old), func(m string) string {
		name := fieldsRE.FindStringSubmatch(m)[1]
		table, err := catalogspec.FieldTable(name)
		if err != nil {
			t.Errorf("%s: %v", name, err)
			return m
		}
		return "<!-- fields: " + name + " -->\n" + table + "<!-- /fields -->"
	})
	for _, k := range append([]string{"metadata"}, catalogspec.Kinds...) {
		if !strings.Contains(string(old), "<!-- fields: "+k+" -->") {
			t.Errorf("%s has no field table of %s", doc, k)
		}
	}
	if *update {
		if err := os.WriteFile(doc, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	if got != string(old) {
		t.Errorf("%s is not what the entity contract says: run go test -run TestKindsDocTables -update", doc)
	}
}

var refFieldsRE = regexp.MustCompile(`(?s)<!-- ref-fields -->\n.*?\n<!-- /ref-fields -->`)

// TestRefFieldsDoc checks that docs/file-format.md says which kinds have
// each ref field as the entity contract does. go test -run
// TestRefFieldsDoc -update writes it.
func TestRefFieldsDoc(t *testing.T) {
	const doc = "docs/file-format.md"
	old, err := os.ReadFile(doc)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	kinds := map[string][]string{}
	for _, f := range catalogspec.RefFields {
		if _, ok := kinds[f.Name]; !ok {
			names = append(names, f.Name)
		}
		k, _ := catalogspec.KindOf(f.Kind)
		kinds[f.Name] = append(kinds[f.Name], k)
	}
	var parts []string
	for i, n := range names {
		verb := " to "
		if i == 0 {
			verb = " applies to "
		}
		ks := kinds[n]
		list := strings.Join(ks, "")
		if len(ks) > 1 {
			list = strings.Join(ks[:len(ks)-1], ", ") + " and " + ks[len(ks)-1]
		}
		parts = append(parts, "`"+n+"`"+verb+list)
	}
	text := "<!-- ref-fields -->\n" + strings.Join(parts, "; ") + ".\n<!-- /ref-fields -->"
	if !refFieldsRE.Match(old) {
		t.Fatalf("%s has no ref-fields block", doc)
	}
	got := refFieldsRE.ReplaceAllLiteralString(string(old), text)
	if *update {
		if err := os.WriteFile(doc, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	if got != string(old) {
		t.Errorf("%s is not what the entity contract says: run go test -run TestRefFieldsDoc -update", doc)
	}
}
