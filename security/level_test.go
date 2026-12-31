package main

import (
	"testing"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/findings"
)

var days = [4]int{plan: 90, fixSoon: 30, fixNow: 7}

func on(ms ...mark) (has [marks]bool) {
	for _, m := range ms {
		has[m] = true
	}
	return has
}

func TestLevels(t *testing.T) {
	for m, l := range levelOf {
		if l[notDeployed] > l[runs] || l[runs] > l[inProduction] {
			t.Errorf("mark %d is less urgent further on: %v", m, l)
		}
	}
	for _, c := range []struct {
		name  string
		marks [marks]bool
		want  [wheres]level
	}{
		{"attacked", on(exploited), [wheres]level{fixSoon, fixNow, fixNow}},
		{"a secret", on(leaked), [wheres]level{fixNow, fixNow, fixNow}},
		{"critical", on(severe, serious), [wheres]level{plan, plan, fixSoon}},
		{"likely", on(probable), [wheres]level{later, later, fixSoon}},
		{"likely and high", on(probable, serious), [wheres]level{later, plan, fixSoon}},
		{"high", on(serious), [wheres]level{later, plan, plan}},
		{"nothing", on(), [wheres]level{later, later, later}},
	} {
		for w := range wheres {
			k, s := &clock{}, &since{}
			k.see(c.marks, 100)
			s.at(w, 100)
			l, due := judge(k, s, w, days)
			if l != c.want[w] {
				t.Errorf("%s, %d: %v, want %v", c.name, w, l, c.want[w])
			}
			want := day(0)
			if l != later {
				want = 100 + day(days[l])
			}
			if due != want {
				t.Errorf("%s, %d: due on day %d, want %d", c.name, w, due, want)
			}
		}
	}
}

// TestDue: a due day moves only for a reason, and never to give more time to
// what got worse.
func TestDue(t *testing.T) {
	k, s := &clock{}, &since{}
	due := func(today day, w where, ms ...mark) (level, day) {
		k.see(on(ms...), today)
		s.at(w, today)
		return judge(k, s, w, days)
	}
	check := func(what string, l level, d day, wl level, wd day) {
		t.Helper()
		if l != wl || d != wd {
			t.Errorf("%s: %v due on day %d, want %v on %d", what, l, d, wl, wd)
		}
	}
	l, d := due(100, inProduction, serious)
	check("high", l, d, plan, 190)
	l, d = due(120, inProduction, serious, probable)
	check("likely now", l, d, fixSoon, 150)
	l, d = due(125, inProduction, serious)
	check("less likely for a day", l, d, fixSoon, 150)
	l, d = due(131, inProduction, serious)
	check("six days", l, d, fixSoon, 150)
	l, d = due(132, inProduction, serious)
	check("a week", l, d, plan, 190)
	l, d = due(188, inProduction, serious, exploited)
	check("attacked two days before it is due", l, d, fixNow, 190)
	l, d = due(192, inProduction, serious, exploited)
	check("late", l, d, fixNow, 190)
}

// TestReachesProduction: a problem known for long is new to a service that
// only now gets it, and one that moves on to production has the days of
// production from then.
func TestReachesProduction(t *testing.T) {
	k, s := &clock{}, &since{}
	k.see(on(severe, serious), 10)
	k.see(on(severe, serious), 200)
	s.at(runs, 200)
	if l, d := judge(k, s, runs, days); l != plan || d != 290 {
		t.Errorf("new to it: %v due on day %d", l, d)
	}
	s.at(inProduction, 210)
	if l, d := judge(k, s, inProduction, days); l != fixSoon || d != 240 {
		t.Errorf("in production: %v due on day %d", l, d)
	}
}

func TestGoneAndBack(t *testing.T) {
	k := &clock{}
	k.see(on(serious), 10)
	if k.miss(20) || k.miss(49) {
		t.Fatal("forgotten too early")
	}
	k.see(on(serious), 49)
	if k.First != 10 || k.Gone != 0 {
		t.Errorf("back within a month it is new: %+v", k)
	}
	k.miss(60)
	if !k.miss(90) {
		t.Error("never forgotten")
	}
}

// TestBetterName: another tool that brings the CVE of what was known by
// GitHub's id doesn't make it a new problem.
func TestBetterName(t *testing.T) {
	c, err := parseConfig([]byte("{}"))
	if err != nil {
		t.Fatal(err)
	}
	pkg := &findings.Package{Name: "glob", Purl: "pkg:npm/glob@10.4.2"}
	scans := []findings.Scan{{ID: "s", Tool: "X"}}
	ghsa := result{"a", scans, []findings.Finding{{Scan: "s", Kind: findings.Vulnerability, ID: "GHSA-5j98-mcp5-4vw2", Severity: findings.High, Package: pkg}}}
	cve := result{"b", scans, []findings.Finding{{Scan: "s", Kind: findings.Vulnerability, ID: "CVE-2025-64756", Aliases: []string{"GHSA-5j98-mcp5-4vw2"}, Severity: findings.High, Package: pkg}}}
	cs := map[string]*clock{}
	tick(cs, [][]*problem{join([]result{ghsa})}, 10, &lists{}, c)
	ps := join([]result{ghsa, cve})
	if len(ps) != 1 || ps[0].ID != "CVE-2025-64756" || len(ps[0].By) != 2 {
		t.Fatalf("joined as %+v", ps)
	}
	tick(cs, [][]*problem{ps}, 20, &lists{}, c)
	if k, _ := clockOf(cs, ps[0]); len(cs) != 1 || k == nil || k.First != 10 {
		t.Errorf("clocks are %v", cs)
	}
}
