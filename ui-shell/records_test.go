package main

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// writesFiles are the plugin files that write to disk, and what: only what
// can be made again. Records belong in sdk/go/store, so that they can be in
// PostgreSQL, shared by replicas, backed up and moved with `kigumi db`.
var writesFiles = map[string]string{
	"audit/api.go":                            "a bundle on its way to the person who asked",
	"catalog-source-git/git.go":               "clones",
	"catalog-source-ical/feed.go":             "the last copy of each feed",
	"catalog-source-ical/windowszones_gen.go": "go generate",
	"docs-source-git/git.go":                  "clones",
}

var fileWrite = regexp.MustCompile(`\bos\.(WriteFile|Create|CreateTemp|Rename|OpenFile|NewFile)\(|\bsql\.Open\(`)

// TestRecordsInStore: no plugin keeps records in files of its own.
func TestRecordsInStore(t *testing.T) {
	seen := map[string]bool{}
	err := filepath.WalkDir("..", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel("..", p)
		if d.IsDir() {
			if rel == "sdk" || rel == "examples" || strings.HasPrefix(d.Name(), ".") && rel != "." {
				return fs.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
			return nil
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if m := fileWrite.Find(b); m != nil {
			seen[rel] = true
			if writesFiles[rel] == "" {
				t.Errorf("%s calls %s...): keep records with sdk/go/store, or list the file in writesFiles when what it writes can be made again", rel, m)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for f := range writesFiles {
		if !seen[f] {
			t.Errorf("%s is in writesFiles and writes nothing", f)
		}
	}
}
