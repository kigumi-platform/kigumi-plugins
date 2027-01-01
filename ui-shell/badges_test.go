package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// badges.js, run in node against a small fake DOM: what a badge shows, that
// a failing or malformed provider shows nothing, and that badges are asked
// again after an event about their subject or a relist, not another's.
func TestBadges(t *testing.T) {
	n := node(t)
	dir := t.TempDir()
	b, err := os.ReadFile("web/badges.js")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "badges.mjs"), b, 0o600); err != nil {
		t.Fatal(err)
	}
	script := `
import assert from "node:assert/strict";
import { Badges, element, fetchBadges, ref, view, SOON } from "./badges.mjs";

// What a badge shows.
assert.deepEqual(view({ count: 3, tone: "info", label: "3 runs" }), { shown: "3", tone: "info", label: "3 runs" });
assert.equal(view({ count: 100, label: "x" }).shown, "99+");
assert.equal(view({ count: 99, label: "x" }).shown, "99");
assert.deepEqual(view({ text: "failed", tone: "danger", label: "Last deploy failed" }), { shown: "failed", tone: "danger", label: "Last deploy failed" });
assert.equal(view({ text: "Fix now", subject: "Security", label: "x" }).shown, "Fix now");
assert.equal(view({ text: "Fix now", subject: "Security", label: "x" }, true).shown, "Security: Fix now");
assert.equal(view({ count: 120, subject: "Runs", label: "x" }, true).shown, "Runs: 99+");
assert.deepEqual(view({ text: "Fix now", subject: "Security", icon: "shield", label: "x" }, true), { shown: "Fix now", tone: "neutral", label: "Security: x", icon: "shield" });
assert.equal(view({ text: "Fix now", subject: "Security", icon: "shield", label: "x" }).icon, undefined);
assert.equal(view({ text: "Fix now", subject: "Security", label: "x" }).label, "Security: x");
assert.equal(view({ text: "Fix now", subject: "Security", icon: "a#b", label: "x" }, true).shown, "Security: Fix now");
for (const subject of [undefined, "", "<b>", "a".repeat(25)]) assert.equal(view({ text: "Fix now", subject, label: "x" }, true).shown, "Fix now");
assert.equal(view({ text: "x", tone: "loud", label: "x" }).tone, "neutral");
for (const bad of [null, "3", {}, { count: 3 }, { count: 0, label: "x" }, { count: -1, label: "x" }, { count: 1.5, label: "x" },
  { text: "", label: "x" }, { text: "a".repeat(17), label: "x" }, { text: "<b>", label: "x" }, { text: "a\nb", label: "x" }, { count: 2, label: "" }]) {
  assert.equal(view(bad), null, JSON.stringify(bad));
}
assert.equal(view({ count: 1, label: "l".repeat(300) }).label.length, 200);
assert.equal(ref("notifications/unread"), "notifications/unread");
for (const bad of [undefined, "", "unread", "a/B", "a/b/c", "A/b", "a/" + "b".repeat(33)]) assert.equal(ref(bad), null, String(bad));

// A fake DOM: links with data-badge that badges are appended to.
class El {
  constructor(tag) { this.tag = tag; this.children = []; this.dataset = {}; this.className = ""; this.textContent = ""; this.attrs = {}; this.ownerDocument = doc; }
  setAttribute(k, v) { this.attrs[k] = v; }
  append(...cs) { for (const c of cs) { c.parent = this; this.children.push(c); } }
  remove() { const s = this.parent.children; s.splice(s.indexOf(this), 1); }
  all() { return this.children.flatMap((c) => [c, ...c.all()]); }
  querySelectorAll(sel) {
    const key = { "[data-badge]": "badge", "[data-k-badge]": "kBadge" }[sel];
    return this.all().filter((c) => c.dataset[key] !== undefined);
  }
  get text() { return this.children.map((c) => c.textContent + c.text).join(""); }
}
const doc = { createElement: (tag) => new El(tag), createElementNS: (_, tag) => new El(tag) };
globalThis.document = doc;
const link = (badge) => { const a = new El("a"); a.dataset.badge = badge; return a; };
const shown = (a) => a.querySelectorAll("[data-k-badge]").map((b) => b.children[0].textContent);

const el = element({ count: 2, tone: "danger", label: "2 failed" });
assert.equal(el.className, "k-badge k-tone-danger");
assert.equal(element({ text: "Gold", tone: "ok", color: "gold", label: "x" }).className, "k-badge k-color-gold");
assert.equal(element({ text: "Gold", tone: "ok", color: "url(x)", label: "x" }).className, "k-badge k-tone-ok");
assert.equal(el.title, "2 failed");
assert.equal(el.children[0].attrs["aria-hidden"], "true");
assert.equal(el.children[1].textContent, ", 2 failed");
assert.equal(element({ count: 0, label: "x" }), null);
const drawn = element({ text: "Fix now", subject: "Security", icon: "shield", label: "x" }, doc, true);
assert.equal(drawn.children[0].children[0].attrs.href, "/_kigumi/ui/icons.svg#i-shield");
assert.equal(drawn.children[1].textContent, "Fix now");

// The providers: wf answers, deploy fails, slow never answers in time.
let answers = {};
const calls = [];
globalThis.fetch = async (url, opts) => {
  calls.push(url);
  const plugin = decodeURIComponent(url.match(/badge\.v1@([^/]+)\//)[1]);
  if (plugin === "deploy") return { ok: false };
  if (plugin === "slow") return new Promise((_, reject) => opts.signal.addEventListener("abort", () => reject(new Error("aborted"))));
  return { ok: true, json: async () => ({ items: answers }) };
};
assert.deepEqual(await fetchBadges("slow", null, 10), {});
assert.deepEqual(await fetchBadges("deploy", "component:default/a"), {});

// Timers run when the test says.
const timers = new Map();
let next = 1;
globalThis.setTimeout = (f, ms) => { const id = next++; timers.set(id, { f, ms }); return id; };
globalThis.clearTimeout = (id) => timers.delete(id);
const runSoon = async () => {
  for (const [id, t] of [...timers]) if (t.ms === SOON) { timers.delete(id); await t.f(); }
};

const listeners = [];
const events = { live: true, on: (type, f) => { listeners.push(f); return () => {}; } };
const emit = (ev) => listeners.forEach((f) => f(ev));

const root = new El("nav");
const runs = link("wf/running"), status = link("deploy/status"), other = link("wf/nope"), bad = link("wf"), alone = link("wf/running");
alone.dataset.badgeSubject = "";
root.append(runs, status, other, bad, alone);
answers = { running: { count: 2, tone: "info", subject: "Workflow runs", label: "2 runs in progress" }, extra: { count: 1, label: "x" } };
const badges = new Badges(events);
await badges.show(root, "Component:default/A", true);
assert.deepEqual(calls.slice(-2).sort(), ["/api/_cap/badge.v1@deploy/badges?entity=component%3Adefault%2Fa", "/api/_cap/badge.v1@wf/badges?entity=component%3Adefault%2Fa"]);
assert.deepEqual(shown(runs), ["2"]);
assert.deepEqual(shown(alone), ["Workflow runs: 2"]);
assert.deepEqual(shown(status), []);
assert.deepEqual(shown(other), []);
assert.deepEqual(shown(bad), []);

// Another entity's event asks nothing; this one's, after a moment, once.
const before = calls.length;
emit({ type: "workflow.run.changed.v1", subject: "component:default/b" });
await runSoon();
assert.equal(calls.length, before);
answers = { running: { count: 120, tone: "info", label: "120 runs" } };
emit({ type: "workflow.run.changed.v1", subject: "component:default/a" });
emit({ type: "badge.changed.v1", subject: "COMPONENT:default/a" });
await runSoon();
assert.equal(calls.length, before + 2); // one round: wf and deploy
assert.deepEqual(shown(runs), ["99+"]);

// A relist asks again; a badge gone is gone.
answers = {};
emit({ type: "relist", relist: true });
await runSoon();
assert.deepEqual(shown(runs), []);

// Global badges are about the user and ask without an entity.
const nav = new El("nav");
const home = link("wf/unread");
nav.append(home);
answers = { unread: { count: 4, label: "4 unread" } };
await new Badges(events).show(nav, "user:default/alice");
assert.equal(calls.at(-1), "/api/_cap/badge.v1@wf/badges");
assert.deepEqual(shown(home), ["4"]);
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
