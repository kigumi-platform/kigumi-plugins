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
// (kigumi/spec/catalog), and the table of ref fields is made from it.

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
			var node yaml.Node
			err := dec.Decode(&node)
			if errors.Is(err, io.EOF) {
				return
			}
			var doc any
			if err == nil {
				catalogspec.KeepTimestamps(&node) // as the catalog reads them
				err = node.Decode(&doc)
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
	docs, _ := filepath.Glob("docs/*.md")
	for _, f := range append([]string{"README.md"}, docs...) {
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

var update = flag.Bool("update", false, "write the ref fields of docs/file-format.md from the entity contract")

// TestKindsDoc checks that docs/kinds.md has a section for every built-in
// kind, with an example of it, and that the section links the kind's
// fields in core's docs/catalog-entities.md, which is made from the
// contract.
func TestKindsDoc(t *testing.T) {
	const doc = "docs/kinds.md"
	b, err := os.ReadFile(doc)
	if err != nil {
		t.Fatal(err)
	}
	const fields = "../../../kigumi/docs/catalog-entities.md#"
	if !strings.Contains(string(b), "("+fields+"metadata)") {
		t.Errorf("%s does not link the fields of metadata", doc)
	}
	for _, k := range catalogspec.Kinds {
		_, section, ok := strings.Cut(string(b), "\n## "+k+"\n")
		if !ok {
			t.Errorf("%s has no section for %s", doc, k)
			continue
		}
		section, _, _ = strings.Cut(section, "\n## ")
		anchor := strings.ToLower(k)
		if !strings.Contains(section, "("+fields+anchor+")") {
			t.Errorf("%s: %s does not link its fields, %s%s", doc, k, fields, anchor)
		}
		if !strings.Contains(section, "\nkind: "+k+"\n") {
			t.Errorf("%s: %s has no example", doc, k)
		}
		if !strings.Contains(string(b), "| ["+k+"](#"+anchor+") |") {
			t.Errorf("%s: the table of kinds has no %s", doc, k)
		}
	}
}

var refFieldsRE = regexp.MustCompile(`(?s)<!-- ref-fields -->\n.*?<!-- /ref-fields -->`)

// refFieldTable is a table of the entity contract's ref fields: a row for
// each name, default kind, allowed kinds and relation, with the kinds that
// have it.
func refFieldTable() string {
	type key struct{ name, def, others, rel, inv string }
	var rows []key
	kinds := map[key][]string{}
	for _, f := range catalogspec.RefFields {
		var others []string
		for _, a := range f.Allowed {
			if a != f.DefaultKind {
				others = append(others, "`"+a+"`")
			}
		}
		k := key{f.Name, f.DefaultKind, strings.Join(others, ", "), f.Relation, f.Inverse}
		if len(f.Allowed) == 0 {
			k.others = "any"
		}
		if _, ok := kinds[k]; !ok {
			rows = append(rows, k)
		}
		name, _ := catalogspec.KindOf(f.Kind)
		kinds[k] = append(kinds[k], name)
	}
	var b strings.Builder
	b.WriteString("| Field | On | Kind when left out | Other kinds | Relation | Inverse |\n|---|---|---|---|---|---|\n")
	for _, k := range rows {
		b.WriteString("| `" + k.name + "` | " + strings.Join(kinds[k], ", ") + " | `" + k.def + "` | " + k.others +
			" | `" + k.rel + "` | `" + k.inv + "` |\n")
	}
	return b.String()
}

// TestRefFieldsDoc checks that docs/file-format.md has the ref fields as
// the entity contract does. go test -run TestRefFieldsDoc -update writes
// them.
func TestRefFieldsDoc(t *testing.T) {
	const doc = "docs/file-format.md"
	old, err := os.ReadFile(doc)
	if err != nil {
		t.Fatal(err)
	}
	if !refFieldsRE.Match(old) {
		t.Fatalf("%s has no ref-fields block", doc)
	}
	got := refFieldsRE.ReplaceAllLiteralString(string(old), "<!-- ref-fields -->\n"+refFieldTable()+"<!-- /ref-fields -->")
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
