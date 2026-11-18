package main

import (
	"io/fs"
	"strings"
	"testing"
)

// The pages know no engine: what an engine is called, links to and says comes
// from the engines' answers, so nothing in the pages may name one.
func TestWebNamesNoEngine(t *testing.T) {
	n := 0
	err := fs.WalkDir(webFS, "web", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		n++
		b, err := webFS.ReadFile(p)
		if err != nil {
			return err
		}
		if strings.Contains(strings.ToLower(string(b)), "dagu") {
			t.Errorf("%s names an engine", p)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if n < 8 {
		t.Errorf("only %d files read", n)
	}
	for _, name := range []string{"runs.js", "run.js", "logs.js"} {
		if _, ok := assets[name]; !ok {
			t.Errorf("%s is not served", name)
		}
	}
}
