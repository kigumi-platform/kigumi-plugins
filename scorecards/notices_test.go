package main

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/store/storetest"
)

// notes takes the notifications sent since the last call, each as
// "topic to: title | body | link".
func (w *worker) notes() []string {
	w.t.Helper()
	w.core.mu.Lock()
	defer w.core.mu.Unlock()
	var out []string
	for _, n := range w.core.notes {
		var to []string
		for _, r := range n["to"].([]any) {
			to = append(to, strings.TrimPrefix(r.(string), "group:default/"))
		}
		link, _ := n["link"].(string)
		out = append(out, n["topic"].(string)+" "+strings.Join(to, ",")+": "+n["title"].(string)+" | "+n["body"].(string)+" | "+link)
	}
	w.core.notes = nil
	slices.Sort(out)
	return out
}

// told is what is sent once the clock moved on by after.
func (w *worker) told(what string, tl *teller, after time.Duration, want ...string) {
	w.t.Helper()
	w.now = w.now.Add(after)
	if err := tl.step(w.t.Context()); err != nil {
		w.t.Fatalf("%s: %v", what, err)
	}
	got := w.notes()
	if !slices.Equal(got, want) {
		w.t.Errorf("%s:\n got %q\nwant %q", what, got, want)
	}
}

func owned(name, owner string, spec obj) obj {
	e := comp("default", name, spec)
	e["spec"].(obj)["owner"] = owner
	return e
}

// Owners hear once of what dropped, together, and not of what is made up
// for; a changed scorecard is one notification.
func TestDropNotices(t *testing.T) {
	storetest.Run(t, migrations, func(t *testing.T, env *storetest.Env) {
		src := scan()
		w := newWorker(harnessOn(t, env.Open(t), src))
		tl := &teller{s: w.s}
		live := obj{"lifecycle": "production"}
		all := []obj{owned("a", "dev", live), owned("b", "dev", live), owned("c", "ops", live)}
		for _, n := range []string{"a", "b", "c"} {
			src.values["component:default/"+n] = obj{"v.critical": 0.0}
		}
		w.core.set(append(all, readyCard(readyChecks()...))...)
		w.must(0)
		w.told("a first result", tl, time.Hour)

		critical := func(n float64, names ...string) {
			src.at = w.now
			for _, name := range names {
				src.values["component:default/"+name]["v.critical"] = n
				w.s.pending.add("component:default/" + name)
			}
			w.must(time.Second)
		}
		const page = "/scorecards/?owner=group%3Adefault%2F"
		const card = "&scorecard=scorecard.scorecard.kigumi%3Akigumi-system%2Fready"
		critical(1, "a", "b", "c")
		w.told("too soon", tl, time.Minute)
		critical(0, "b")
		w.told("one each", tl, 2*time.Minute,
			"level-dropped dev: a dropped to Bronze on ready | a was at Silver and is now at Bronze. To get back up, fix: T safe. | /catalog/component/default/a",
			"level-dropped ops: c dropped to Bronze on ready | c was at Silver and is now at Bronze. To get back up, fix: T safe. | /catalog/component/default/c")
		w.told("told already", tl, time.Hour)

		critical(0, "a", "c")
		critical(1, "a", "b")
		w.core.noteStatus = 503
		w.now = w.now.Add(3 * time.Minute)
		if err := tl.step(t.Context()); err == nil {
			t.Error("a notification that isn't taken is no error")
		}
		w.core.noteStatus = 0
		w.told("not asked again at once", tl, time.Second)
		w.told("together, once notifications are back", tl, time.Minute,
			"level-dropped dev: 2 of your entities dropped a level on ready | a: Silver → Bronze. Fix: T safe\nb: Silver → Bronze. Fix: T safe | "+page+"dev"+card)

		// A stricter scorecard.
		critical(0, "a", "b", "c")
		strict := readyChecks()
		strict[0] = chk("live", "bronze", "false")
		w.core.set(append(all, readyCard(strict...))...)
		w.now = w.now.Add(time.Minute)
		w.s.sets.Invalidate()
		w.told("not measured yet", tl, 0)
		w.must(time.Minute)
		w.told("a changed scorecard", tl, 3*time.Minute,
			"scorecard-changed dev: ready changed: 2 entities of yours dropped a level | The scorecard, its levels or an exemption changed, not your entities.\n\na: Silver → Not rated. Fix: T live\nb: Silver → Not rated. Fix: T live | "+page+"dev"+card,
			"scorecard-changed ops: ready changed: 1 entity of yours dropped a level | The scorecard, its levels or an exemption changed, not your entities.\n\nc was at Silver and is now at Not rated. To get back up, fix: T live. | /catalog/component/default/c")

		// One that tells nobody.
		quiet := readyCard(readyChecks()...)
		quiet["spec"].(obj)["notify"] = false
		w.core.set(append(all, quiet)...)
		w.must(time.Minute)
		critical(1, "a")
		w.told("notify: false", tl, 3*time.Minute)
		// Too old to be news.
		w.core.set(append(all, readyCard(readyChecks()...))...)
		w.must(time.Minute)
		critical(0, "a")
		critical(1, "a")
		w.told("a day late", tl, 25*time.Hour)
		if ns, err := w.s.rec.notices(t.Context()); err != nil || len(ns) != 0 {
			t.Errorf("left: %v %v", ns, err)
		}
	})
}

// Goals and exemptions are told on each of the days before, once.
func TestDateNotices(t *testing.T) {
	storetest.Run(t, migrations, func(t *testing.T, env *storetest.Env) {
		src := scan()
		for _, n := range []string{"b", "c"} {
			src.values["component:default/"+n] = obj{"v.critical": 1.0}
		}
		w := newWorker(harnessOn(t, env.Open(t), src))
		tl := &teller{s: w.s}
		live := obj{"lifecycle": "production"}
		card := readyCard(readyChecks()...)
		by := testNow.AddDate(0, 0, 20)
		card["spec"].(obj)["goals"] = []any{obj{"id": "silver", "title": "All Silver", "level": "silver", "by": by.Format(time.DateOnly)},
			obj{"id": "bronze", "title": "All Bronze", "level": "bronze", "by": by.Format(time.DateOnly)}}
		x := exemptionOf("kigumi-system", "legacy", "kigumi-system/ready", testNow.AddDate(0, 0, 10).Format(time.DateOnly), []any{"safe"}, "c")
		x["spec"].(obj)["owner"] = "platform"
		w.core.set(card, x, owned("a", "dev", live), owned("b", "dev", live), owned("c", "ops", live))
		w.must(0)
		last := testNow.AddDate(0, 0, 11).Format("Jan 2, 2006")
		w.told("14 days before", tl, 0,
			"exemption-ending ops,platform: Exemption ends in 10 days: legacy | From "+last+" on, these checks of ready count again: T safe. Fix them before then, or ask for a later date. | /catalog/scorecardexemption.scorecard.kigumi/kigumi-system/legacy")
		w.told("told already", tl, 2*time.Hour)
		pass := func(days int) {
			src.at = w.now.AddDate(0, 0, days)
			w.must(time.Duration(days) * 24 * time.Hour)
		}
		pass(7)
		goal := " | 1 entity of yours still to reach Silver on ready by " + by.Format("Jan 2, 2006") + ": b. | /scorecards/?owner=group%3Adefault%2Fdev&scorecard=scorecard.scorecard.kigumi%3Akigumi-system%2Fready"
		got := func() []string { return w.notes() }
		if err := tl.step(t.Context()); err != nil {
			t.Fatal(err)
		}
		if g := got(); len(g) != 2 || !strings.Contains(g[0], "Exemption ends in 3 days: legacy") || g[1] != "goal-near dev: Goal due in 13 days: All Silver"+goal {
			t.Errorf("a week later: %q", g)
		}
		w.told("told already", tl, 2*time.Hour)

		// The exemption is over, and c is behind too.
		pass(10)
		if err := tl.step(t.Context()); err != nil {
			t.Fatal(err)
		}
		if g := got(); !slices.ContainsFunc(g, func(s string) bool { return strings.HasPrefix(s, "goal-near ops: Goal due in 3 days") }) {
			t.Errorf("3 days before: %q", g)
		}
	})
}

// A change tells open pages: each entity's, or the scorecard's when there
// are many.
func TestHints(t *testing.T) {
	storetest.Run(t, migrations, func(t *testing.T, env *storetest.Env) {
		w := newWorker(harnessOn(t, env.Open(t), scan()))
		published := func() string {
			t.Helper()
			ctx, stop := context.WithCancel(t.Context())
			stop()
			w.s.events.Run(ctx) // sends what waits, and ends
			w.core.mu.Lock()
			defer w.core.mu.Unlock()
			var out []string
			for _, e := range w.core.published {
				b, _ := json.Marshal(e["to"])
				out = append(out, e["subject"].(string)+" "+string(b))
			}
			w.core.published = nil
			return strings.Join(out, "; ")
		}
		card := readyCard(readyChecks()...)
		card["spec"].(obj)["owner"] = "platform"
		es := []obj{card, owned("a", "dev", nil), owned("b", "not a ref!", nil)}
		w.core.set(es...)
		w.must(0)
		if got, want := published(), `component:default/a ["group:default/dev","group:default/platform"]; component:default/b ["group:default/platform"]`; got != want {
			t.Errorf("new: %s, want %s", got, want)
		}
		w.s.pending.add("component:default/a")
		w.must(time.Minute)
		if got := published(); got != "" {
			t.Errorf("nothing changed: %s", got)
		}
		for i := range maxHints + 1 {
			es = append(es, owned("many-"+string(rune('a'+i/26))+string(rune('a'+i%26)), "dev", nil))
		}
		w.core.set(es...)
		w.s.pending.mark(true, false, false)
		w.must(time.Hour)
		if got, want := published(), ready+` ["group:default/platform"]`; got != want {
			t.Errorf("many: %s, want %s", got, want)
		}
	})
}

func TestNear(t *testing.T) {
	day := func(n int) time.Time { return day(testNow).AddDate(0, 0, n) }
	for _, c := range []struct {
		days []int
		left int
		want int
		ok   bool
	}{{defaultDays, 15, 0, false}, {defaultDays, 14, 14, true}, {defaultDays, 4, 14, true}, {defaultDays, 3, 3, true}, {defaultDays, 0, 3, true}, {defaultDays, -1, 0, false}, {nil, 1, 0, false}, {[]int{0, 30}, 0, 0, true}} {
		if d, ok := near(c.days, day(c.left), testNow); d != c.want || ok != c.ok {
			t.Errorf("%v, %d left: %d %v", c.days, c.left, d, ok)
		}
	}
}

func TestNotifyConfig(t *testing.T) {
	for raw, want := range map[string]string{
		`{}`:                                                     "[14 3] [14 3]",
		`{"notify": {"goalDays": [30]}}`:                         "[30] [14 3]",
		`{"notify": {"exemptionDays": []}}`:                      "[14 3] []",
		`{"notify": {"goalDays": [-1]}}`:                         "invalid config: notify.goalDays[0]: 0 to 365 days",
		`{"notify": {"exemptionDays": [7, 366]}}`:                "invalid config: notify.exemptionDays[1]: 0 to 365 days",
		`{"notify": {"goalDays": [1,2,3,4,5,6,7,8,9,10,11,12]}}`: fmt.Sprintf("invalid config: notify.goalDays: at most %d", maxDays),
	} {
		c, err := parseConfig([]byte(raw))
		got := fmt.Sprint(err)
		if err == nil {
			got = fmt.Sprint(c.goalDays, c.exemptionDays)
		}
		if got != want {
			t.Errorf("%s: %s, want %s", raw, got, want)
		}
	}
}
