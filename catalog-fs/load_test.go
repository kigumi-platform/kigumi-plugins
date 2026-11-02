package main

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestMatchGlob(t *testing.T) {
	cases := []struct {
		pat, name string
		want      bool
	}{
		{"**/*.yaml", "a.yaml", true},
		{"**/*.yaml", "x/y/a.yaml", true},
		{"**/*.yaml", "a.yml", false},
		{"*.yaml", "x/a.yaml", false},
		{"*.yaml", "a.yaml", true},
		{"services/**", "services/a/b.yaml", true},
		{"services/**", "services", true},
		{"services/**", "other/a.yaml", false},
		{"a/**/z.yaml", "a/z.yaml", true},
		{"a/**/z.yaml", "a/b/c/z.yaml", true},
		{"a/**/z.yaml", "a/b/c/y.yaml", false},
		{"**", "any/thing", true},
		{"catalog-info.y*ml", "deep/dir/catalog-info.yaml", false},
		{"**/catalog-info.y*ml", "deep/dir/catalog-info.yaml", true},
		{"a/*/c", "a/b/c", true},
		{"a/*/c", "a/b/d/c", false},
		{"**/**/x", "x", true},
		{"[ab].yaml", "b.yaml", true},
	}
	for _, c := range cases {
		if got := matchGlob(c.pat, c.name); got != c.want {
			t.Errorf("matchGlob(%q, %q) = %v, want %v", c.pat, c.name, got, c.want)
		}
	}
	if err := validateGlob("[a"); err == nil {
		t.Error("validateGlob([a) should fail")
	}
	if err := validateGlob("**/*.yaml"); err != nil {
		t.Error(err)
	}
}

func writeFile(t *testing.T, root, rel, content string) {
	t.Helper()
	p := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func names(files []fileInfo) []string {
	var out []string
	for _, f := range files {
		out = append(out, f.rel)
	}
	return out
}

func TestScanFilesGlobsHiddenAndOrder(t *testing.T) {
	root := t.TempDir()
	for _, f := range []string{"b.yaml", "a/c.yml", "a/d.txt", ".git/x.yaml", "a/.hidden/y.yaml", "z/deep/er/e.yaml"} {
		writeFile(t, root, f, "x")
	}
	res, err := scanFiles(root, []string{"**/*.yaml", "**/*.yml"})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"a/c.yml", "b.yaml", "z/deep/er/e.yaml"}
	if !reflect.DeepEqual(names(res.files), want) {
		t.Fatalf("got %v, want %v", names(res.files), want)
	}
	if res.files[0].size != 1 || res.files[0].mod.IsZero() {
		t.Fatalf("%+v", res.files[0])
	}

	res, _ = scanFiles(root, []string{"a/*.yml"})
	if !reflect.DeepEqual(names(res.files), []string{"a/c.yml"}) {
		t.Fatalf("%v", names(res.files))
	}
}

func TestScanFilesRootErrors(t *testing.T) {
	root := t.TempDir()
	_, err := scanFiles(filepath.Join(root, "nope"), []string{"**"})
	if !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing root: %v", err)
	}
	writeFile(t, root, "f", "x")
	if _, err := scanFiles(filepath.Join(root, "f"), []string{"**"}); err == nil || !strings.Contains(err.Error(), "not a directory") {
		t.Fatalf("file root: %v", err)
	}
}

func TestParseDocuments(t *testing.T) {
	src := `apiVersion: kigumi/v1
kind: Component
metadata: {name: one}
---
---
# only a comment
---
apiVersion: kigumi/v1
kind: Group
metadata: {name: two}
---
apiVersion: nope
kind: Group
metadata: {name: three}
`
	ents, probs := parseDocuments("f.yaml", []byte(src), nil)
	if len(ents) != 2 || ents[0].Metadata.Name != "one" || ents[1].Metadata.Name != "two" {
		t.Fatalf("%+v", ents)
	}
	if ents[0].Source != "f.yaml" || ents[0].Line != 1 || ents[1].Line != 8 {
		t.Fatalf("source/line: %s:%d %s:%d", ents[0].Source, ents[0].Line, ents[1].Source, ents[1].Line)
	}
	if len(probs) != 1 || probs[0].Source != "f.yaml" || probs[0].Line != 12 || !strings.Contains(probs[0].Message, "unsupported apiVersion") {
		t.Fatalf("%+v", probs)
	}
}

func TestParseDocumentsBadYAML(t *testing.T) {
	src := "apiVersion: kigumi/v1\nkind: Group\nmetadata: {name: ok}\n---\nkind: [unclosed\n"
	ents, probs := parseDocuments("bad.yaml", []byte(src), nil)
	if len(ents) != 1 {
		t.Fatalf("entities before the error should load: %+v", ents)
	}
	if len(probs) != 1 || probs[0].Source != "bad.yaml" || probs[0].Line == 0 || !strings.Contains(probs[0].Message, "invalid YAML") {
		t.Fatalf("%+v", probs)
	}
}

func TestLoadAllDuplicatesFirstByPathWins(t *testing.T) {
	root := t.TempDir()
	dup := "apiVersion: kigumi/v1\nkind: Component\nmetadata: {name: svc, title: %s}\n"
	writeFile(t, root, "b/x.yaml", strings.Replace(dup, "%s", "second", 1))
	writeFile(t, root, "a/x.yaml", strings.Replace(dup, "%s", "first", 1))
	writeFile(t, root, "a/y.yaml", "kind: [broken\n")
	idx := loadAll(root, []string{"**/*.yaml"}, nil)
	e := idx.get("component:default/svc")
	if e == nil || e.Metadata.Title != "first" || e.Source != "a/x.yaml" {
		t.Fatalf("%+v", e)
	}
	var dupProb *Problem
	for i, p := range idx.problems {
		if strings.Contains(p.Message, "duplicate") {
			dupProb = &idx.problems[i]
		}
	}
	if dupProb == nil || dupProb.Source != "b/x.yaml" || dupProb.Line != 1 || !strings.Contains(dupProb.Message, "a/x.yaml") {
		t.Fatalf("%+v", idx.problems)
	}
	if len(idx.problems) != 2 {
		t.Fatalf("%+v", idx.problems)
	}
}
