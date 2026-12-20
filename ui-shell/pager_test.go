package main

import (
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The pager's words and its pages, run in node: the range it reads, and
// where each page of a cursor API starts as one moves back and forth.
func TestPager(t *testing.T) {
	n := node(t)
	dir := t.TempDir()
	b, err := os.ReadFile("web/pager.js")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "pager.mjs"), b, 0o600); err != nil {
		t.Fatal(err)
	}
	script := `
import assert from "node:assert/strict";
import { rangeText, pageItems, Cursors, SIZES } from "./pager.mjs";

assert.equal(rangeText({ start: 100, count: 100, total: 1234 }), "Showing 101–200 of 1,234");
assert.equal(rangeText({ start: 0, count: 100, total: 10000, capped: true }), "Showing 1–100 of 10,000+");
assert.equal(rangeText({ start: 50, count: 7 }), "Showing 51–57");
assert.equal(rangeText({ count: 0, total: 0 }), "None");
assert.equal(rangeText({ start: 500, count: 0, total: 30 }), "None here, of 30");
assert.deepEqual(SIZES, [25, 50, 100, 200]);

// Every page up to 7; else the first, the last and those around the page.
assert.deepEqual(pageItems(1, 1), [1]);
assert.deepEqual(pageItems(3, 7), [1, 2, 3, 4, 5, 6, 7]);
assert.deepEqual(pageItems(1, 13), [1, 2, 3, 4, 5, "gap", 13]);
assert.deepEqual(pageItems(4, 13), [1, 2, 3, 4, 5, "gap", 13]);
assert.deepEqual(pageItems(5, 13), [1, "gap", 4, 5, 6, "gap", 13]);
assert.deepEqual(pageItems(10, 13), [1, "gap", 9, 10, 11, 12, 13]);
assert.deepEqual(pageItems(13, 13), [1, "gap", 9, 10, 11, 12, 13]);
// Open-ended: a gap after the last page known.
assert.deepEqual(pageItems(2, 3, true), [1, 2, 3, "gap"]);

const c = new Cursors();
assert.equal(c.cursor(1), "");
assert.equal(c.pages, 1);
assert.ok(c.more);
c.shown(1, 50, "a");
assert.equal(c.pages, 2);
assert.equal(c.cursor(2), "a");
c.shown(2, 50, "b");
assert.equal(c.start(), 50);
c.shown(3, 20, "");
assert.equal(c.start(), 100);
assert.equal(c.pages, 3);
assert.ok(!c.more);
// Back to a page shown before: the pages after it are kept while its answer
// agrees with them, and forgotten when it does not.
c.shown(1, 50, "a");
assert.equal(c.pages, 3);
assert.ok(!c.more);
c.shown(2, 50, "b2");
assert.equal(c.pages, 3);
assert.equal(c.cursor(3), "b2");
assert.ok(c.more);
c.reset();
assert.equal(c.page, 1);
assert.equal(c.pages, 1);

// With a key, the pages seen live in the history entry: a new Cursors of
// the same key (after a reload) is on the same page with the same
// cursors; another key, or a state that is not whole, starts afresh.
globalThis.history = { state: { other: 1 }, replaceState(s) { this.state = s; } };
const k = new Cursors("runs?status=failed");
k.shown(1, 25, "x");
k.shown(2, 25, "y");
assert.equal(history.state.other, 1);
const again = new Cursors("runs?status=failed");
assert.equal(again.page, 2);
assert.equal(again.cursor(), "x");
assert.equal(again.cursor(3), "y");
assert.equal(again.start(3), 50);
assert.equal(again.pages, 3);
assert.ok(again.more);
assert.equal(new Cursors("runs?").page, 1);
assert.equal(new Cursors().page, 1);
for (const bad of [
  { pages: [], page: 1 },
  { pages: [{ cursor: "z", start: 0 }], page: 1 },
  { pages: [{ cursor: "", start: 0 }], page: 2 },
  { pages: [{ cursor: "", start: -1 }], page: 1 },
  { pages: [{ cursor: "" , start: 0 }, { cursor: 3, start: 1 }], page: 1 },
]) {
  history.state["kigumi.pager:bad"] = bad;
  const b = new Cursors("bad");
  assert.equal(b.page, 1);
  assert.equal(b.pages, 1);
}
// A browser that will not keep the state still pages.
globalThis.history = { state: null, replaceState() { throw new Error("too big"); } };
const f = new Cursors("x");
f.shown(1, 10, "n");
assert.equal(f.pages, 2);
`
	if err := os.WriteFile(filepath.Join(dir, "test.mjs"), []byte(script), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command(n, filepath.Join(dir, "test.mjs")).CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
}

// Every list too long for one page uses the kit's pager: pager.js, or the
// Go SDK's pager on a page made on the server. No plugin page draws a pager
// of its own, nor a "Load more" in its place.
func TestOnePager(t *testing.T) {
	// What a list's own paging says; picker.js's Load more is a picker's
	// suggestions, a combobox's list, not a page's.
	words := []string{"Load more", "Show more", "Show older", "Older ones", "← Previous", "Next →", `class="pager`, ".pager-links"}
	allowed := map[string]string{"ui-shell/web/picker.js": "Load more"}
	seen := 0
	err := filepath.WalkDir("..", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel := filepath.ToSlash(strings.TrimPrefix(p, "../"))
		if d.IsDir() {
			switch d.Name() {
			case ".git", ".worktrees", "node_modules", "vendor", "scalar", "data", "bin":
				return filepath.SkipDir
			}
			return nil
		}
		dir := filepath.Base(filepath.Dir(p))
		ext := filepath.Ext(p)
		if (dir != "web" && dir != "templates" && dir != "assets") || (ext != ".js" && ext != ".html" && ext != ".css") {
			return nil
		}
		seen++
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		for _, w := range words {
			if strings.Contains(string(b), w) && allowed[rel] != w {
				t.Errorf("%s has %q: page its list with the kit's pager (pager.js, or sdk/go/pager)", rel, w)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if seen < 40 {
		t.Errorf("only %d page files read", seen)
	}
}
