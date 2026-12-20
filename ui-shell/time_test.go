package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// time.js in node, in a browser zone with summer time and a chosen zone:
// formatters use the chosen zone, wall clocks round-trip across a summer
// time change, and datetime-local values are read in the chosen zone.
func TestTimeJS(t *testing.T) {
	n := node(t)
	dir := t.TempDir()
	b, err := os.ReadFile("web/time.js")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "time.mjs"), b, 0o600); err != nil {
		t.Fatal(err)
	}
	script := `
import assert from "node:assert/strict";
const store = new Map([["kigumi.timezone", "Asia/Tokyo"]]);
globalThis.localStorage = { getItem: (k) => store.get(k) ?? null, setItem: (k, v) => store.set(k, v), removeItem: (k) => store.delete(k) };
const t = await import("./time.mjs");

assert.equal(t.browser, "Europe/Berlin");
assert.equal(t.chosen, "Asia/Tokyo");
assert.equal(t.timeZone, "Asia/Tokyo");
assert.equal(t.formatter({ hour: "2-digit", minute: "2-digit", hourCycle: "h23" }).format(new Date("2027-01-18T23:30:00Z")), "08:30");
assert.equal(t.formatter({ hour: "numeric" }), t.formatter({ hour: "numeric" }));
assert.match(t.format("2027-01-18T23:30:00Z"), /Jan 19, 2027.*8:30.*GMT\+9/);
assert.equal(t.format(""), "");
assert.equal(t.format("nonsense"), "");
assert.ok(t.isZone("UTC") && !t.isZone("+09:00") && !t.isZone("Mars/Base") && !t.isZone(""));

// Wall clocks: Berlin skips 02:00-03:00 on 2027-03-28 and repeats
// 02:00-03:00 on 2027-10-31.
const w = t.wall(new Date("2027-03-28T01:30:00Z"), "Europe/Berlin");
assert.equal(w.toISOString(), "2027-03-28T03:30:00.000Z");
assert.equal(t.unwall(w, "Europe/Berlin").toISOString(), "2027-03-28T01:30:00.000Z");
assert.equal(t.unwall(new Date("2027-03-28T02:30:00Z"), "Europe/Berlin").toISOString(), "2027-03-28T01:30:00.000Z"); // skipped: after the jump
assert.equal(t.unwall(new Date("2027-10-31T02:30:00Z"), "Europe/Berlin").toISOString(), "2027-10-31T00:30:00.000Z"); // repeated: the first
for (const s of ["2027-01-01T00:00:00Z", "2027-06-30T12:34:00Z", "2027-12-31T23:59:00Z"]) {
  assert.equal(t.unwall(t.wall(new Date(s), "America/New_York"), "America/New_York").toISOString(), new Date(s).toISOString());
}

// Inputs are in the chosen zone, not the browser's.
assert.equal(t.toInput(new Date("2027-01-18T23:30:00Z")), "2027-01-19T08:30");
assert.equal(t.fromInput("2027-01-19T08:30").toISOString(), "2027-01-18T23:30:00.000Z");
assert.equal(t.fromInput("soon"), null);

// Choosing: answers whether pages must redraw.
assert.equal(t.remember("Asia/Tokyo"), false);
assert.equal(t.remember(""), true);
assert.equal(store.has("kigumi.timezone"), false);
assert.equal(t.remember("junk"), true);
console.log("ok");
`
	if err := os.WriteFile(filepath.Join(dir, "test.mjs"), []byte(script), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(n, "test.mjs")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "TZ=Europe/Berlin")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
}
