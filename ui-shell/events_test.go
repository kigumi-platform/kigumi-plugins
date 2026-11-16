package main

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

var (
	// eventRE finds a kigumi: event's name as a string in page code.
	eventRE = regexp.MustCompile("[\"'`](kigumi:[a-z][a-z0-9-]*)[\"'`]")
	// eventRowRE finds an event's row in the Events table.
	eventRowRE = regexp.MustCompile("(?m)^\\| `(kigumi:[a-z][a-z0-9-]*)` \\|")
)

// internalEvents are messages between the catalog's sandbox frame and the
// page that holds it: theirs alone, named but not in the table.
var internalEvents = []string{"kigumi:ready", "kigumi:init"}

// Every kigumi: event the plugins' pages fire or listen for is in the
// Events table of docs/plugin-pages.md, and every event the table has is
// still used, so the table is the whole list.
func TestEventsDocumented(t *testing.T) {
	doc, err := os.ReadFile("docs/plugin-pages.md")
	if err != nil {
		t.Fatal(err)
	}
	var table []string
	for _, m := range eventRowRE.FindAllStringSubmatch(string(doc), -1) {
		table = append(table, m[1])
	}
	if len(table) == 0 {
		t.Fatal("docs/plugin-pages.md has no Events table")
	}
	used := map[string]string{} // event to a file that names it
	err = filepath.WalkDir("..", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if n := d.Name(); n == "bin" || n == "node_modules" || n == "examples" || n == ".worktrees" || strings.HasPrefix(n, ".") && path != ".." {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.Contains(filepath.ToSlash(path), "/web/") || (filepath.Ext(path) != ".js" && filepath.Ext(path) != ".html") {
			return nil
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		for _, m := range eventRE.FindAllStringSubmatch(string(b), -1) {
			used[m[1]] = path
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for ev, path := range used {
		switch {
		case slices.Contains(internalEvents, ev):
			if !strings.Contains(string(doc), "`"+ev+"`") {
				t.Errorf("%s, named in %s, is not said to be internal in docs/plugin-pages.md", ev, path)
			}
		case !slices.Contains(table, ev):
			t.Errorf("%s, named in %s, is not in the Events table of docs/plugin-pages.md", ev, path)
		}
	}
	for _, ev := range append(table, internalEvents...) {
		if used[ev] == "" {
			t.Errorf("%s is documented, but no page names it", ev)
		}
	}
}
