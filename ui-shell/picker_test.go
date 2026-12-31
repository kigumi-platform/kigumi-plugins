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

// The picker is its own module: served next to shell.js, with the type a
// module script needs, and loaded by the shell.
func TestPickerModuleServed(t *testing.T) {
	s := newTestServer(t)
	if rec := do(s, "PUT", "/_kigumi/config", `{}`); rec.Code != 204 {
		t.Fatalf("config: %d %s", rec.Code, rec.Body)
	}
	rec := do(s, "GET", "/_kigumi/cap/ui.v1/picker.js", "")
	if rec.Code != 200 {
		t.Fatalf("picker.js: %d %s", rec.Code, rec.Body)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "text/javascript; charset=utf-8" {
		t.Errorf("picker.js content type %q", ct)
	}
	if !strings.Contains(rec.Body.String(), `customElements.define("kigumi-picker"`) {
		t.Error("picker.js does not define <kigumi-picker>")
	}
	shell := do(s, "GET", "/_kigumi/cap/ui.v1/shell.js", "").Body.String()
	if !strings.Contains(shell, `import "./picker.js";`) {
		t.Error("shell.js does not load picker.js")
	}
	if strings.Contains(shell, "kigumi-picker") {
		t.Error("shell.js still has picker code")
	}
}

var (
	attrsRE    = regexp.MustCompile(`(?s)export const ATTRS = \[(.*?)\];`)
	attrRowRE  = regexp.MustCompile("(?m)^\\| `([a-z-]+)` \\|")
	pickerHead = "## `<kigumi-picker>`"
)

func pickerAttrs(t *testing.T) []string {
	t.Helper()
	src, err := os.ReadFile("web/picker.js")
	if err != nil {
		t.Fatal(err)
	}
	m := attrsRE.FindSubmatch(src)
	if m == nil {
		t.Fatal("picker.js has no `export const ATTRS = [...]`")
	}
	var attrs []string
	for _, q := range regexp.MustCompile(`"([a-z-]+)"`).FindAllSubmatch(m[1], -1) {
		attrs = append(attrs, string(q[1]))
	}
	if !strings.Contains(string(src), "new Set([...ATTRS,") {
		t.Error("picker.js: the attributes that are not parameters must be built from ATTRS")
	}
	return attrs
}

// The attributes table of <kigumi-picker> is in the pickers guide, and is the
// list the element observes and does not send as parameters: every one
// documented, none documented that the element does not have.
// docs/plugin-pages.md sends its readers there.
func TestPickerAttributesDocumented(t *testing.T) {
	attrs := pickerAttrs(t)
	page, err := os.ReadFile("docs/plugin-pages.md")
	if err != nil {
		t.Fatal(err)
	}
	_, rest, ok := strings.Cut(string(page), pickerHead)
	if !ok {
		t.Fatal("docs/plugin-pages.md has no " + pickerHead + " section")
	}
	section, _, _ := strings.Cut(rest, "\n## ")
	if !strings.Contains(section, "(../"+pickersGuide+"#attributes)") {
		t.Errorf("the picker section of docs/plugin-pages.md does not link to the attributes in %s", pickersGuide)
	}
	guide, err := os.ReadFile(pickersGuide)
	if err != nil {
		t.Fatal(err)
	}
	_, rest, ok = strings.Cut(string(guide), "\n### Attributes\n")
	if !ok {
		t.Fatal(pickersGuide + " has no Attributes section")
	}
	section, _, _ = strings.Cut(rest, "\n### ")
	_, table, ok := strings.Cut(section, "| Attribute | Meaning |")
	if !ok {
		t.Fatal("no attributes table in the Attributes section")
	}
	var documented []string
	for _, m := range attrRowRE.FindAllStringSubmatch(table, -1) {
		documented = append(documented, m[1])
	}
	for _, a := range attrs {
		if !slices.Contains(documented, a) {
			t.Errorf("attribute %q of picker.js is not in the docs table", a)
		}
	}
	for _, a := range documented {
		if !slices.Contains(attrs, a) {
			t.Errorf("attribute %q is in the docs table, not in picker.js ATTRS", a)
		}
	}
}

func node(t *testing.T) string {
	t.Helper()
	p, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	return p
}

// The scripts parse; they are copied as .mjs because they are modules.
func TestScriptsParse(t *testing.T) {
	n := node(t)
	dir := t.TempDir()
	for _, f := range []string{"picker.js", "pager.js", "chart.js", "bar.js", "redraw.js", "time.js", "highlight.js", "popups.js", "badges.js", "shell.js"} {
		b, err := os.ReadFile(filepath.Join("web", f))
		if err != nil {
			t.Fatal(err)
		}
		p := filepath.Join(dir, strings.TrimSuffix(f, ".js")+".mjs")
		if err := os.WriteFile(p, b, 0o600); err != nil {
			t.Fatal(err)
		}
		if out, err := exec.Command(n, "--check", p).CombinedOutput(); err != nil {
			t.Errorf("node --check %s: %v\n%s", f, err, out)
		}
	}
}

// The helpers that need no page, run in node: parsing values, marking
// matches, recents, the kinds' icons and the links a preview may open.
func TestPickerHelpers(t *testing.T) {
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
assert.deepEqual(p.parseValues(" a, b ,,a,c "), ["a", "b", "c"]);
assert.deepEqual(p.parseValues(""), []);
assert.deepEqual(p.parseValues(null), []);
assert.equal(p.joinValues(["a", "b"]), "a,b");
assert.equal(p.clampInt("99", 1, 50, 10), 50);
assert.equal(p.clampInt("0", 1, 50, 10), 1);
assert.equal(p.clampInt("x", 1, 50, 10), 10);
assert.equal(p.clampInt(null, 1, 50, 10), 10);
assert.deepEqual(p.markParts("Team Alpha", "alp"), [{ text: "Team ", hit: false }, { text: "Alp", hit: true }, { text: "ha", hit: false }]);
assert.deepEqual(p.markParts("abc", ""), [{ text: "abc", hit: false }]);
assert.deepEqual(p.markParts("a<b>c", "<b>"), [{ text: "a", hit: false }, { text: "<b>", hit: true }, { text: "c", hit: false }]);
assert.equal(p.markParts("foo bar", "bar foo").filter((x) => x.hit).map((x) => x.text).join("|"), "foo|bar");
assert.equal(p.shownName("group:default/dev", "Dev"), "Dev");
assert.equal(p.shownName("group:payments/dev", "Dev"), "Dev (payments/dev)");
assert.equal(p.shownName("notificationpolicy.notify.kigumi:payments/dev", "payments/dev"), "payments/dev");
assert.equal(p.shownName("https://example.com/a", "A"), "A");
assert.equal(p.shownName("ap-northeast-1", "Tokyo"), "Tokyo");
assert.equal(p.kindIcon("Component"), "box");
assert.equal(p.kindIcon("Groups"), "users");
assert.equal(p.kindIcon("Recent"), "");
assert.equal(p.safeHref("/catalog/x"), "/catalog/x");
assert.equal(p.safeHref("https://x.test/a"), "https://x.test/a");
assert.equal(p.safeHref("//evil.test"), "");
assert.equal(p.safeHref("/\\evil.test"), "");
assert.equal(p.safeHref("javascript:alert(1)"), "");
assert.deepEqual(p.pushRecent(["a", "b"], "b"), ["b", "a"]);
assert.equal(p.pushRecent("abcdefghij".split(""), "z").length, 8);
assert.equal(p.recentsKey("user:default/ana", "source:catalog/entity", new URLSearchParams("kind=User&a=1")),
  "kigumi.picker.recent:user:default/ana:source:catalog/entity?a=1&kind=User");
assert.equal(p.fill("At most {n}", { n: 3 }), "At most 3");
assert.ok(p.ATTRS.includes("allow-custom"));
assert.ok(p.ATTRS.includes("depends"));
assert.deepEqual(p.dependNames(" TEAM  ENV TEAM\n"), ["TEAM", "ENV"]);
assert.deepEqual(p.dependNames(null), []);
assert.deepEqual(p.dependNames(""), []);
// A control that is not there is sent as empty, as an empty one is; a value keeps its commas and equal signs.
assert.deepEqual(p.dependValues(["TEAM", "ENV", "X"], (n) => ({ TEAM: "group:default/a,group:default/b", ENV: "" })[n]), ["TEAM=group:default/a,group:default/b", "ENV=", "X="]);
assert.deepEqual(p.dependValues([], () => "x"), []);
assert.deepEqual(p.dependValues(["A"], () => "k=v"), ["A=k=v"]);

// A configured transport is what the picker uses, key by key.
const asked = [];
p.configurePicker({
  get: async (path) => {
    asked.push(path);
    return new Response(JSON.stringify({ items: [{ name: "user", source: "catalog/entity" }, { name: 5 }] }), { status: 200 });
  },
  sub: async () => "user:default/ana",
  recents: { read: async () => ["a", "", 5, "b", "c", "d", "e", "f", "g", "h", "i"] },
  bogus: () => assert.fail("unknown keys are ignored"),
});
assert.deepEqual([...(await p.loadNamedPickers()).keys()], ["user"]);
await p.loadNamedPickers();
assert.deepEqual(asked, ["/_kigumi/pickers"]);
assert.equal(await p.currentSub(), "user:default/ana");
assert.deepEqual(await p.readRecents("k"), ["a", "b", "c", "d", "e", "f", "g", "h"]);

// Configuring again forgets the named pickers asked for, and keeps the keys it does not name.
p.configurePicker({ recents: { read: async () => "not a list" } });
await p.loadNamedPickers();
assert.equal(asked.length, 2);
assert.equal(await p.currentSub(), "user:default/ana");
assert.deepEqual(await p.readRecents("k"), []);

// A transport that fails, or answers with nonsense, gives no sub, no recents and no named pickers.
p.configurePicker({
  get: async () => {
    throw new TypeError("network");
  },
  sub: async () => 42,
  recents: {
    read: async () => {
      throw new Error("storage");
    },
  },
});
assert.equal((await p.loadNamedPickers()).size, 0);
assert.equal(await p.currentSub(), "");
assert.deepEqual(await p.readRecents("k"), []);
`
	file := filepath.Join(dir, "check.mjs")
	if err := os.WriteFile(file, []byte(script), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command(n, file).CombinedOutput(); err != nil {
		t.Errorf("helpers: %v\n%s", err, out)
	}
}

// Several sources in one field, the logic that needs no page, run in node:
// merging the answers in the order the sources are written, naming values
// from several lookups, the key recents are kept under, a source's time limit
// (with a clock of the test's own) and what a source element asks for.
func TestPickerSourcesHelpers(t *testing.T) {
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
const it = (value, group) => (group === undefined ? { value, label: value } : { value, label: value, group });

// mergeSections: the sources in the order they are written, each one's rows in its order, under group else heading.
{
  const a = { label: "A", heading: "Components", items: [it("a2"), it("a1", "Team"), it("a3")] };
  const b = { label: "B", heading: "", items: [it("b1")] };
  const { parts, headed } = p.mergeSections([a, b], { other: "Suggestions" });
  assert.equal(headed, true);
  assert.deepEqual(parts.map((x) => [x.kind, x.title, x.source, x.items.map((i) => i.value)]), [
    ["rows", "Components", 0, ["a2", "a3"]],
    ["rows", "Team", 0, ["a1"]],
    ["rows", "Suggestions", 1, ["b1"]],
  ]);
  // The order of the sources is the order of the parts, whoever answered first.
  assert.deepEqual(p.mergeSections([b, a], { other: "S" }).parts.map((x) => x.source), [0, 1, 1]);
}
// One section needs no heading; recents before it make two.
{
  const one = p.mergeSections([{ label: "A", heading: "H", items: [it("x")] }], { other: "S" });
  assert.equal(one.headed, false);
  assert.equal(one.parts[0].title, "");
  assert.equal(p.mergeSections([{ label: "A", heading: "H", items: [it("x")] }], { other: "S", lead: 1 }).parts[0].title, "H");
}
// What is hidden (chosen, in recents) is left out, and a source left with no row says its sentence.
{
  const { parts } = p.mergeSections([{ label: "A", items: [it("x")], notice: "Choose Team first" }, { label: "B", items: [it("y")], notice: "ignored" }], { hide: new Set(["x"]), other: "S" });
  assert.deepEqual(parts.map((x) => [x.kind, x.text ?? x.items.map((i) => i.value).join()]), [["notice", "Choose Team first"], ["rows", "y"]]);
}
// A source that failed shows one line, at its place, after the rows it had; the others still show.
{
  const { parts } = p.mergeSections([{ label: "A", items: [it("a")] }, { label: "GitHub", items: [], failed: true }, { label: "C", items: [it("c")] }], { other: "S" });
  assert.deepEqual(parts.map((x) => [x.kind, x.source, x.label ?? ""]), [["rows", 0, ""], ["unavailable", 1, "GitHub"], ["rows", 2, ""]]);
}
assert.deepEqual(p.mergeSections([], {}).parts, []);

// lookupMerge: the first that has the value not missing wins, in the order given; missing only when all say so.
{
  const A = new Map([["v", { value: "v", label: "from A" }], ["w", { value: "w", missing: true }], ["m", { value: "m", missing: true }]]);
  const B = new Map([["v", { value: "v", label: "from B" }], ["w", { value: "w", label: "w in B" }], ["m", { value: "m", missing: true }]]);
  const got = p.lookupMerge([0, 1, 2], [A, B, null]);
  assert.equal(got.get("v").label, "from A");
  assert.equal(got.get("w").label, "w in B");
  assert.equal(got.get("m").missing, true);
  assert.equal(got.has("zz"), false);
  assert.equal(p.lookupMerge([1, 0], [A, B]).get("v").label, "from B");
  assert.equal(p.lookupMerge([0, 1], [null, null]).size, 0);
}

// sourcesKey: one source keeps its own key; several are one set, whatever order they are written in.
{
  const x = { id: "source:catalog/entity", params: new URLSearchParams("kind=Component&a=1") };
  const y = { id: "name:github-repos", params: new URLSearchParams() };
  const one = p.sourcesKey([x]);
  assert.equal(p.recentsKey("u", one.id, one.params), p.recentsKey("u", x.id, x.params));
  const k1 = p.sourcesKey([x, y]), k2 = p.sourcesKey([y, { ...x, params: new URLSearchParams("a=1&kind=Component") }]);
  assert.equal(p.recentsKey("u", k1.id, k1.params), p.recentsKey("u", k2.id, k2.params));
  const k3 = p.sourcesKey([x, { id: "name:other", params: new URLSearchParams() }]);
  assert.notEqual(p.recentsKey("u", k1.id, k1.params), p.recentsKey("u", k3.id, k3.params));
  const k4 = p.sourcesKey([{ ...x, params: new URLSearchParams("kind=System") }, y]);
  assert.notEqual(p.recentsKey("u", k1.id, k1.params), p.recentsKey("u", k4.id, k4.params));
}

// fetchSource: the answer, a status, and a time limit on the injected clock.
{
  const json = (status, body) => async () => new Response(JSON.stringify(body), { status });
  assert.deepEqual(await p.fetchSource(json(200, { items: [] }), "/x", undefined), { ok: true, body: { items: [] } });
  const bad = await p.fetchSource(json(403, {}), "/x", undefined);
  assert.equal(bad.ok, false);
  assert.equal(bad.status, 403);
  let fire;
  const cleared = [];
  const clock = { timeout: 5000, setTimer: (fn, ms) => ((fire = fn), assert.equal(ms, 5000), 7), clearTimer: (t) => cleared.push(t) };
  // A source that never answers, even one that ignores its signal, is let go when the time is up.
  const hang = () => new Promise(() => {});
  const pending = p.fetchSource(hang, "/x", undefined, clock);
  fire();
  const timed = await pending;
  assert.equal(timed.ok, false);
  assert.equal(timed.timedOut, true);
  assert.equal(timed.aborted, false);
  assert.deepEqual(cleared, [7]);
  // One that answers in time is not cut off, and its timer is cleared.
  cleared.length = 0;
  assert.equal((await p.fetchSource(json(200, {}), "/x", undefined, clock)).ok, true);
  assert.deepEqual(cleared, [7]);
  // The caller's own abort is not the source's failure.
  const ac = new AbortController();
  const gone = p.fetchSource(hang, "/x", ac.signal, clock);
  ac.abort();
  const r = await gone;
  assert.equal(r.aborted, true);
  assert.equal(r.timedOut, false);
  // No time limit with 0.
  let armed = false;
  await p.fetchSource(json(200, {}), "/x", undefined, { timeout: 0, setTimer: () => (armed = true) });
  assert.equal(armed, false);
  // Nothing that is not JSON is taken for an answer.
  assert.equal((await p.fetchSource(async () => new Response("nope", { status: 200 }), "/x", undefined)).ok, false);
}

// sourceTarget: a source element's own attributes are not parameters; name takes none.
{
  p.configurePicker({ get: async () => new Response(JSON.stringify({ items: [{ name: "repos", source: "github/repos", params: { org: ["a", "b"] } }] }), { status: 200 }) });
  const own = new Set(p.SOURCE_ATTRS);
  const t = await p.sourceTarget([["source", "catalog/entity"], ["label", "Components"], ["kind", "component"], ["data-x", "1"], ["aria-label", "y"]], new Set([...own, "class"]));
  assert.equal(t.source, "catalog/entity");
  assert.deepEqual([...t.params], [["kind", "component"]]);
  assert.equal(t.id, "source:catalog/entity");
  const named = await p.sourceTarget([["name", "repos"], ["label", "Repos"]], own);
  assert.equal(named.source, "github/repos");
  assert.equal(named.params.get("org"), "a,b");
  assert.equal(named.id, "name:repos");
  assert.equal(await p.sourceTarget([["name", "nope"]], own), null);
  const warned = [];
  const warn = console.warn;
  console.warn = (m) => warned.push(m);
  assert.equal(await p.sourceTarget([["name", "repos"], ["source", "a/b"]], own), null);
  console.warn = warn;
  assert.equal(warned.length, 1);
}
`
	file := filepath.Join(dir, "check.mjs")
	if err := os.WriteFile(file, []byte(script), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command(n, file).CombinedOutput(); err != nil {
		t.Errorf("sources helpers: %v\n%s", err, out)
	}
}

// The wiring of several sources, checked in the source as the page is not run
// here: every source is asked in one go with its own cursor, a failure is a
// line and not an end of the list, and lookup asks them all.
func TestPickerSourcesWiring(t *testing.T) {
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
	search := body("async #search(")
	for _, want := range []string{"Promise.all(sources.map(", "fetchSource(", "SOURCE_TIMEOUT", "was[i].next", `params.set("cursor", was[i].next)`, "this.#endpoints()"} {
		if !strings.Contains(search, want) {
			t.Errorf("#search lacks %s", want)
		}
	}
	if !strings.Contains(body("async #lookup("), "lookupMerge(") || !strings.Contains(body("async #lookup("), "sources.map(") {
		t.Error("#lookup does not ask every source and merge the answers")
	}
	if !strings.Contains(body("  #render() {"), "mergeSections(") || !strings.Contains(src, "STRINGS.unavailable") {
		t.Error("#render does not draw the sources with mergeSections and the unavailable line")
	}
	if !strings.Contains(src, "new Set([...SOURCE_ATTRS, ...GLOBAL_ATTRS])") || !strings.Contains(src, "sourceTarget(attrs, SOURCE_OWN)") {
		t.Error("a source element's own attributes (name, source, label) are not kept from its parameters")
	}
	// The kit of the catalog's extensions mirrors the children too, or a
	// picker drawn on the page would have no sources.
	kit, err := os.ReadFile("../catalog/web/ext/kit.js")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(kit), `const PICKER_SOURCE = "kigumi-picker-source";`) || !strings.Contains(string(kit), "tag === PICKER_SOURCE") {
		t.Error("catalog/web/ext/kit.js does not allow <kigumi-picker-source>")
	}
	if !strings.Contains(src, `unavailable: "{label} is unavailable"`) {
		t.Error("the unavailable sentence is not in STRINGS")
	}
	if !strings.Contains(src, `c.localName === "kigumi-picker-source"`) || !strings.Contains(src, "name and source of the picker are ignored") {
		t.Error("the picker does not read its source children, or does not warn that its own name and source are ignored")
	}
}

// replaceChildren and append draw null as the text "null": every call in
// picker.js that may pass one filters it out first.
func TestPickerNoNullChildren(t *testing.T) {
	b, err := os.ReadFile("web/picker.js")
	if err != nil {
		t.Fatal(err)
	}
	src := string(b)
	for _, call := range []string{".replaceChildren(", ".append("} {
		for i := 0; ; {
			j := strings.Index(src[i:], call)
			if j < 0 {
				break
			}
			start := i + j
			// own is the call's arguments less those of calls nested in
			// them, such as h(), which drops null itself.
			end, depth, own := start+len(call), 1, []byte{}
			for ; end < len(src) && depth > 0; end++ {
				switch src[end] {
				case '(':
					depth++
				case ')':
					depth--
				}
				if depth == 1 {
					own = append(own, src[end])
				}
			}
			args := src[start:end]
			if strings.Contains(string(own), ": null") && !strings.Contains(args, ".filter(Boolean)") {
				line := strings.Count(src[:start], "\n") + 1
				t.Errorf("web/picker.js:%d: %s may pass null", line, strings.TrimSuffix(call, "("))
			}
			i = end
		}
	}
}

// Recent values are offered as the provider answers them now, in full, not
// rebuilt from the label the picker remembers, which has no detail, badges
// or link and keeps a row the user may no longer pick.
func TestPickerRecentsLookedUpWhole(t *testing.T) {
	b, err := os.ReadFile("web/picker.js")
	if err != nil {
		t.Fatal(err)
	}
	src := string(b)
	i := strings.Index(src, "async #recents(")
	j := strings.Index(src[i:], "\n  }\n")
	if i < 0 || j < 0 {
		t.Fatal("no #recents in web/picker.js")
	}
	if body := src[i : i+j]; !strings.Contains(body, "this.#lookup(values, signal)") {
		t.Errorf("#recents does not look up every recent value:\n%s", body)
	}
	// A recent is a shortcut: one lookup says missing, or not offered or
	// allowed here, is left out rather than offered to be refused.
	if body := src[i : i+j]; !strings.Contains(body, `if (it?.missing || typeof it?.disabled === "string") continue;`) {
		t.Errorf("#recents offers a recent lookup disables:\n%s", body)
	}
}

// The network, the shell's user and the browser's storage are reached from
// the default transport only, so a sandbox that replaces it replaces them all.
func TestPickerOneTransport(t *testing.T) {
	b, err := os.ReadFile("web/picker.js")
	if err != nil {
		t.Fatal(err)
	}
	src := string(b)
	const start, end = "// ---- the default transport (start) ----", "// ---- the default transport (end) ----"
	i, j := strings.Index(src, start), strings.Index(src, end)
	if i < 0 || j < i {
		t.Fatal("web/picker.js lacks the default transport markers")
	}
	outside := src[:i] + src[j:]
	for _, use := range []string{"fetch(", "localStorage", "sessionStorage", "kigumi-shell", "XMLHttpRequest", "/_kigumi/ui/icons.svg"} {
		if strings.Contains(outside, use) {
			t.Errorf("web/picker.js uses %s outside the default transport", use)
		}
	}
	for _, use := range []string{"fetch(", "localStorage", "kigumi-shell", "/_kigumi/ui/icons.svg"} {
		if !strings.Contains(src[i:j], use) {
			t.Errorf("the default transport does not use %s", use)
		}
	}
}

// A row that is a group, such as a folder, searches in it when it is chosen,
// and is never taken as a value.
func TestPickerOpensGroups(t *testing.T) {
	b, err := os.ReadFile("web/picker.js")
	if err != nil {
		t.Fatal(err)
	}
	_, pick, _ := strings.Cut(string(b), "\n  #pick(i) {")
	group, _, ok := strings.Cut(pick, "#add(")
	if !ok || !strings.Contains(group, `if (typeof it.search === "string" && it.search) {`) || !strings.Contains(group, `dispatchEvent(new Event("input"`) {
		t.Error("#pick does not search in a group before it takes a value")
	}
}

// A row the provider marks disabled cannot be picked, whether by click or by
// Enter (both go through #pick), and a value the user kept that lookup marks
// disabled is drawn as one that cannot be used, as a chip and as a single
// value's label: these are checked in the source, as the page is not run here.
func TestPickerDisabled(t *testing.T) {
	b, err := os.ReadFile("web/picker.js")
	if err != nil {
		t.Fatal(err)
	}
	src := string(b)
	pick := src[strings.Index(src, "  #pick(i) {"):]
	pick = pick[:strings.Index(pick, "\n  }\n")]
	if !strings.Contains(pick, `if (typeof it.disabled === "string") {`) || strings.Index(pick, "it.disabled") > strings.Index(pick, "#add(") {
		t.Error("#pick does not refuse a disabled row before it takes the value")
	}
	for _, via := range []string{"this.#pick(this.#active)", "this.#pick(Number(li.dataset.i))"} {
		if !strings.Contains(src, via) {
			t.Errorf("picker.js has no %s: a way to pick that the disabled check may not cover", via)
		}
	}
	if n := strings.Count(src, "this.#pick("); n != 2 {
		t.Errorf("%d callers of #pick, two (Enter and click) are known to be covered", n)
	}
	if !strings.Contains(src, `info.disabled = it.disabled`) || !strings.Contains(src, "STRINGS.notAllowed") {
		t.Error("a kept value that lookup marks disabled is not drawn as one that cannot be used")
	}
	if strings.Count(src, "STRINGS.notAllowed") < 2 || !strings.Contains(src, `"aria-disabled": why ? "true" : null`) {
		t.Error("the chip, the single value's label and the row must all say a disabled value is not allowed")
	}
}

// A row the provider marks limited, which the user may only find, says so in
// text, as a row, in its preview, as a chip and as a single value's label,
// and stays a row that may be picked. Checked in the source, as the page is
// not run here.
func TestPickerLimited(t *testing.T) {
	b, err := os.ReadFile("web/picker.js")
	if err != nil {
		t.Fatal(err)
	}
	src := string(b)
	// part is the method, or function, that starts with start.
	part := func(start string) string {
		p := src[strings.Index(src, start):]
		end := "\n" + start[:len(start)-len(strings.TrimLeft(start, " "))] + "}\n"
		return p[:strings.Index(p, end)]
	}
	for start, want := range map[string]string{
		"  #row(it, i, q) {": `it.limited === true ? h("span", { class: "k-badge", title: STRINGS.limitedWhy }, STRINGS.limited)`,
		"export function previewCard(it, { open = true, full = false } = {}) {": `limited ? h("p", { class: "k-picker-why" }, STRINGS.limitedWhy)`,
		"  #drawChips() {":      `info?.limited ? h("span", { class: "k-picker-chip-note", title: STRINGS.limitedWhy }, STRINGS.limited)`,
		"  #showLabel() {":      `info.limited ? h("span", { class: "k-picker-chip-note", title: STRINGS.limitedWhy }, STRINGS.limited)`,
		"function infoOf(it) {": `if (it.limited === true) info.limited = true;`,
	} {
		if !strings.Contains(part(start), want) {
			t.Errorf("%s lacks %s", strings.TrimSpace(start), want)
		}
	}
	// The card, the rows' and <kigumi-entity-ref>'s, has something to show
	// for a limited row that has nothing else.
	if !strings.Contains(part("export function previewCard(it, { open = true, full = false } = {}) {"), "!limited &&") {
		t.Error("previewCard shows no card for a limited row with nothing else")
	}
	if !strings.Contains(part("  #showLabel() {"), "!info.limited &&") {
		t.Error("#showLabel hides a limited value's label, and so that it is limited")
	}
	if strings.Contains(part("  #pick(i) {"), "limited") {
		t.Error("#pick treats a limited row otherwise: it may be picked")
	}
	for _, key := range []string{"limited:", "limitedWhy:"} {
		if !strings.Contains(src[:strings.Index(src, "};")], "  "+key+" ") {
			t.Errorf("STRINGS has no %s", key)
		}
	}
}

// A locked picker, such as a form field filled in for the entity the form is
// for, keeps showing its value's name when focused, as a ref is all that is
// typed there, and looks disabled while its input stays enabled, so forms
// send it. The page is not run here, so these are checked in the source.
func TestPickerLockedLooksLocked(t *testing.T) {
	b, err := os.ReadFile("web/picker.js")
	if err != nil {
		t.Fatal(err)
	}
	src := string(b)
	show := src[strings.Index(src, "  #showLabel() {"):]
	show = show[:strings.Index(show, "\n  }\n")]
	if !strings.Contains(show, "(this.#focused && !this.#locked)") {
		t.Error("#showLabel hides a locked picker's name when it is focused")
	}
	css, err := os.ReadFile("web/kit.css")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"kigumi-picker[readonly] > input,", "kigumi-picker[readonly] > .k-picker-display,", "kigumi-picker[readonly] > .k-picker-field {"} {
		if !strings.Contains(string(css), want) {
			t.Errorf("kit.css lacks %q: a read-only picker does not look locked", want)
		}
	}
}

// What a picker depends on goes with every request, the suggestions and the
// lookup alike (recents are looked up, so they too), and not into the key its
// recents are kept under; a change in one of them re-asks about the chosen
// values and removes those no longer offered, saying so; a notice is shown in
// place of rows. The page is not run here, so these are checked in the source.
func TestPickerDepends(t *testing.T) {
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
	for _, fn := range []string{"async #lookup(", "async #search("} {
		if !strings.Contains(body(fn), `.append("values", d)`) || !strings.Contains(body(fn), "of ep.values") {
			t.Errorf("%s does not send the values of what the picker depends on", fn)
		}
	}
	if !strings.Contains(body("  #endpoint("), "values: this.#dependValues()") {
		t.Error("#endpoint does not read what the picker depends on")
	}
	if strings.Contains(src, "recentsKey(sub, id, params, ") || strings.Contains(src, "recentsKey(sub, id, ep.values") || strings.Count(src, "recentsKey(sub, id, params)") != 1 || !strings.Contains(body("async #recentsKey("), "sourcesKey(targets)") {
		t.Error("recents are kept per the picker's parameters alone, not the values it depends on")
	}
	re := body("async #revalidate(")
	for _, want := range []string{"this.#lookup(chosen)", "it.missing", `typeof it.disabled === "string"`, "this.#dropped(gone)", "this.#search(this.#focusText())"} {
		if !strings.Contains(re, want) {
			t.Errorf("#revalidate lacks %s", want)
		}
	}
	dropped := body("  #dropped(")
	for _, want := range []string{"STRINGS.removedWhy", "this.#commit(true, false)", "this.#fire(false)", `"kigumi:remove"`, "this.#announce("} {
		if !strings.Contains(dropped, want) {
			t.Errorf("#dropped lacks %s", want)
		}
	}
	// A picker waiting for fields names them by the page's own labels.
	wait := body("  #waitingNotice(")
	for _, want := range []string{"body?.waiting", "own.includes(n)", "STRINGS.chooseFirst", "this.#labelOf(n)"} {
		if !strings.Contains(wait, want) {
			t.Errorf("#waitingNotice lacks %s", want)
		}
	}
	if !strings.Contains(src, "this.#waitingNotice(r.body, ") {
		t.Error("the suggest answer's waiting is not read")
	}
	on := body("  #onDepend = ")
	if !strings.Contains(on, "DEPENDS_DELAY") || !strings.Contains(on, `getAttribute("depends")`) || !strings.Contains(on, "e.target === this.#input") {
		t.Errorf("#onDepend: %s", on)
	}
	for _, ev := range []string{`"input", this.#onDepend`, `"change", this.#onDepend`} {
		if strings.Count(src, ev) != 2 { // added once, removed once
			t.Errorf("%s is not added and removed", ev)
		}
	}
	if !strings.Contains(src, `typeof r.body?.notice === "string"`) || !strings.Contains(body("  #showNotice("), "this.#announce(lines.join") || !strings.Contains(body("  #render() {"), "this.#showNotice(lines)") {
		t.Error("a suggest answer's notice is not shown in place of the rows and said")
	}
	if !strings.Contains(src, `removedWhy: "Removed {label}: no longer offered"`) {
		t.Error("the removal says no why")
	}
}
