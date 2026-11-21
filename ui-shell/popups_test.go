package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// Which new notifications the bell pops up, run in node: unread, not
// popped before, sent lately, as the user chose; several as one.
func TestPopups(t *testing.T) {
	n := node(t)
	dir := t.TempDir()
	b, err := os.ReadFile("web/popups.js")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "popups.mjs"), b, 0o600); err != nil {
		t.Fatal(err)
	}
	script := `
import assert from "node:assert/strict";
import { elsewhere, fresh, summary, where, RECENT, KEEP } from "./popups.mjs";

const now = Date.parse("2026-11-21T12:00:00Z");
const at = (ms) => new Date(now - ms).toISOString();
const n = (id, severity, ago = 0, read = false) => ({ id, title: "T " + id, severity, at: at(ago), read });
const items = [n("d1", "danger"), n("w1", "warning"), n("i1", "info"), n("d-read", "danger", 0, true), n("d-old", "danger", RECENT + 1000), n("seen", "danger")];
const ids = (xs) => xs.map((x) => x.id);

// Urgent, the default: only danger ones.
let r = fresh(items, "urgent", ["seen"], now);
assert.deepEqual(ids(r.show), ["d1"]);
// Every fresh one is seen, whatever pops up: choosing more later pops up none of them.
assert.deepEqual(r.seen, ["seen", "d1", "w1", "i1"]);
assert.deepEqual(ids(fresh(items, "all", r.seen, now).show), []);
assert.deepEqual(ids(fresh(items, undefined, ["seen"], now).show), ["d1"]);
assert.deepEqual(ids(fresh(items, "loud", ["seen"], now).show), ["d1"]);
assert.deepEqual(ids(fresh(items, "all", ["seen"], now).show), ["d1", "w1", "i1"]);
assert.deepEqual(ids(fresh(items, "off", ["seen"], now).show), []);
assert.deepEqual(fresh(items, "off", ["seen"], now).seen, ["seen", "d1", "w1", "i1"]);
// Sent just inside the window still counts; a clock a little ahead too; a bad date not.
assert.deepEqual(ids(fresh([n("edge", "danger", RECENT)], "urgent", [], now).show), ["edge"]);
assert.deepEqual(ids(fresh([n("ahead", "danger", -60000)], "urgent", [], now).show), ["ahead"]);
assert.deepEqual(ids(fresh([n("far-ahead", "danger", -(RECENT + 1000))], "urgent", [], now).show), []);
assert.deepEqual(ids(fresh([{ id: "bad", severity: "danger", at: "soon", read: false }], "urgent", [], now).show), []);
// Only the latest are remembered.
const many = Array.from({ length: KEEP + 5 }, (_, i) => "old" + i);
r = fresh([n("new", "danger")], "urgent", many, now);
assert.equal(r.seen.length, KEEP);
assert.equal(r.seen.at(-1), "new");
assert.ok(!r.seen.includes("old0"));

// One pop-up: the notification itself, or how many in the most severe tone.
assert.deepEqual(summary([n("a", "warning")], "all"), { text: "T a", tone: "warning", item: n("a", "warning") });
assert.deepEqual(summary([n("a", "info"), n("b", "danger")], "all"), { text: "2 new notifications", tone: "danger", item: null });
assert.deepEqual(summary([n("a", "danger"), n("b", "danger"), n("c", "danger")], "urgent"), { text: "3 new urgent notifications", tone: "danger", item: null });
assert.equal(summary([n("a", "info"), n("b", "warning")], "all").tone, "warning");
assert.equal(summary([n("a", "info"), n("b", "info")], "all").tone, "info");

// Another tab in view lately keeps the news; this tab's own word, an old
// word, or none does not.
assert.equal(elsewhere("b " + (now - 1000), "a", now, 5000), true);
assert.equal(elsewhere("a " + (now - 1000), "a", now, 5000), false);
assert.equal(elsewhere("b " + (now - 5000), "a", now, 5000), false);
assert.equal(elsewhere("b " + (now - 4999), "a", now, 5000), true);
assert.equal(elsewhere(null, "a", now, 5000), false);
assert.equal(elsewhere("", "a", now, 5000), false);
assert.equal(elsewhere("b soon", "a", now, 5000), false);

// Where this tab shows it: a focused tab pops up, whatever else; another tab
// in view keeps it; else the desktop when on (a window behind another app
// too); else a pop-up only on a page still in sight.
const w = (focused, visible, desktop, elsewhere) => where({ focused, visible, desktop, elsewhere });
assert.equal(w(true, true, true, true), "page");
assert.equal(w(true, true, false, false), "page");
assert.equal(w(false, true, true, true), "");
assert.equal(w(false, false, true, true), "");
assert.equal(w(false, true, true, false), "desktop");
assert.equal(w(false, false, true, false), "desktop");
assert.equal(w(false, true, false, false), "page");
assert.equal(w(false, false, false, false), "");
console.log("ok");
`
	if err := os.WriteFile(filepath.Join(dir, "test.mjs"), []byte(script), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(n, "test.mjs")
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
}
