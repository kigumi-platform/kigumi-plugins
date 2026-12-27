package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// TestViewHelpers runs the view's helpers that need no page in node: a
// timeline's window, scales and their marks, its place in the
// fragment, its rows and where a time falls across it, in a zone with summer time.
func TestViewHelpers(t *testing.T) {
	n, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	dir := t.TempDir()
	b, err := os.ReadFile("web/assets/view.js")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "view.mjs"), b, 0o600); err != nil {
		t.Fatal(err)
	}
	script := `
import assert from "node:assert/strict";
import { headingOf, timelineWindow, zoomed, marks, SCALES, readHash, writeHash, rowsOf, position, isoDate, firstWeekday, prepare, rfc3339, useClock, now } from "./view.mjs";

// Days are wall clocks: their UTC fields are the clock in the viewer's zone.
const d = (s) => new Date(s + "T00:00:00Z");
const iso = ([a, b]) => [isoDate(a), isoDate(b)];

// A month's heading is its own, though its first week starts in November.
assert.match(headingOf("month", d("2026-12-27")), /12|Dec/);

// A window: whole weeks from a week's start, about three box widths of
// days around the anchor, at least two weeks, at most 364 days (the API
// takes 366).
const span = ([a, b]) => Math.round((b - a) / 86400000);
const w = timelineWindow(d("2027-03-10"), 48, 960);
assert.equal(w[0].getUTCDay(), firstWeekday);
assert.equal(span(w) % 7, 0);
// 30 days each side of the anchor at least, so it is in the middle.
assert.ok(w[0] <= d("2027-02-08") && w[1] > d("2027-04-09") && span(w) <= 70, iso(w).join());
const z = timelineWindow(d("2027-03-13"), 384, 960);
assert.ok(z[0] <= d("2027-03-06") && z[1] > d("2027-03-20"), iso(z).join()); // two weeks at least
assert.ok(span(timelineWindow(d("2027-03-10"), 12, 4000)) <= 364);

// Scales: zooming steps one at a time, out to in, kept to the scales; what
// is not one is days.
assert.deepEqual(Object.keys(SCALES), ["quarters", "months", "weeks", "days", "hours"]);
const px = Object.values(SCALES);
assert.ok(px.every((v, i) => i === 0 || v > px[i - 1]));
assert.equal(zoomed("days", 1), "hours");
assert.equal(zoomed("days", -1), "weeks");
assert.equal(zoomed("quarters", -1), "quarters");
assert.equal(zoomed("hours", 1), "hours");
assert.equal(zoomed("year", 1), "hours");
assert.deepEqual(Object.keys(SCALES).map(marks), ["weeks", "weeks", "dates", "days", "hours"]);

// The fragment: a timeline keeps its scale and rows; others do not; what
// is wrong is the default.
const h = readHash("#timeline/2027-03-04/weeks/owner");
assert.equal(h.view, "timeline"); assert.equal(h.scale, "weeks"); assert.equal(h.rows, "owner");
assert.equal(writeHash(h), "#timeline/2027-03-04/weeks/owner");
assert.equal(writeHash({ ...h, view: "week" }), "#week/2027-03-04");
const bad = readHash("#timeline/2027-03-04/year/team");
assert.equal(bad.scale, "days"); assert.equal(bad.rows, "layer");
assert.equal(readHash("#timeline/2027-03-04/toString/owner").scale, "days");
assert.equal(readHash("#month/2027-03-04").rows, "layer");

// Rows: layers in the layers' order; owners and entities by name, those
// without one last.
const layers = new Map([["b", { id: "b", title: "B" }], ["a", { id: "a", title: "A" }]]);
const evs = [
  { layer: "a", owner: "group:default/zeta", entity: "schedule:default/x" },
  { layer: "b", owner: "group:default/alpha" },
  { layer: "a" },
  { layer: "b", owner: "group:default/zeta", entity: "schedule:ops/y" },
];
assert.deepEqual(rowsOf(evs, layers, "layer").map((r) => [r.key, r.events.length, r.layer.title]), [["b", 2, "B"], ["a", 2, "A"]]);
assert.deepEqual(rowsOf(evs, layers, "owner").map((r) => [r.key, r.events.length, r.ref]), [["group:default/alpha", 1, "group:default/alpha"], ["group:default/zeta", 2, "group:default/zeta"], ["", 1, null]]);
assert.deepEqual(rowsOf(evs, layers, "entity").map((r) => r.key), ["schedule:ops/y", "schedule:default/x", ""]);

// Position: by the day and how far into it.
const from = d("2027-01-01");
assert.equal(position(d("2027-01-01"), from, 31), 0);
assert.equal(position(d("2027-02-01"), from, 31), 1);
assert.equal(position(new Date("2027-01-11T12:00:00Z"), from, 31), 10.5 / 31);
// Across summer time (TZ is Europe/Stockholm): days are whole days of the
// wall clock, so the change moves no line.
const mar = d("2027-03-01");
assert.equal(position(d("2027-03-29"), mar, 31), 28 / 31);
assert.equal(position(new Date("2027-03-28T13:00:00Z"), mar, 31), (27 + 13 / 24) / 31);

// The browser's zone until given another: an event at 12:00 UTC is at
// 14:00 on Stockholm's summer clock, and a day's start is asked for as the
// moment it is there.
let ev = prepare({ start: "2027-06-01T12:00:00Z", end: "2027-06-01T13:00:00Z" });
assert.equal(ev.s.toISOString(), "2027-06-01T14:00:00.000Z");
assert.equal(rfc3339(d("2027-06-01")), "2027-05-31T22:00:00Z");
assert.equal(rfc3339(d("2027-03-28")), "2027-03-27T23:00:00Z"); // before the change
// A clock of another zone (as the page gives from time.js): Tokyo, UTC+9.
const H = 3600000;
useClock({ wall: (t) => new Date(t.getTime() + 9 * H), unwall: (w) => new Date(w.getTime() - 9 * H), zone: "Asia/Tokyo" });
ev = prepare({ start: "2027-06-01T23:30:00Z", end: "2027-06-02T00:30:00Z" });
assert.equal(isoDate(ev.s), "2027-06-02"); // the next day in Tokyo
assert.equal(rfc3339(d("2027-06-02")), "2027-06-01T15:00:00Z");
assert.ok(Math.abs(now() - (Date.now() + 9 * H)) < 1000);
// All-day events are dates, whatever the zone.
assert.equal(isoDate(prepare({ allDay: true, start: "2027-06-02", end: "2027-06-03" }).s), "2027-06-02");
useClock(null);
console.log("ok");
`
	if err := os.WriteFile(filepath.Join(dir, "test.mjs"), []byte(script), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(n, "test.mjs")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "TZ=Europe/Stockholm")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
}
