package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// Starred rows and the entity preview, the logic that needs no page, run in
// node: the rows sources mark starred, once each and none hidden, and what
// <kigumi-entity-ref> asks and keeps.
func TestPickerStarredHelpers(t *testing.T) {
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
const it = (value, starred) => (starred ? { value, label: value, starred: true } : { value, label: value });

// starredRows: in the order the sources are written, each in its own; once each; none chosen; only starred: true.
{
  const a = { items: [it("a1", true), it("a2"), it("x", true)] };
  const b = { items: [it("b1", true), it("x", true), { value: "b2", label: "b2", starred: "yes" }] };
  assert.deepEqual(p.starredRows([a, null, b], new Set(["a1"])).map((r) => [r.item.value, r.source]), [["x", 0], ["b1", 2]]);
  assert.deepEqual(p.starredRows([]), []);
}

// entityPreview: one lookup per source and ref, as the user, through the transport; missing, refused or no answer is null.
{
  const asked = [];
  const answers = {
    "component:default/pay": { items: [{ value: "component:default/pay", label: "Pay", detail: [{ label: "Owner", value: "Team A" }] }] },
    "component:default/hidden": { items: [{ value: "component:default/hidden", missing: true }] },
    "component:default/other": { items: [{ value: "component:default/nope", label: "Nope" }] },
  };
  p.configurePicker({
    get: async (path) => {
      asked.push(path);
      const ref = new URL(path, "http://x").searchParams.get("value");
      if (ref === "component:default/down") throw new TypeError("network");
      if (ref === "component:default/refused") return new Response("{}", { status: 403 });
      return new Response(JSON.stringify(answers[ref] ?? { items: [] }), { status: 200 });
    },
  });
  assert.equal((await p.entityPreview("catalog/entity", "component:default/pay")).label, "Pay");
  assert.equal((await p.entityPreview("catalog/entity", "component:default/pay")).label, "Pay");
  assert.deepEqual(asked, ["/api/_cap/picker.v1@catalog/pickers/entity/values?value=component%3Adefault%2Fpay"]);
  for (const ref of ["component:default/hidden", "component:default/other", "component:default/down", "component:default/refused", "component:default/none"]) {
    assert.equal(await p.entityPreview("catalog/entity", ref), null, ref);
  }
  await p.entityPreview("cat2/entity", "component:default/pay");
  assert.equal(asked.at(-1), "/api/_cap/picker.v1@cat2/pickers/entity/values?value=component%3Adefault%2Fpay");
  // Neither a ref that is not one nor a source that is not one is asked.
  const before = asked.length;
  for (const [source, ref] of [["catalog/entity", "pay"], ["catalog/entity", "a:b/c,d"], ["catalog/entity", "a:b/c/d"], ["nope", "component:default/pay"], ["../x/y", "component:default/pay"]]) {
    assert.equal(await p.entityPreview(source, ref), null, source + " " + ref);
  }
  assert.equal(asked.length, before);
}
`
	file := filepath.Join(dir, "check.mjs")
	if err := os.WriteFile(file, []byte(script), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command(n, file).CombinedOutput(); err != nil {
		t.Errorf("starred helpers: %v\n%s", err, out)
	}
}

// The wiring, checked in the source as the page is not run here: the list
// draws the starred rows first, under Starred, and the recents without
// them; one card previews the picker's marked row and an entity ref; the
// card hides on Escape and when the focus or the pointer leaves.
func TestPickerStarredWiring(t *testing.T) {
	b, err := os.ReadFile("web/picker.js")
	if err != nil {
		t.Fatal(err)
	}
	src := string(b)
	body := func(start string) string {
		t.Helper()
		i := strings.Index(src, start)
		if i < 0 {
			t.Fatalf("no %s in web/picker.js", start)
		}
		j := strings.Index(src[i:], "\n  }\n")
		return src[i : i+j]
	}
	render := body("  #render() {")
	for _, want := range []string{
		"starredRows(answers, chosen)",
		"!starredValues.has(it.value)",
		"const hide = new Set([...starredValues,",
		"const lead = (starred.length ? 1 : 0) + (shown.length ? 1 : 0);",
		"STRINGS.starred",
	} {
		if !strings.Contains(render, want) {
			t.Errorf("#render lacks %s", want)
		}
	}
	// Starred, then Recent, then the rest.
	if i, j, k := strings.Index(render, "STRINGS.starred"), strings.Index(render, "STRINGS.recent"), strings.Index(render, "sections.push(...parts)"); !(i < j && j < k) {
		t.Error("#render does not draw Starred, Recent, then the rest")
	}
	if !strings.Contains(src, `starred: "Starred",`) {
		t.Error("Starred is not in STRINGS")
	}
	if !strings.Contains(body("  #showPreview(it) {"), "previewCard(it)") {
		t.Error("the picker's preview is not previewCard")
	}
	show := body("  async #show(by) {")
	for _, want := range []string{"entityPreview(", "previewCard(it, {", `role: "tooltip"`, `"aria-describedby"`, `document.addEventListener("keydown", this.#onKey, true)`} {
		if !strings.Contains(show, want) {
			t.Errorf("<kigumi-entity-ref> #show lacks %s", want)
		}
	}
	for _, want := range []string{`this.addEventListener("focusin"`, `this.addEventListener("focusout"`, `this.addEventListener("pointerleave"`, `e.key !== "Escape"`} {
		if !strings.Contains(src, want) {
			t.Errorf("<kigumi-entity-ref> lacks %s", want)
		}
	}
	if !strings.Contains(src, `customElements.define("kigumi-entity-ref", KigumiEntityRef)`) {
		t.Error("picker.js does not define <kigumi-entity-ref>")
	}
	// The sandbox's kit draws it as the page's own element.
	kit, err := os.ReadFile("../catalog/web/ext/kit.js")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(kit), `const ENTITY_REF = "kigumi-entity-ref";`) || !strings.Contains(string(kit), "tag === ENTITY_REF") {
		t.Error("catalog/web/ext/kit.js does not allow <kigumi-entity-ref>")
	}
}

// The attributes table of <kigumi-entity-ref> in the docs is the list the
// element reads: every one documented, none documented it does not read.
func TestEntityRefAttributesDocumented(t *testing.T) {
	src, err := os.ReadFile("web/picker.js")
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`export const ENTITY_REF_ATTRS = \[(.*?)\];`).FindSubmatch(src)
	if m == nil {
		t.Fatal("picker.js has no `export const ENTITY_REF_ATTRS = [...]`")
	}
	var attrs []string
	for _, q := range regexp.MustCompile(`"([a-z-]+)"`).FindAllSubmatch(m[1], -1) {
		attrs = append(attrs, string(q[1]))
		if !strings.Contains(string(src), `this.getAttribute("`+string(q[1])+`")`) {
			t.Errorf("<kigumi-entity-ref> does not read %s", q[1])
		}
	}
	doc, err := os.ReadFile("docs/plugin-pages.md")
	if err != nil {
		t.Fatal(err)
	}
	_, rest, ok := strings.Cut(string(doc), "## `<kigumi-entity-ref>`")
	if !ok {
		t.Fatal("docs/plugin-pages.md has no <kigumi-entity-ref> section")
	}
	section, _, _ := strings.Cut(rest, "\n## ")
	var documented []string
	for _, m := range attrRowRE.FindAllStringSubmatch(section, -1) {
		documented = append(documented, m[1])
	}
	if !slices.Equal(attrs, documented) {
		t.Errorf("ENTITY_REF_ATTRS %v, documented %v", attrs, documented)
	}
	// The guide's examples give it only those, and a ref in full.
	n := 0
	for _, b := range guideBlocks(t, "ui-shell") {
		for _, m := range entityRefTagRE.FindAllStringSubmatch(b.text, -1) {
			n++
			for a, v := range htmlAttrs(m[1]) {
				if !slices.Contains(attrs, a) {
					t.Errorf("line %d: <kigumi-entity-ref> has %s", b.line, a)
				}
				if a == "ref" && !regexp.MustCompile(`^[a-z0-9.-]+:[a-z0-9._-]+/[^\s/,]+$`).MatchString(v) {
					t.Errorf("line %d: ref %q is not a full ref", b.line, v)
				}
			}
		}
	}
	if n == 0 {
		t.Error("no <kigumi-entity-ref> in the guide's html")
	}
}

var entityRefTagRE = regexp.MustCompile(`<kigumi-entity-ref(\s[^>]*)?>`)
