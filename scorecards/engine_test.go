package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/catalog"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/facts"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/store/storetest"
)

// worker is an engine whose clock and steps a test turns.
type worker struct {
	*harness
	e   *engine
	now time.Time
}

func newWorker(h *harness) *worker {
	w := &worker{h, &engine{s: h.s, retry: map[string]time.Time{}}, testNow}
	h.s.now = func() time.Time { return w.now }
	return w
}

// step moves the clock on and works once; the catalog is read again.
func (w *worker) step(after time.Duration) error {
	w.now = w.now.Add(after)
	w.s.registry.Invalidate()
	w.s.registry.Load(w.t.Context())
	w.s.sets.Invalidate()
	return w.e.work(w.t.Context())
}

func (w *worker) must(after time.Duration) {
	w.t.Helper()
	if err := w.step(after); err != nil {
		w.t.Fatal(err)
	}
}

func (w *worker) get(path string, v any) int {
	w.t.Helper()
	rec := w.call("GET", "/_kigumi/cap/scorecard.v1"+path, "", "bob")
	if rec.Code == 200 {
		if err := json.Unmarshal(rec.Body.Bytes(), v); err != nil {
			w.t.Fatal(err)
		}
	}
	return rec.Code
}

// at is where a component in default stands on the first scorecard it has a
// result on, as "level score, check status ...".
func (w *worker) at(name string) string {
	w.t.Helper()
	var got struct{ Items []resultJSON }
	if code := w.get("/entities/component/default/"+name+"/results", &got); code != 200 {
		return http.StatusText(code)
	}
	if len(got.Items) == 0 {
		return "none"
	}
	r := got.Items[0]
	out := string(r.State) + " " + r.Level
	if r.Score != nil {
		out += fmt.Sprintf(" %d", *r.Score)
	}
	for _, k := range r.Checks {
		out += " " + k.ID + "=" + string(k.Status)
	}
	return out
}

func (w *worker) is(what, name, want string) {
	w.t.Helper()
	if got := w.at(name); got != want {
		w.t.Errorf("%s: %s is %q, want %q", what, name, got, want)
	}
}

// history are the changes of a component, latest first, as "reason from>to".
func (w *worker) history(card, name string) string {
	w.t.Helper()
	var got struct {
		Items []struct {
			From, To standingJSON
			Reason   string
		}
	}
	if code := w.get("/entities/component/default/"+name+"/changes?scorecard="+card, &got); code != 200 {
		return http.StatusText(code)
	}
	var out []string
	for _, c := range got.Items {
		out = append(out, c.Reason+" "+c.From.Level+">"+c.To.Level)
	}
	return strings.Join(out, ", ")
}

const ready = cardKind + ":kigumi-system/ready"

func readyCard(checks ...obj) obj { return scorecard("kigumi-system", "ready", nil, checks...) }

func readyChecks() []obj {
	return []obj{chk("live", "bronze", `entity.spec.?lifecycle.orValue("") == "production"`), chk("safe", "silver", "facts.v.critical == 0"), chk("top", "gold", "false")}
}

func scan() *source {
	return &source{name: "scan", facts: []facts.Fact{offer("v.critical", facts.Number)}, values: map[string]obj{
		"component:default/a": {"v.critical": 0.0}, "component:default/b": {"v.critical": 3.0}}}
}

// Results follow the entity, the facts and the scorecard, and say which it
// was.
func TestEngine(t *testing.T) {
	storetest.Run(t, migrations, func(t *testing.T, env *storetest.Env) {
		src := scan()
		w := newWorker(harnessOn(t, env.Open(t), src))
		live := obj{"lifecycle": "production"}
		w.core.set(readyCard(readyChecks()...), comp("default", "a", live), comp("default", "b", nil))
		w.must(0)
		w.is("first", "a", "rated silver 66 live=pass safe=pass top=fail")
		w.is("first", "b", "rated  0 live=fail safe=fail top=fail")
		if got := w.history(ready, "a"); got != "" {
			t.Errorf("a first result is no change: %s", got)
		}

		w.core.set(readyCard(readyChecks()...), comp("default", "a", live), comp("default", "b", live))
		w.must(time.Minute)
		w.is("before it is told", "b", "rated  0 live=fail safe=fail top=fail")
		w.s.heard(catalog.Change{Kind: "component", Namespace: "default", Name: "b", Change: catalog.Updated})
		w.must(time.Minute)
		w.is("entity", "b", "rated bronze 33 live=pass safe=fail top=fail")

		src.values["component:default/b"]["v.critical"] = 0.0
		src.at = w.now
		w.s.pending.add("component:default/b")
		w.must(time.Minute)
		w.is("fact", "b", "rated silver 66 live=pass safe=pass top=fail")

		// A new name of a level or check is no change; another rule is.
		card := readyCard(readyChecks()[:2]...)
		card["spec"].(obj)["checks"] = append(card["spec"].(obj)["checks"].([]any), chk("top", "gold", "true"))
		w.core.set(card, comp("default", "a", live), comp("default", "b", live))
		w.must(time.Minute)
		w.is("scorecard", "b", "rated gold 100 live=pass safe=pass top=pass")
		if got, want := w.history(ready, "b"), "scorecard silver>gold, fact bronze>silver, entity >bronze"; got != want {
			t.Errorf("history %q, want %q", got, want)
		}

		// Gone from the catalog, or no longer selected.
		w.core.set(card, comp("default", "a", live))
		w.s.pending.add("component:default/b")
		w.must(time.Minute)
		if rows, err := w.s.rec.entities(t.Context(), ready); err != nil || len(rows) != 1 {
			t.Errorf("%v %v", rows, err)
		}
		w.core.set(comp("default", "a", live))
		w.must(time.Minute)
		if rows, err := w.s.rec.of(t.Context(), "component:default/a"); err != nil || len(rows) != 0 {
			t.Errorf("a scorecard that is gone: %v %v", rows, err)
		}
		// It comes back with its history.
		w.core.set(card, comp("default", "a", live), comp("default", "b", live))
		w.must(time.Minute)
		w.is("back", "b", "rated gold 100 live=pass safe=pass top=pass")
		if got, want := w.history(ready, "b"), "scorecard silver>gold, fact bronze>silver, entity >bronze"; got != want {
			t.Errorf("history once back %q, want %q", got, want)
		}
	})
}

// A source that is away, or a catalog that restarts, lowers nobody's level.
func TestNoFalseDrops(t *testing.T) {
	storetest.Run(t, migrations, func(t *testing.T, env *storetest.Env) {
		db := env.Open(t)
		src := scan()
		card, a := readyCard(readyChecks()...), comp("default", "a", obj{"lifecycle": "production"})
		w := newWorker(harnessOn(t, db, src))
		w.core.set(card, a)
		w.must(0)
		silver := "rated silver 66 live=pass safe=pass top=fail"
		w.is("first", "a", silver)

		src.down = true
		w.must(2 * time.Hour)
		w.is("source away", "a", silver)

		// Another process, which has never heard from the source.
		w2 := newWorker(harnessOn(t, db, src))
		w2.now = w.now
		w2.core.set(card, a)
		w2.must(2 * time.Hour)
		w2.is("source away since the start", "a", silver)

		w2.core.incomplete = true
		w2.core.set(card)
		if err := w2.step(2 * time.Hour); err == nil {
			t.Error("worked with a catalog that has not listed everything")
		}
		w2.core.set(card, a)
		w2.is("catalog incomplete", "a", silver)
		w2.core.incomplete = false

		w2.must(48 * time.Hour)
		w2.is("too old", "a", "rated bronze 50 live=pass safe=unknown top=fail")
		if got := w2.history(ready, "a"); got != "fact silver>bronze" {
			t.Errorf("history %q", got)
		}
	})
}

// When the replica that works stops, another goes on from the same records.
func TestTakeover(t *testing.T) {
	storetest.Run(t, migrations, func(t *testing.T, env *storetest.Env) {
		live := obj{"lifecycle": "production"}
		start := func(es ...obj) (*worker, func()) {
			w := newWorker(harnessOn(t, env.Open(t), scan()))
			w.core.set(es...)
			w.s.registry.Load(t.Context())
			ctx, cancel := context.WithCancel(t.Context())
			done := make(chan struct{})
			go func() { defer close(done); w.s.rec.db.Lead(ctx, "results", w.s.lead) }()
			return w, func() { cancel(); <-done; w.s.rec.db.Close() } // SQLite takes one replica at a time
		}
		until := func(w *worker, what, want string) {
			t.Helper()
			for end := time.Now().Add(20 * time.Second); w.at("a") != want; time.Sleep(50 * time.Millisecond) {
				if time.Now().After(end) {
					t.Fatalf("%s: %q, want %q", what, w.at("a"), want)
				}
			}
		}
		first, stop := start(readyCard(readyChecks()...), comp("default", "a", live))
		silver := "rated silver 66 live=pass safe=pass top=fail"
		until(first, "the first", silver)
		// What changed while nobody worked is found, the scorecard here.
		card := readyCard(readyChecks()[:2]...)
		card["spec"].(obj)["checks"] = append(card["spec"].(obj)["checks"].([]any), chk("top", "gold", "true"))
		stop()
		second, stop := start(card, comp("default", "a", live))
		defer stop()
		until(second, "the second", "rated gold 100 live=pass safe=pass top=pass")
		if got := second.history(ready, "a"); got != "scorecard silver>gold" {
			t.Errorf("history %q", got)
		}
	})
}

// Exemptions and start dates count by the day.
func TestDates(t *testing.T) {
	w := newWorker(newHarness(t))
	later := chk("later", "bronze", "false")
	later["startsOn"] = "2026-06-17"
	w.core.set(readyCard(chk("no", "bronze", "false"), later, chk("s", "silver", "true"), chk("g", "gold", "true")), comp("default", "a", nil), comp("default", "b", nil),
		exemptionOf("kigumi-system", "x", "kigumi-system/ready", "2026-06-15", []any{"no"}, "a"))
	w.must(0)
	w.is("exempt", "a", "rated gold 100 no=exempt later=upcoming s=pass g=pass")
	w.is("not exempt", "b", "rated  66 no=fail later=upcoming s=pass g=pass")
	w.must(24 * time.Hour)
	w.is("exemption ended", "a", "rated  66 no=fail later=upcoming s=pass g=pass")
	w.must(24 * time.Hour)
	w.is("check started", "a", "rated  50 no=fail later=fail s=pass g=pass")
	if got := w.history(ready, "a"); got != "scorecard >, scorecard gold>" {
		t.Errorf("history %q", got)
	}
}

// More changes than are looked at one by one are a sweep, but not one after
// another; and a sweep goes through every page.
func TestSweeps(t *testing.T) {
	w := newWorker(newHarness(t))
	es := []obj{readyCard(chk("a", "bronze", "true"), chk("s", "silver", "true"), chk("g", "gold", "has(entity.spec.system)"))}
	for i := range 250 {
		es = append(es, comp("default", fmt.Sprintf("c%03d", i), nil))
	}
	w.core.set(es...)
	w.must(0)
	first := w.e.swept[ready].at
	rows, err := w.s.rec.entities(t.Context(), ready)
	if err != nil || len(rows) != 250 {
		t.Fatalf("%d %v", len(rows), err)
	}
	for i := range maxPending + 1 {
		w.s.pending.add(fmt.Sprintf("component:default/x%d", i))
	}
	w.must(10 * time.Second)
	if w.e.swept[ready].at != first {
		t.Error("swept again after 10 seconds")
	}
	w.must(time.Minute)
	if w.e.swept[ready].at == first {
		t.Error("the bulk change is forgotten")
	}
	var n int
	if err := w.s.rec.db.Row(t.Context(), `SELECT entities FROM totals WHERE scorecard = ? AND day = ? AND level_id = ?`, []any{ready, "2026-06-15", "silver"}, &n); err != nil || n != 250 {
		t.Errorf("totals %d %v", n, err)
	}
	if err := w.s.rec.purge(t.Context(), w.now.Add(keepFor+48*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := w.s.rec.db.Row(t.Context(), `SELECT COUNT(*) FROM totals`, nil, &n); err != nil || n != 0 {
		t.Errorf("after 400 days: %d %v", n, err)
	}
	if rec := w.call("GET", "/_kigumi/metrics", "", ""); !strings.Contains(rec.Body.String(), `scorecards_results{level="silver",scorecard="`+ready+`",state="rated"} 250`) {
		t.Error("no scorecards_results")
	}
}

// A scorecard that is for nothing asks no plugin for facts of nothing.
func TestForNothing(t *testing.T) {
	src := scan()
	w := newWorker(newHarness(t, src))
	w.core.set(readyCard(readyChecks()...))
	w.must(0)
	if len(src.asked) != 0 {
		t.Errorf("asked %q", src.asked)
	}
}

// People see results of what they can read, on scorecards they can read,
// and never a sensitive value.
func TestWhoSeesResults(t *testing.T) {
	src := scan()
	secret := offer("v.secret", facts.String)
	secret.Sensitive = true
	src.facts = append(src.facts, secret)
	src.values["component:default/a"]["v.secret"] = "hush"
	w := newWorker(newHarness(t, src))
	w.core.set(readyCard(chk("n", "bronze", "facts.v.critical == 0"), chk("s", "silver", `facts.v.secret == "hush"`), chk("g", "gold", "true")), comp("default", "a", nil), comp("default", "b", nil))
	w.must(0)
	path := "/_kigumi/cap/scorecard.v1/entities/component/default/a/results"
	body := w.call("GET", path, "", "bob").Body.String()
	if strings.Contains(body, "hush") || !strings.Contains(body, `"name":"v.secret","sensitive":true`) || !strings.Contains(body, `"name":"v.critical","value":0`) {
		t.Errorf("%s", body)
	}
	if rec := w.call("GET", path, "", ""); rec.Code != 401 {
		t.Errorf("without a person: %d", rec.Code)
	}
	changes := "/entities/component/default/a/changes"
	var any struct{}
	for q, want := range map[string]int{"": 400, "?scorecard=x&limit=0": 400, "?scorecard=x": 404, "?scorecard=" + ready: 200} {
		if code := w.get(changes+q, &any); code != want {
			t.Errorf("changes%s: %d, want %d", q, code, want)
		}
	}
	w.core.hidden = map[string]bool{"component:default/b": true, ready: true}
	w.is("a hidden entity", "b", "Not Found")
	w.is("a hidden scorecard", "a", "none")
	if code := w.get(changes+"?scorecard="+ready, &any); code != 404 {
		t.Errorf("a hidden scorecard's changes: %d", code)
	}
	w.core.hidden = nil
	w.s.rec.db.Close()
	if code := w.get("/entities/component/default/a/results", &any); code != 503 {
		t.Errorf("without the records: %d", code)
	}
}

// A fact source that can't tell yet, as while it starts, is asked again
// after a minute, and less often the longer it stays away.
func TestLateFacts(t *testing.T) {
	src := scan()
	w := newWorker(newHarness(t, src))
	w.core.set(readyCard(readyChecks()...), comp("default", "a", obj{"lifecycle": "production"}))
	w.s.registry.Load(t.Context()) // it says what it offers, and then nothing
	src.failing = true
	w.must(0)
	w.is("starting", "a", "rated bronze 50 live=pass safe=unknown top=fail")
	w.must(30 * time.Second)
	n := src.queries
	w.must(31 * time.Second) // asked again: still nothing, so two minutes now
	if src.queries != n+1 {
		t.Errorf("asked %d times after a minute", src.queries-n)
	}
	w.must(90 * time.Second)
	if src.queries != n+1 {
		t.Error("asked again too soon")
	}
	src.failing = false
	w.must(31 * time.Second)
	w.is("there", "a", "rated silver 66 live=pass safe=pass top=fail")
	n = src.queries
	w.must(30 * time.Minute)
	if src.queries != n {
		t.Error("asked again with nothing missing")
	}
}

// A source that tells it knows more is asked within seconds while facts are
// missing, but not for ever.
func TestLateFactsTold(t *testing.T) {
	src := scan()
	w := newWorker(newHarness(t, src))
	w.core.set(readyCard(readyChecks()...), comp("default", "a", obj{"lifecycle": "production"}))
	w.s.registry.Load(t.Context())
	src.failing = true
	w.must(0)
	n := src.queries
	for range 6 {
		w.s.pending.mark(true, false, false)
		w.must(toldGap)
	}
	if got := src.queries - n; got != 3 {
		t.Errorf("asked %d times in a minute, want 3", got)
	}

	src = scan()
	w = newWorker(newHarness(t, src))
	w.core.set(readyCard(readyChecks()...), comp("default", "a", obj{"lifecycle": "production"}))
	w.s.registry.Load(t.Context())
	src.failing = true
	w.must(0)
	src.failing = false
	w.s.pending.mark(true, false, false)
	w.must(toldGap)
	w.is("told", "a", "rated silver 66 live=pass safe=pass top=fail")
	n = src.queries
	w.s.pending.mark(true, false, false)
	w.must(toldGap)
	if src.queries != n {
		t.Error("asked again after 10 seconds with nothing missing")
	}
}
