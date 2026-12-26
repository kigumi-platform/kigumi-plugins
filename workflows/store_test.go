package main

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/store"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/store/storetest"
)

func testDB(t testing.TB, dir string) *store.DB {
	t.Helper()
	db, err := store.Open(context.Background(), store.Options{DataDir: dir, Migrations: migrations})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

// What the triggers were at is the same for the replica that goes on.
func TestStateKept(t *testing.T) {
	storetest.Run(t, migrations, func(t *testing.T, e *storetest.Env) {
		s := newServer(testToken, e.Open(t))
		ev := leading(t, s)
		at := time.Date(2026, 12, 1, 9, 0, 0, 5, time.UTC)
		run := func(id string, after time.Duration) queuedRun {
			return queuedRun{Workflow: "workflow:default/b", Trigger: "t", Queued: at.Add(after), Decision: decision{Run: id}, Body: map[string]any{"id": id}}
		}
		want := triggerState{
			Active: []activeRun{{ID: "2", Engine: "e", Started: at}, {ID: "1", Engine: "e", Started: at.Add(time.Second)}},
			Queued: map[string][]queuedRun{"k#a": {run("z", 0), run("a", time.Second)}},
			Waiting: map[string][]waitingEvent{triggerKey("workflow:default/b", "t"): {
				{Seq: 9, Event: scmEvent{ID: "x", Data: json.RawMessage(`{}`)}, Workflow: "workflow:default/b", Trigger: "t", Since: at},
				{Seq: 10, Event: scmEvent{ID: "a", Data: json.RawMessage(`{}`)}, Workflow: "workflow:default/b", Trigger: "t", Since: at}}},
			Chained:    map[string]time.Time{"workflow:default/b#t#run:1": at},
			ChainSince: map[string]time.Time{"workflow:default/b#t": at},
		}
		ev.mu.Lock()
		ev.state = want
		ev.scm.cursor, ev.scm.since = "7", at
		ev.saveState()
		ev.mu.Unlock()
		again := leading(t, s)
		if !reflect.DeepEqual(again.state, want) || again.scm.cursor != "7" || !again.scm.since.Equal(at) || again.registry.since.IsZero() {
			t.Errorf("got %+v\nwant %+v\ncursor %q since %s", again.state, want, again.scm.cursor, again.scm.since)
		}
		// One that was being started when the plugin stopped is due again.
		again.mu.Lock()
		again.state.Queued = map[string][]queuedRun{}
		again.state.Starting = []heldRun{{Key: "k", Run: run("s", 0)}}
		again.saveState()
		again.mu.Unlock()
		if st := leading(t, s).state; len(st.Starting) != 0 || len(st.Queued["k"]) != 1 || st.Queued["k"][0].NotBefore.IsZero() {
			t.Errorf("being started: %+v", st)
		}
	})
}

func TestDecisionLog(t *testing.T) {
	storetest.Run(t, migrations, func(t *testing.T, e *storetest.Env) {
		now := time.Now().UTC()
		l := &decisionLog{db: e.Open(t), now: func() time.Time { return now }}
		for i := range 6 {
			l.add(decision{Time: now, Workflow: "w", Trigger: fmt.Sprint("t", i%2), Event: fmt.Sprint(i), Result: results[i%3]})
		}
		l.add(decision{Time: now.Add(-8 * 24 * time.Hour), Workflow: "w", Event: "old"})
		l.add(decision{Time: now, Workflow: "other", Event: "other"})
		read := func(before int64, limit int, rs []string, trigger string) (string, int64) {
			items, next, err := l.list(t.Context(), "w", before, limit, rs, trigger)
			if err != nil {
				t.Fatal(err)
			}
			var ids []string
			for _, d := range items {
				ids = append(ids, d.Event)
			}
			return strings.Join(ids, " "), next
		}
		first, next := read(0, 4, nil, "")
		rest, end := read(next, 4, nil, "")
		if first != "5 4 3 2" || rest != "1 0" || end != 0 {
			t.Errorf("%s, then %s, %d", first, rest, end)
		}
		if got, _ := read(0, 9, results[:2], "t0"); got != "4 0" {
			t.Errorf("filtered: %s", got)
		}
		if err := l.prune(t.Context()); err != nil {
			t.Fatal(err)
		}
		var n int
		if err := l.db.Row(t.Context(), `SELECT count(*) FROM decisions`, nil, &n); err != nil || n != 7 {
			t.Errorf("%d kept, %v", n, err)
		}
	})
}

// An approval is decided once, whoever asks; one whose decision was cut
// short waits again; one approved is started by whoever runs the triggers.
func TestApprovalStore(t *testing.T) {
	storetest.Run(t, migrations, func(t *testing.T, e *storetest.Env) {
		s := newServer(testToken, e.Open(t))
		ev := newEvaluator(s)
		ctx := t.Context()
		now := time.Now()
		s.now = func() time.Time { return now }
		add := func(id, event string, pr int) int {
			replaced, known, err := ev.addApproval(ctx, approval{ID: id, Workflow: "w", Trigger: "t", PullRequest: pr, Event: scmEvent{ID: event, Data: json.RawMessage(`{}`)}, Created: now})
			if err != nil {
				t.Fatal(err)
			}
			if known {
				return -1
			}
			return len(replaced)
		}
		if a, b, c := add("1", "e1", 9), add("2", "e1", 9), add("3", "e2", 9); a != 0 || b != -1 || c != 1 {
			t.Errorf("added %d %d %d", a, b, c)
		}
		is := func(what string, want bool) func(bool, error) {
			return func(got bool, err error) {
				t.Helper()
				if err != nil || got != want {
					t.Errorf("%s: %v %v", what, got, err)
				}
			}
		}
		is("claimed", true)(ev.claim(ctx, "3"))
		is("claimed twice", false)(ev.claim(ctx, "3"))
		now = now.Add(claimFor + time.Second)
		is("cut short", true)(ev.claim(ctx, "3"))
		ev.unclaim(ctx, "3")
		is("given back", true)(ev.claim(ctx, "3"))
		is("accepted", true)(ev.accept(ctx, "3", "user:default/a"))
		is("accepted twice", false)(ev.accept(ctx, "3", "user:default/b"))
		is("claimed once accepted", false)(ev.claim(ctx, "3"))
		if got, err := ev.approvalsOf(ctx, "w"); err != nil || len(got) != 0 {
			t.Errorf("waits still: %v %v", got, err)
		}
		// A newer commit leaves what was approved.
		if n := add("4", "e3", 9); n != 0 {
			t.Errorf("replaced %d", n)
		}
		for i := range maxApprovals {
			now = now.Add(time.Millisecond)
			add(fmt.Sprint("m", i), fmt.Sprint("m", i), 100+i)
		}
		got, err := ev.approvalsOf(ctx, "w")
		if err != nil || len(got) != maxApprovals || got[0].ID != "m0" {
			t.Errorf("%d kept, %v", len(got), err)
		}
	})
}

// With the database away, what needs it answers 503 and an event waits.
func TestStoreDown(t *testing.T) {
	tw := newTrigWorld(t, `{"name": "pr", "serviceAccount": "ci", "repository": {"ref": "acme", "pullRequest": {"forks": "approve"}}}`)
	db, err := store.Open(t.Context(), store.Options{URL: "postgres://127.0.0.1:1/none", Migrations: migrations})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	tw.s.db = db
	tw.ev = newEvaluator(tw.s)
	tw.s.evaluator = tw.ev
	base := apiPath + "/default/build/triggers/"
	for _, c := range [][3]string{{"GET", "activity", ""}, {"GET", "approvals", ""}, {"POST", "approvals/0123456789abcdef", `{"approve": true}`}} {
		if rec := tw.call(c[0], base+c[1], c[2]); rec.Code != 503 || !strings.Contains(rec.Body.String(), "store_unavailable") {
			t.Errorf("%s %s: %d %s", c[0], c[1], rec.Code, rec.Body)
		}
	}
	fork := strings.Replace(mainPush, `"filesComplete": true`, `"filesComplete": true, "pullRequest": {"number": 9, "action": "opened", "fork": true}`, 1)
	tw.push(eventPullRequest, fork)
	ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer cancel()
	tw.ev.catchUpFeed(ctx, tw.ev.scm)
	if ctx.Err() == nil || tw.ev.scm.cursor != "" {
		t.Errorf("passed over: cursor %q", tw.ev.scm.cursor)
	}
}
