package main

import (
	"fmt"
	"os"
	"runtime/debug"
	"strings"
	"testing"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/findings"
)

// TestScale has a large company: 5,000 images with 400 problems each. The
// process, with the fake core and scanner in it, has to stay below the 256
// MiB that the Helm chart gives a plugin. It takes minutes, so it runs only
// with KIGUMI_TEST_SCALE=1.
func TestScale(t *testing.T) {
	w := bigWorld(t, 400)
	run := func(what string) {
		began, steps, longest := time.Now(), 0, time.Duration(0)
		w.s.takeLists(t.Context())
		for {
			at := time.Now()
			if err := w.e.work(t.Context()); err != nil {
				t.Fatal(err)
			}
			steps, longest = steps+1, max(longest, time.Since(at))
			if !w.e.more {
				break
			}
		}
		var size int64
		if n, err := w.s.db.Size(t.Context()); err == nil {
			size = n
		}
		t.Logf("%s: %v in %d steps, the longest %v; at most %d MiB of memory; the database has %d MiB", what, time.Since(began).Round(time.Second), steps, longest.Round(time.Millisecond), peak(t)>>20, size>>20)
	}
	run("the first time")
	if st := w.standing("component:default/s7"); !st.Scanned || st.Critical+st.High == 0 || st.FixSoon == 0 {
		t.Errorf("%+v", st)
	}
	w.later(24 * time.Hour)
	run("a day later")
	if p := peak(t); p > limit {
		t.Errorf("%d MiB of memory, over %d", p>>20, limit>>20)
	}
}

const limit = 256 << 20 // of memory

// bigWorld has 5,000 services, each with an image of its own.
func bigWorld(t *testing.T, perImage int) *testWorld {
	t.Helper()
	if os.Getenv("KIGUMI_TEST_SCALE") == "" {
		t.Skip("KIGUMI_TEST_SCALE is not set")
	}
	debug.SetMemoryLimit(limit * 9 / 10) // as sdk/go/memlimit does
	const services = 5000
	w := newTestWorld(t, storeOf(t))
	entities := []map[string]any{thing("Environment", "prod", map[string]any{"tier": "production"})}
	for i := range services {
		c, in := fmt.Sprintf("s%d", i), fmt.Sprintf("s%d-prod", i)
		entities = append(entities, thing("Component", c, map[string]any{}), thing("Instance", in, map[string]any{}, "instanceOf component:default/"+c, "inEnvironment environment:default/prod"))
		w.live["instance:default/"+in] = map[string]any{"id": c, "version": "1", "status": "succeeded", "startedAt": "2026-12-01T00:00:00Z",
			"images": []any{map[string]any{"image": "ghcr.io/acme/" + c + ":1", "digest": fmt.Sprintf("sha256:%064x", i)}}}
	}
	w.entities = entities
	// The problems are made when asked for, so that they aren't in memory.
	w.make = func(of string) (findings.Item, bool) {
		if !strings.Contains(of, "@") {
			return findings.Item{}, false
		}
		var n int
		fmt.Sscanf(of, "ghcr.io/acme/s%d@", &n)
		it := findings.Item{Scans: []findings.Scan{{ID: "s", Tool: "scans", Kinds: vulnerabilities, ObservedAt: w.now}}}
		for j := range perImage {
			id := (n*37 + j) % 20000 // images share many of them
			f := vuln(fmt.Sprintf("CVE-2026-%05d", id), findings.Severities[id%5], fmt.Sprintf("package-%d@1.%d", id%900, j))
			f.Scan, f.Description = "s", strings.Repeat("What it is and does. ", 20)
			it.Findings = append(it.Findings, f)
		}
		return it, true
	}
	return w
}

// TestScaleHistory has the same company after more than a year in which every
// service stood another way on each day, and asks what the page asks.
func TestScaleHistory(t *testing.T) {
	w := bigWorld(t, 4)
	for w.e.more = true; w.e.more; {
		if err := w.e.work(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	const batch = 10 // days, as a statement has only so long
	for from := 1; from < historyDays; from += batch {
		if _, err := w.s.db.Exec(t.Context(), `WITH RECURSIVE n(i) AS (SELECT ? UNION ALL SELECT i + 1 FROM n WHERE i < ?)
			INSERT INTO days (entity, day, counts, rev) SELECT entity, date(?, '-' || i || ' days'), '{"fixNow":' || (i % 3) || ',"fixSoon":' || (i % 40) || ',"plan":' || (i % 90) || ',"later":' || (200 + i % 150) || ',"late":1,"scanned":true}', 1
			FROM entities, n`, from, from+batch-1, w.now.Format(time.DateOnly)); err != nil {
			t.Fatal(err)
		}
	}
	w.s.recMu.Lock()
	w.s.records = records{} // as in a replica that starts
	w.s.recMu.Unlock()
	for _, path := range []string{"/overview", "/overview", "/overview?show=problems", "/teams", "/teams?day=" + w.now.AddDate(0, 0, -200).Format(time.DateOnly)} {
		at := time.Now()
		w.ask("alice", api+path, 200)
		t.Logf("%s: %v; at most %d MiB of memory", path, time.Since(at).Round(time.Millisecond), peak(t)>>20)
	}
	bytes := 0
	for _, p := range w.s.records.days {
		bytes += len(p)
	}
	t.Logf("the chart's days of %d entities take %d KiB", len(w.s.records.days), bytes>>10)
}

// peak is the most memory the process has had.
func peak(t *testing.T) (n int64) {
	t.Helper()
	b, err := os.ReadFile("/proc/self/status")
	if err != nil {
		t.Skip("no /proc")
	}
	_, s, _ := strings.Cut(string(b), "VmHWM:")
	fmt.Sscan(s, &n)
	return n << 10
}
