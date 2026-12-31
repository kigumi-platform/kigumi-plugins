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
	if os.Getenv("KIGUMI_TEST_SCALE") == "" {
		t.Skip("KIGUMI_TEST_SCALE is not set")
	}
	const services, perImage, limit = 5000, 400, 256 << 20
	debug.SetMemoryLimit(limit * 9 / 10) // as sdk/go/memlimit does
	entities := []map[string]any{thing("Environment", "prod", map[string]any{"tier": "production"})}
	w := newTestWorld(t, storeOf(t))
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
