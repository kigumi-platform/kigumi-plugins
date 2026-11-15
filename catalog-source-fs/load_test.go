package main

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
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
	res, err := scanFiles(root, []string{"**/*.yaml", "**/*.yml"}, nil)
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

	res, _ = scanFiles(root, []string{"a/*.yml"}, nil)
	if !reflect.DeepEqual(names(res.files), []string{"a/c.yml"}) {
		t.Fatalf("%v", names(res.files))
	}

	res, _ = scanFiles(root, defaultInclude, []string{"z/**", "b.yaml"})
	if !reflect.DeepEqual(names(res.files), []string{"a/c.yml"}) {
		t.Fatalf("exclude: %v", names(res.files))
	}
}

func TestScanFilesRootErrors(t *testing.T) {
	root := t.TempDir()
	_, err := scanFiles(filepath.Join(root, "nope"), []string{"**"}, nil)
	if !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing root: %v", err)
	}
	writeFile(t, root, "f", "x")
	if _, err := scanFiles(filepath.Join(root, "f"), []string{"**"}, nil); err == nil || !strings.Contains(err.Error(), "not a directory") {
		t.Fatalf("file root: %v", err)
	}
}

func TestParseDocuments(t *testing.T) {
	src := `apiVersion: kigumi/v1
kind: Component
metadata: {name: one}
spec: {replicas: 3, 1: numeric key}
---
---
# only a comment
---
- not
- a mapping
---
just text
`
	docs, probs := parseDocuments("f.yaml", []byte(src))
	if len(probs) != 0 {
		t.Fatalf("%+v", probs)
	}
	var got []string
	for _, d := range docs {
		got = append(got, d.Location+":"+strconv.Itoa(d.Line)+" "+string(d.Document))
	}
	want := []string{
		`f.yaml:1 {"apiVersion":"kigumi/v1","kind":"Component","metadata":{"name":"one"},"spec":{"1":"numeric key","replicas":3}}`,
		`f.yaml:9 ["not","a mapping"]`,
		`f.yaml:12 "just text"`,
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func TestParseDocumentsBadYAML(t *testing.T) {
	src := "apiVersion: kigumi/v1\nkind: Group\nmetadata: {name: ok}\n---\nkind: [unclosed\n"
	docs, probs := parseDocuments("bad.yaml", []byte(src))
	if len(docs) != 1 {
		t.Fatalf("documents before the error should be read: %+v", docs)
	}
	if len(probs) != 1 || probs[0].Location != "bad.yaml" || probs[0].Line == 0 || !strings.Contains(probs[0].Message, "invalid YAML") {
		t.Fatalf("%+v", probs)
	}
	// Duplicate keys only show when decoding the document.
	docs, probs = parseDocuments("dup.yaml", []byte("a: 1\na: 2\n---\nb: 1\n"))
	if len(docs) != 1 || len(probs) != 1 || probs[0].Line != 1 || !strings.Contains(probs[0].Message, "already defined") {
		t.Fatalf("%+v %+v", docs, probs)
	}
	// Values JSON cannot hold are a problem, not a broken answer.
	docs, probs = parseDocuments("nan.yaml", []byte("x: .nan\n"))
	if len(docs) != 0 || len(probs) != 1 || !strings.Contains(probs[0].Message, "cannot convert to JSON") {
		t.Fatalf("%+v %+v", docs, probs)
	}
}

func TestReadScannedOrderAndProblems(t *testing.T) {
	root := t.TempDir()
	writeFile(t, root, "b/x.yaml", "a: 1\n---\nb: 2\n")
	writeFile(t, root, "a/x.yaml", "c: 3\n")
	writeFile(t, root, "a/y.yaml", "kind: [broken\n")
	res, err := scanFiles(root, defaultInclude, nil)
	if err != nil {
		t.Fatal(err)
	}
	docs, probs := readScanned(root, res)
	var got []string
	for _, d := range docs {
		got = append(got, d.Location+":"+strconv.Itoa(d.Line))
	}
	if strings.Join(got, " ") != "a/x.yaml:1 b/x.yaml:1 b/x.yaml:3" {
		t.Fatalf("%v", got)
	}
	if len(probs) != 1 || probs[0].Location != "a/y.yaml" {
		t.Fatalf("%+v", probs)
	}
}

func TestScanFilesSymlinks(t *testing.T) {
	outside := t.TempDir()
	writeFile(t, outside, "secret.yaml", "x")
	root := t.TempDir()
	writeFile(t, root, "a.yaml", "x")
	if err := os.Symlink(filepath.Join(outside, "secret.yaml"), filepath.Join(root, "x.yaml")); err != nil {
		t.Skip(err)
	}
	if err := os.Symlink("a.yaml", filepath.Join(root, "b.yaml")); err != nil {
		t.Skip(err)
	}
	// The folder itself may be a symlink: the admin chose it.
	link := filepath.Join(t.TempDir(), "catalog")
	if err := os.Symlink(root, link); err != nil {
		t.Skip(err)
	}
	for _, dir := range []string{root, link} {
		res, err := scanFiles(dir, defaultInclude, nil)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(names(res.files), []string{"a.yaml", "b.yaml"}) || len(res.problems) != 1 || res.problems[0].Location != "x.yaml" {
			t.Fatalf("%s: files %v, problems %+v", dir, names(res.files), res.problems)
		}
	}
}

// TestParseDocumentsTimestamps checks that what YAML reads as a timestamp
// is sent as the text written, as catalog-source.v1 says.
func TestParseDocumentsTimestamps(t *testing.T) {
	docs, probs := parseDocuments("f.yaml", []byte("kind: Schedule\nspec: {periods: [{start: 2027-01-01, end: 2027-01-02T10:00:00+09:00}]}\n"))
	if len(probs) != 0 || len(docs) != 1 {
		t.Fatalf("%+v %+v", docs, probs)
	}
	if want := `{"kind":"Schedule","spec":{"periods":[{"end":"2027-01-02T10:00:00+09:00","start":"2027-01-01"}]}}`; string(docs[0].Document) != want {
		t.Errorf("got %s, want %s", docs[0].Document, want)
	}
}
