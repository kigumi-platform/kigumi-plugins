package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The "Create new" link of picker.v1's createHref: asked for once per plugin
// from the listing, only a safe one is used, offered when nothing is
// suggested or nothing suggested is what was typed, and no option of the
// list.
func TestPickerCreateLink(t *testing.T) {
	n := node(t)
	dir := t.TempDir()
	b, err := os.ReadFile("web/picker.js")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "picker.mjs"), b, 0o600); err != nil {
		t.Fatal(err)
	}
	script := `
import assert from "node:assert/strict";
import * as p from "./picker.mjs";
const asked = [];
p.configurePicker({
  get: async (path) => {
    asked.push(path);
    if (path !== "/api/_cap/picker.v1@catalog/pickers") return new Response("{}", { status: 404 });
    return new Response(JSON.stringify({ items: [
      { id: "entity", createHref: "/catalog/new" },
      { id: "evil", createHref: "javascript:alert(1)" },
      { id: "plain" },
    ] }), { status: 200 });
  },
});
assert.equal(await p.createHrefOf("catalog/entity"), "/catalog/new");
assert.equal(await p.createHrefOf("catalog/evil"), "");
assert.equal(await p.createHrefOf("catalog/plain"), "");
assert.equal(await p.createHrefOf("catalog/other"), "");
assert.equal(await p.createHrefOf("not a source"), "");
assert.deepEqual(asked, ["/api/_cap/picker.v1@catalog/pickers"]);
// A provider that fails gives no link.
p.configurePicker({ get: async () => { throw new TypeError("network"); } });
assert.equal(await p.createHrefOf("catalog/entity"), "");
// Offered: nothing suggested, or typed text no suggestion is named so.
const items = [{ value: "component:default/api", label: "API" }];
assert.equal(p.wantsCreate("", []), true);
assert.equal(p.wantsCreate("zzz", []), true);
assert.equal(p.wantsCreate("", items), false);
assert.equal(p.wantsCreate("ap", items), true);
assert.equal(p.wantsCreate(" api ", items), false);
assert.equal(p.wantsCreate("component:default/API", items), false);
`
	file := filepath.Join(dir, "check.mjs")
	if err := os.WriteFile(file, []byte(script), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command(n, file).CombinedOutput(); err != nil {
		t.Errorf("create link: %v\n%s", err, out)
	}
}

// The link is drawn from STRINGS, opens in a new tab without a referrer, is
// no option and is the one call after the suggestions are drawn.
func TestPickerCreateLinkDrawn(t *testing.T) {
	b, err := os.ReadFile("web/picker.js")
	if err != nil {
		t.Fatal(err)
	}
	src := string(b)
	for _, want := range []string{
		`createNew: "Create new`,
		`target: "_blank", rel: "noopener noreferrer"`,
		// Every source is asked, the first in written order with a link wins.
		`new CreateLink(this, this.#pop)).sync(sources.map((s) => s.t?.source ?? ""), q, `,
		`(await Promise.all(sources.map(createHrefOf))).find(Boolean)`,
		`(this.#pop.hidden ? this.#host : this.#pop).append(this.#a)`,
	} {
		if !strings.Contains(src, want) {
			t.Errorf("picker.js lacks %q", want)
		}
	}
	if strings.Contains(src, `role: "option"`+", class: \"k-picker-create\"") || strings.Contains(src, `"k-picker-create", role`) {
		t.Error("the create link must not be an option")
	}
	css, err := os.ReadFile("web/kit.css")
	if err != nil || !strings.Contains(string(css), ".k-picker-create") {
		t.Errorf("kit.css has no .k-picker-create: %v", err)
	}
	// Its display would beat the hidden attribute, which then shows the
	// link beside the box, squeezing it.
	if !strings.Contains(string(css), ".k-picker-create[hidden] {\n  display: none;") {
		t.Error("kit.css does not hide a hidden create link")
	}
}

// A picker of several values is as tall as a plain input: its field's
// padding and its input's add up to a plain input's.
func TestPickerMultipleHeight(t *testing.T) {
	css, err := os.ReadFile("web/kit.css")
	if err != nil {
		t.Fatal(err)
	}
	src := string(css)
	for _, want := range []string{
		"input,\nselect,\ntextarea {\n  max-width: 100%;\n  padding: 0.5rem 0.7rem;",
		".k-picker-field {\n  display: flex;\n  flex: 1 1 auto;\n  flex-wrap: wrap;\n  align-items: center;\n  gap: 0.3rem;\n  min-width: 0;\n  padding: 0.25rem 0.4rem;",
		"  margin: 0;\n  padding: 0.25rem 0.3rem;",
	} {
		if !strings.Contains(src, want) {
			t.Errorf("kit.css lacks %q: the paddings no longer add up", want)
		}
	}
}
