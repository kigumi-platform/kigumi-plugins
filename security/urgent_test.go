package main

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/findings"
)

// TestUrgents: the list of problems reads only what changed, and has the
// same rows as when it reads everything.
func TestUrgents(t *testing.T) {
	w := newTestWorld(t, storeOf(t), append(shop(), thing("Component", "api", map[string]any{}))...)
	w.deploy(prod, "1.0", digest("a"))
	w.deploy("component:default/api", "1.0", digest("b"))
	w.scan("scans", imageName+"@"+digest("a"), vulnerabilities, vuln("CVE-2026-1", findings.Critical, "x@1"), vuln("CVE-2026-5", findings.Low, "z@1"))
	w.scan("scans", imageName+"@"+digest("b"), vulnerabilities, vuln("CVE-2026-1", findings.Critical, "x@1"), vuln("CVE-2026-2", findings.High, "y@1"))
	w.step()
	const path = api + "/overview?show=problems"
	type answer struct {
		List struct{ Items []problemJSON }
	}
	rows := func(more string) (out []string) {
		for _, i := range ask[answer](w, "alice", path+more).List.Items {
			out = append(out, i.ID+" "+i.Level+" "+strings.Join(i.Packages, ",")+" "+strings.Repeat("*", i.Entities))
		}
		return out
	}
	want := func(what, more, all string) {
		t.Helper()
		if got := strings.Join(rows(more), "; "); got != all {
			t.Errorf("%s: %q, want %q", what, got, all)
		}
	}
	const both = "CVE-2026-1 fixSoon x **; CVE-2026-2 plan y *"
	want("all", "", both)
	want("read from the database", "&q=cve-2026", both+"; CVE-2026-5 later z *")
	want("one level", "&level=plan", "CVE-2026-2 plan y *")
	want("no such tool", "&tool=other", "")

	if _, err := w.s.db.Exec(t.Context(), `DELETE FROM problems`); err != nil {
		t.Fatal(err)
	}
	want("nothing changed", "", both)
	w.hidden = map[string]bool{"component:default/api": true}
	want("one service hidden", "", "CVE-2026-1 fixSoon x *")
	w.hidden = nil

	w.later(time.Hour)
	w.scan("scans", imageName+"@"+digest("b"), vulnerabilities, vuln("CVE-2026-3", findings.Critical, "y@1"))
	w.step()
	want("one changed", "", "CVE-2026-1 fixSoon x *; CVE-2026-3 fixSoon y *")
	w.scan("scans", imageName+"@"+digest("b"), vulnerabilities)
	w.step()
	want("all fixed in one", "", "CVE-2026-1 fixSoon x *")
	if _, ok := w.s.urgents.of["component:default/api"]; ok {
		t.Error("what was fixed stays in memory")
	}
}

// TestAsksLittle: permissions are asked only about what an answer tells of.
func TestAsksLittle(t *testing.T) {
	entities := shop()
	for i := range 60 {
		entities = append(entities, thing("Component", fmt.Sprintf("s%d", i), map[string]any{}))
	}
	w := newTestWorld(t, storeOf(t), entities...)
	w.deploy(prod, "1.0", digest("a"))
	w.scan("scans", imageName+"@"+digest("a"), vulnerabilities, vuln("CVE-2026-1", findings.Critical, "x@1"))
	w.step()
	for path, most := range map[string]int64{"?limit=10": 10, "?show=problems": 1, "?show=notScanned&limit=5": 5} {
		w.checks.Store(0)
		if w.ask("alice", api+"/overview"+path, 200); w.checks.Load() == 0 || w.checks.Load() > most {
			t.Errorf("%s asks %d, want at most %d", path, w.checks.Load(), most)
		}
	}
	type answer struct {
		List struct{ Items []unitJSON }
	}
	for who, open := range map[string]bool{"alice": true, "bob": false} {
		for _, u := range ask[answer](w, who, api+"/overview?limit=10").List.Items {
			if u.Open != open {
				t.Errorf("%s: %s is open %v", who, u.Ref, u.Open)
			}
		}
	}
}
