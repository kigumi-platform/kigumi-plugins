package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// node is the node binary, or the test is skipped without one.
func node(t *testing.T) string {
	t.Helper()
	p, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	return p
}

func readWeb(t *testing.T, rel string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("web", rel))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// What a sandboxed frame may ask of the page for its pickers, run in node:
// the paths it may GET, the recents keys and lists it may touch, and the
// answers to its requests.
func TestExtPickers(t *testing.T) {
	n := node(t)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "pickers.mjs"), []byte(readWeb(t, "ext/pickers.js")), 0o600); err != nil {
		t.Fatal(err)
	}
	script := `
import assert from "node:assert/strict";
import * as p from "./pickers.mjs";

const ok = (path, want = path) => assert.equal(p.pickerPath(path), want, path);
const no = (path) => assert.equal(p.pickerPath(path), null, String(path));

// The paths the frame may GET.
ok("/_kigumi/pickers");
ok("/api/_cap/picker.v1@catalog/pickers/entity?q=a&limit=8");
ok("/api/_cap/picker.v1@catalog/pickers/entity");
ok("/api/_cap/picker.v1@catalog/pickers/entity/values?value=user%3Adefault%2Fana&value=b");
ok("/api/_cap/picker.v1@catalog-source-fs/pickers/a.b_c-d");
ok("/api/_cap/picker.v1@a/pickers/x?q=" + "a".repeat(4000));

// Everything else: the other paths of the site, other methods' paths, and the shapes of an escape.
no("/_kigumi/pickers?x=1");
no("/_kigumi/pickers?");
no("/_kigumi/pickers/");
no("/_kigumi/pickers/x");
no("/_kigumi/ui/picker.js");
no("/api/_cap/picker.v1@catalog/pickers");
no("/api/_cap/picker.v1@catalog/pickers/");
no("/api/_cap/picker.v1@catalog/pickers/entity/other");
no("/api/_cap/picker.v1@catalog/pickers/entity/values/x");
no("/api/_cap/picker.v1@catalog/entities");
no("/api/_cap/picker.v1@-catalog/pickers/entity");
no("/api/_cap/picker.v1@catalog-/pickers/entity");
no("/api/_cap/picker.v1@Catalog/pickers/entity");
no("/api/_cap/picker.v1@/pickers/entity");
no("/api/_cap/catalog.v1@catalog/entities");
no("/api/_cap/picker.v1@catalog/pickers/" + "a".repeat(129));
no("/api/_cap/picker.v1@a/pickers/x?q=" + "a".repeat(4100));
no("/api/_cap/picker.v1@a/pickers/x?q=" + "é".repeat(2100));
// A scheme, a host, a protocol-relative or backslash path.
no("https://evil.test/_kigumi/pickers");
no("http://x.invalid/_kigumi/pickers");
no("//evil.test/_kigumi/pickers");
no("//x.invalid/_kigumi/pickers");
no("javascript:alert(1)");
no("pickers");
no("");
no("/\\evil.test/_kigumi/pickers");
no("/api/_cap/picker.v1@catalog\\pickers/entity");
no("/api/_cap/picker.v1@catalog/pickers/entity?q=\\x");
// Dot segments, plain or encoded, and an empty one.
no("/api/_cap/picker.v1@catalog/pickers/../pickers/entity");
no("/api/_cap/picker.v1@catalog/pickers/entity/..");
no("/api/_cap/picker.v1@catalog/pickers/..");
no("/api/_cap/picker.v1@catalog/pickers/.");
no("/api/_cap/picker.v1@catalog/pickers/%2e%2e/entity");
no("/api/_cap/picker.v1@catalog/./pickers/entity");
no("/api/_cap/picker.v1@catalog//pickers/entity");
no("/_kigumi/../_kigumi/pickers");
// An encoded slash or backslash, in either case.
no("/api/_cap/picker.v1@catalog/pickers/a%2fb");
no("/api/_cap/picker.v1@catalog/pickers/a%2Fb");
no("/api/_cap/picker.v1@catalog/pickers/a%5cb");
no("/api/_cap/picker.v1@catalog/pickers/a%5Cb");
// A fragment, and what is no string.
no("/api/_cap/picker.v1@catalog/pickers/entity#x");
no("/api/_cap/picker.v1@catalog/pickers/entity?q=a#x");
no("/_kigumi/pickers#");
for (const v of [undefined, null, 5, {}, ["/_kigumi/pickers"]]) no(v);
// Control characters the parser would drop.
no("/_kigumi/pick\ters");
no("/_kigumi/pickers\n");

const sub = "user:default/ana";
const key = "kigumi.picker.recent:" + sub + ":name:user?";
assert.equal(p.recentsKeyOK(key, sub), true);
assert.equal(p.recentsKeyOK(key + "a".repeat(2000), sub), true);
assert.equal(p.recentsKeyOK(key + "a".repeat(2100), sub), false);
assert.equal(p.recentsKeyOK(key, "user:default/bob"), false);
assert.equal(p.recentsKeyOK(key, ""), false);
assert.equal(p.recentsKeyOK("kigumi.picker.recent::x", ""), false);
assert.equal(p.recentsKeyOK("other:" + sub + ":x", sub), false);
assert.equal(p.recentsKeyOK("theme", sub), false);
assert.equal(p.recentsKeyOK(null, sub), false);
assert.equal(p.recentsKeyOK(key, null), false);

assert.deepEqual(p.recentsList([]), []);
assert.deepEqual(p.recentsList(["a", "b"]), ["a", "b"]);
assert.equal(p.recentsList("abcdefgh".split("")).length, 8);
assert.equal(p.recentsList("abcdefghi".split("")), null);
assert.equal(p.recentsList(["a", ""]), null);
assert.equal(p.recentsList(["a", 1]), null);
assert.equal(p.recentsList([null]), null);
assert.equal(p.recentsList(["a".repeat(512)]).length, 1);
assert.equal(p.recentsList(["a".repeat(513)]), null);
assert.equal(p.recentsList("a"), null);
assert.equal(p.recentsList({ length: 1, 0: "a" }), null);
assert.equal(p.recentsList(null), null);

// The requests, against a page of stand-ins.
let user = { sub };
globalThis.document = { querySelector: (s) => (s === "kigumi-shell" ? { user } : null) };
const store = new Map();
globalThis.localStorage = { getItem: (k) => store.get(k) ?? null, setItem: (k, v) => store.set(k, v) };
const fetched = [];
let answer = () => new Response('{"items":[]}', { status: 200, headers: { "set-cookie": "a=b", "x-secret": "1" } });
globalThis.fetch = async (path, init) => {
  fetched.push([path, init]);
  return answer();
};
const bad = async (m, re) => await assert.rejects(p.handlePicker(m), (e) => e instanceof Error && re.test(e.message), JSON.stringify(m));

assert.deepEqual(await p.handlePicker({ op: "get", path: "/_kigumi/pickers" }), { status: 200, body: '{"items":[]}' });
assert.deepEqual(fetched[0], ["/_kigumi/pickers", { credentials: "same-origin", headers: { Accept: "application/json" }, redirect: "error" }]);
await p.handlePicker({ op: "get", path: "/api/_cap/picker.v1@catalog/pickers/entity?q=a" });
assert.equal(fetched[1][0], "/api/_cap/picker.v1@catalog/pickers/entity?q=a");
// An error status is an answer, with its body.
answer = () => new Response('{"code":"picker_not_found"}', { status: 404 });
assert.deepEqual(await p.handlePicker({ op: "get", path: "/_kigumi/pickers" }), { status: 404, body: '{"code":"picker_not_found"}' });
// A body of 1 MiB goes, one above is refused.
answer = () => new Response("a".repeat(1 << 20), { status: 200 });
assert.equal((await p.handlePicker({ op: "get", path: "/_kigumi/pickers" })).body.length, 1 << 20);
answer = () => new Response("a".repeat((1 << 20) + 1), { status: 200 });
assert.deepEqual(await p.handlePicker({ op: "get", path: "/_kigumi/pickers" }), { status: 502, body: "" });
// A path that is not allowed is never fetched.
const before = fetched.length;
await bad({ op: "get", path: "/api/_cap/catalog.v1@catalog/entities" }, /path/);
await bad({ op: "get" }, /path/);
assert.equal(fetched.length, before);
// A fetch that fails rejects too.
globalThis.fetch = async () => {
  throw new TypeError("network");
};
await assert.rejects(p.handlePicker({ op: "get", path: "/_kigumi/pickers" }), TypeError);

assert.deepEqual(await p.handlePicker({ op: "sub" }), { sub });
user = { sub, guest: true };
assert.deepEqual(await p.handlePicker({ op: "sub" }), { sub: "" });
user = undefined;
assert.deepEqual(await p.handlePicker({ op: "sub" }), { sub: "" });
user = Promise.reject(new Error("x"));
assert.deepEqual(await p.handlePicker({ op: "sub" }), { sub: "" });
user = Promise.resolve({ sub });
assert.deepEqual(await p.handlePicker({ op: "sub" }), { sub });
user = { sub: 5 };
assert.deepEqual(await p.handlePicker({ op: "sub" }), { sub: "" });

user = { sub };
assert.deepEqual(await p.handlePicker({ op: "recents-read", key }), { list: [] });
await p.handlePicker({ op: "recents-write", key, list: ["a", "b"] });
assert.equal(store.get(key), '["a","b"]');
assert.deepEqual(await p.handlePicker({ op: "recents-read", key }), { list: ["a", "b"] });
// What the page's storage holds that is not a list of recents reads as none.
for (const raw of ["not json", '"a"', '["a",""]', '{"a":1}', JSON.stringify("abcdefghi".split(""))]) {
  store.set(key, raw);
  assert.deepEqual(await p.handlePicker({ op: "recents-read", key }), { list: [] }, raw);
}
// Another user's key, another key, and a list that is not one are refused.
store.clear();
await bad({ op: "recents-read", key: "kigumi.picker.recent:user:default/bob:x" }, /key/);
await bad({ op: "recents-read", key: "theme" }, /key/);
await bad({ op: "recents-write", key: "theme", list: ["a"] }, /key/);
await bad({ op: "recents-write", key: "kigumi.picker.recent:user:default/bob:x", list: ["a"] }, /key/);
await bad({ op: "recents-write", key, list: "a" }, /list/);
await bad({ op: "recents-write", key, list: ["a", ""] }, /list/);
await bad({ op: "recents-write", key, list: "abcdefghi".split("") }, /list/);
assert.equal(store.size, 0);
// Without a known user there is no key to use.
user = { sub, guest: true };
await bad({ op: "recents-read", key }, /key/);
await bad({ op: "recents-write", key, list: ["a"] }, /key/);
assert.equal(store.size, 0);
// Storage that throws is no reason to fail a write, nor a read.
user = { sub };
globalThis.localStorage = {
  getItem: () => {
    throw new Error("blocked");
  },
  setItem: () => {
    throw new Error("full");
  },
};
assert.deepEqual(await p.handlePicker({ op: "recents-read", key }), { list: [] });
assert.deepEqual(await p.handlePicker({ op: "recents-write", key, list: ["a"] }), {});

await bad({ op: "nope" }, /unknown/);
await bad({}, /unknown/);
await bad(null, /unknown/);
await bad({ op: "fetch", path: "/_kigumi/pickers" }, /unknown/);
`
	file := filepath.Join(dir, "check.mjs")
	if err := os.WriteFile(file, []byte(script), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command(n, file).CombinedOutput(); err != nil {
		t.Errorf("pickers.js: %v\n%s", err, out)
	}
}

// The kit draws <kigumi-picker> as the page's own element, and the extension
// hears of it the value changing and the focus moving only.
func TestKitPicker(t *testing.T) {
	src := readWeb(t, "ext/kit.js")
	i := strings.Index(src, "  #allowed(")
	j := strings.Index(src[i:], "\n  }\n")
	if i < 0 || j < 0 {
		t.Fatal("no #allowed in web/ext/kit.js")
	}
	if body := src[i : i+j]; !strings.Contains(body, "tag === PICKER") || !strings.Contains(src, `const PICKER = "kigumi-picker";`) {
		t.Errorf("#allowed does not accept kigumi-picker:\n%s", body)
	}
	m := regexp.MustCompile(`const PICKER_EVENTS = new Set\(\[([^\]]*)\]\)`).FindStringSubmatch(src)
	if m == nil {
		t.Fatal("no PICKER_EVENTS in web/ext/kit.js")
	}
	if got := strings.ReplaceAll(m[1], " ", ""); got != `"input","change","focusin","focusout"` {
		t.Errorf("PICKER_EVENTS = %s", got)
	}
	// Events inside a picker are dropped unless they are those, and a picker's
	// children are its own once built.
	for _, want := range []string{"!PICKER_EVENTS.has(e.type)", "!this.#pickers.has(el)"} {
		if !strings.Contains(src, want) {
			t.Errorf("web/ext/kit.js lacks %s", want)
		}
	}
}

// A frame draws <kigumi-picker> itself with a transport over the port,
// asked of the page through bridge.js; a kit frame does not load it.
func TestFramePicker(t *testing.T) {
	box := readWeb(t, "sandbox/sandbox.js")
	if !strings.Contains(box, `if (layout !== "kit") await pickerFrame();`) {
		t.Error("sandbox.js does not set up the picker for every layout but kit")
	}
	if i, j := strings.Index(box, "await pickerFrame()"), strings.Index(box, "await import(init.module)"); i < 0 || j < i {
		t.Error("sandbox.js sets up the picker after the extension is imported")
	}
	if n := strings.Count(box, "/_kigumi/ui/picker.js"); n != 1 {
		t.Errorf("sandbox.js names picker.js %d times", n)
	}
	br := readWeb(t, "ext/bridge.js")
	if !strings.Contains(br, `case "picker":`) || !strings.Contains(br, "handlePicker(m)") {
		t.Error("bridge.js does not answer picker requests with handlePicker")
	}
}

// The URLs the kit mode's copy keeps, run in node: safe links and images,
// and for <use> a fragment or one of the shell's icons, never another file.
func TestKitURLs(t *testing.T) {
	n := node(t)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "urls.mjs"), []byte(readWeb(t, "ext/urls.js")), 0o600); err != nil {
		t.Fatal(err)
	}
	script := `
import assert from "node:assert/strict";
import { safeURL } from "./urls.mjs";

assert.equal(safeURL("href", "#i-x", "use"), "#i-x");
assert.equal(safeURL("href", "/_kigumi/ui/icons.svg#i-copy", "use"), "/_kigumi/ui/icons.svg#i-copy");
for (const bad of ["/_kigumi/ui/icons.svg", "/_kigumi/ui/icons.svg#x", "/plugin/evil.svg#i-copy", "https://x.test/icons.svg#i-a",
  "/_kigumi/ui/icons.svg#i-a/../x", "//x.test/_kigumi/ui/icons.svg#i-a", "data:image/svg+xml,<svg/>#i-a"]) {
  assert.equal(safeURL("href", bad, "use"), null, bad);
}
assert.equal(safeURL("href", "/catalog/x", "a"), "/catalog/x");
assert.equal(safeURL("href", "https://x.test", "a"), "https://x.test");
assert.equal(safeURL("href", "javascript:alert(1)", "a"), null);
assert.equal(safeURL("href", "//x.test", "a"), null);
assert.equal(safeURL("src", "data:image/png;base64,AA", "img"), "data:image/png;base64,AA");
assert.equal(safeURL("href", "data:image/png;base64,AA", "a"), null);
`
	if err := os.WriteFile(filepath.Join(dir, "test.mjs"), []byte(script), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command(n, filepath.Join(dir, "test.mjs")).CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
}
