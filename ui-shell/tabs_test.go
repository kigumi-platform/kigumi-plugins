package main

import (
	"os"
	"os/exec"
	"strings"
	"testing"
)

// tabs.js, run in node against a row whose tabs have widths: those that
// don't fit are in the More menu, and the row is fitted again once the
// page's font has made the tabs wider.
func TestTabsFit(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not found")
	}
	b, err := os.ReadFile("web/tabs.js")
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(node, "--input-type=module", "-")
	cmd.Stdin = strings.NewReader(string(b) + `
import assert from "node:assert/strict";
let wide = 80; // a tab's width in the font there is
class El {
  constructor(tag) { this.tag = tag; this.children = []; this.hidden = false; this.classList = { add() {}, toggle() {} }; this.ownerDocument = doc; }
  get parentElement() { return this.parent ?? null; }
  contains(c) { for (let e = c; e; e = e.parent) if (e === this) return true; return false; }
  focus() { doc.activeElement = this; }
  put(c, i) { if (c.contains(doc.activeElement)) doc.activeElement = null; c.parent?.children.splice(c.parent.children.indexOf(c), 1); c.parent = this; this.children.splice(i, 0, c); }
  append(...cs) { for (const c of cs) this.put(c, this.children.length); }
  prepend(c) { this.put(c, 0); }
  insertBefore(c, at) { if (c.contains(doc.activeElement)) doc.activeElement = null; c.parent?.children.splice(c.parent.children.indexOf(c), 1); c.parent = null; this.put(c, this.children.indexOf(at)); }
  setAttribute() {}
  getAttribute() { return this.current ?? null; }
  querySelector() { return null; }
  querySelectorAll() { return this.children.filter((c) => c.tag === "a"); }
  get clientWidth() { return 400; }
  get scrollWidth() { return Math.max(400, this.children.reduce((n, c) => n + (c.hidden ? 0 : c.tag === "a" ? wide : 70), 0)); }
}
const heard = {};
const doc = { createElement: (tag) => new El(tag), fonts: { addEventListener: (type, f) => (heard[type] = f) } };
globalThis.ResizeObserver = globalThis.MutationObserver = class { observe() {} };
globalThis.document = doc;
const nav = new El("nav");
for (let i = 0; i < 5; i++) nav.append(new El("a"));
fitTabs({ querySelectorAll: () => [nav] });
const row = () => nav.querySelectorAll().length;
const more = nav.children.at(-1);
assert.equal(row(), 5);
assert.equal(more.hidden, true);
const [first, , , , last] = nav.querySelectorAll();
first.focus();
wide = 90; // the font arrives
heard.loadingdone();
assert.equal(doc.activeElement, first); // moving the tabs keeps the focus
assert.equal(row(), 3);
assert.equal(more.hidden, false);
assert.ok(nav.scrollWidth <= nav.clientWidth);
last.focus(); // one in the closed menu: the menu has it instead
heard.loadingdone();
assert.equal(doc.activeElement.tag, "summary");
`)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
}
