package main

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"
)

const scheduledDAG = `{"dag": {"schedule": [{"expression": "0 2 * * *"}]}}`

// TestPausesKept: pauses outlive the plugin, and a failed write keeps
// what was there.
func TestPausesKept(t *testing.T) {
	dir := t.TempDir()
	p, err := openPauses(dir)
	if err != nil {
		t.Fatal(err)
	}
	until := watchNow.Add(time.Hour)
	if err := p.set("create-service", pauseRecord{By: "user:default/alice", At: watchNow, Reason: "migration", Until: &until}); err != nil {
		t.Fatal(err)
	}
	again, err := openPauses(dir)
	if err != nil {
		t.Fatal(err)
	}
	if r, ok := again.get("create-service"); !ok || r.Reason != "migration" || !r.Until.Equal(until) || !r.At.Equal(watchNow) {
		t.Errorf("reopened: %+v %v", r, ok)
	}
	if due := again.due(watchNow); len(due) != 0 {
		t.Errorf("due before its until: %v", due)
	}
	if due := again.due(until); len(due) != 1 {
		t.Errorf("not due at its until: %v", due)
	}
	if had, err := again.forget("create-service"); !had || err != nil {
		t.Errorf("forget: %v %v", had, err)
	}
	if had, _ := again.forget("create-service"); had {
		t.Error("forgot twice")
	}
	p.path = dir + "/missing/" + pausesFileName // cannot be written
	if err := p.set("other", pauseRecord{}); err == nil {
		t.Error("no error writing where it cannot")
	}
	if _, ok := p.get("other"); ok {
		t.Error("a pause that was not written is kept")
	}
	var none *pauses
	if _, ok := none.get("x"); ok || none.due(watchNow) != nil {
		t.Error("a nil pauses has pauses")
	}
}

// TestResumeDue: a pause past its until resumes the schedule, tells the
// teams and is forgotten; one resumed since is forgotten without asking
// Dagu; one Dagu cannot resume is tried again.
func TestResumeDue(t *testing.T) {
	wd := newWorld(t)
	wd.workflows = watchedWorkflows
	wd.dag = scheduledDAG
	wd.s.now = func() time.Time { return watchNow }
	got := publishing(t, wd)
	past := watchNow.Add(-time.Minute)
	pause := func() {
		wd.s.pauses.set("create-service", pauseRecord{By: "user:default/alice", At: watchNow.Add(-time.Hour), Reason: "migration", Until: &past})
	}

	pause()
	wd.suspended, wd.suspendAns = true, 500
	wd.s.resumeDue(context.Background())
	if _, ok := wd.s.pauses.get("create-service"); !ok || len(wd.notified) != 0 {
		t.Errorf("Dagu refused, yet forgotten or told: %v", wd.notified)
	}
	wd.suspendAns = 200
	wd.s.resumeDue(context.Background())
	if _, ok := wd.s.pauses.get("create-service"); ok || wd.suspended || !slices.Equal(wd.suspends, []bool{false, false}) {
		t.Errorf("not resumed: Dagu asked %v", wd.suspends)
	}
	// Told to both Workflows running the DAG, each its own team.
	if len(wd.notified) != 2 || wd.notified[0]["body"] != "Resumed automatically, as planned; its schedule starts runs again." {
		t.Errorf("notified %v", wd.notified)
	}
	if evs := got(2); len(evs) != 2 || !strings.HasPrefix(evs[0], "workflow-dagu.trigger.changed.v1 workflow:default/loud ") {
		t.Errorf("published %q", evs)
	}

	// Resumed in Dagu since: forgotten, Dagu not asked.
	pause()
	wd.s.resumeDue(context.Background())
	if _, ok := wd.s.pauses.get("create-service"); ok || len(wd.suspends) != 2 || len(wd.notified) != 2 {
		t.Errorf("resumed outside: kept or asked: %v", wd.suspends)
	}
	// Paused again while the plugin looks: that pause's until holds.
	pause()
	wd.suspended = true
	wd.hook = func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method == "GET" {
			wd.s.pauses.set("create-service", pauseRecord{By: "user:default/bob", At: watchNow, Reason: "again"})
		}
		return false
	}
	wd.s.resumeDue(context.Background())
	wd.hook = nil
	if r, ok := wd.s.pauses.get("create-service"); !ok || r.Reason != "again" || len(wd.suspends) != 2 {
		t.Errorf("resumed a pause made since: %+v, Dagu asked %v", r, wd.suspends)
	}
	wd.s.pauses.forget("create-service")
	// Not due yet: left alone.
	later := watchNow.Add(time.Hour)
	wd.s.pauses.set("create-service", pauseRecord{By: "user:default/alice", At: watchNow, Reason: "x", Until: &later})
	wd.suspended = true
	wd.s.resumeDue(context.Background())
	if _, ok := wd.s.pauses.get("create-service"); !ok || len(wd.suspends) != 2 {
		t.Error("resumed before its until")
	}
}

// TestPauseMessage: what the Scheduled condition says of a paused
// schedule, and when it warns.
func TestPauseMessage(t *testing.T) {
	wd := newWorld(t)
	wd.s.now = func() time.Time { return watchNow }
	until := watchNow.Add(time.Hour)
	overdue := watchNow.Add(-resumeOverdue - time.Second)
	for name, c := range map[string]struct {
		r        *pauseRecord
		msg, sev string
	}{
		"outside":  {nil, "Its schedule is paused in Dagu, outside kigumi, so it runs only when started manually", "Info"},
		"until":    {&pauseRecord{By: "user:default/alice", At: watchNow, Reason: "migration", Until: &until}, "Paused by alice at Nov 15, 2026, 12:00 UTC until Nov 15, 2026, 13:00 UTC: migration", "Info"},
		"no end":   {&pauseRecord{By: "user:default/alice", At: watchNow.Add(-pauseStale), Reason: "x"}, "Paused by alice at Nov 8, 2026, 12:00 UTC, with no end set: x", "Info"},
		"stale":    {&pauseRecord{By: "user:default/alice", At: watchNow.Add(-pauseStale - time.Minute), Reason: "x"}, "Paused by alice at Nov 8, 2026, 11:59 UTC, with no end set: x", "Warning"},
		"overdue":  {&pauseRecord{By: "user:default/alice", At: watchNow.Add(-time.Hour), Reason: "x", Until: &overdue}, "Paused by alice at Nov 15, 2026, 11:00 UTC, to resume at Nov 15, 2026, 11:57 UTC, but it hasn't resumed yet: x", "Warning"},
		"in grace": {&pauseRecord{By: "user:default/alice", At: watchNow.Add(-time.Hour), Reason: "x", Until: &[]time.Time{watchNow.Add(-time.Minute)}[0]}, "Paused by alice at Nov 15, 2026, 11:00 UTC until Nov 15, 2026, 11:59 UTC: x", "Info"},
	} {
		wd.s.pauses.forget("create-service")
		if c.r != nil {
			wd.s.pauses.set("create-service", *c.r)
		}
		if msg, sev := wd.s.pauseMessage("create-service"); msg != c.msg || sev != c.sev {
			t.Errorf("%s: %q %s", name, msg, sev)
		}
	}
	wd.s.pauses.set("create-service", pauseRecord{By: "user:default/alice", At: watchNow, Reason: strings.Repeat("é", maxPauseReason)})
	if msg, _ := wd.s.pauseMessage("create-service"); len([]rune(msg)) != maxStatusMessage || !strings.HasSuffix(msg, "…") {
		t.Errorf("long: %d runes", len([]rune(msg)))
	}
}

// TestObserveSuspended: a schedule found paused or resumed since the last
// report is published as changed; one found resumed has its pause
// forgotten; the first report tells of nothing.
func TestObserveSuspended(t *testing.T) {
	wd := newWorld(t)
	wd.workflows = watchedWorkflows
	got := publishing(t, wd)
	ctx := context.Background()
	paused := &described{dag: &dagAnswer{Suspended: true}}
	paused.dag.DAG.Schedule = append(paused.dag.DAG.Schedule, struct {
		Expression string `json:"expression"`
		At         string `json:"at"`
		Calendar   string `json:"calendar"`
	}{Expression: "0 2 * * *"})
	running := &described{dag: &dagAnswer{DAG: paused.dag.DAG}}
	wd.s.pauses.set("create-service", pauseRecord{By: "user:default/alice", At: watchNow, Reason: "x"})

	wd.s.observeSuspended(ctx, "create-service", paused, nil)
	wd.s.observeSuspended(ctx, "create-service", paused, nil)
	if evs := got(0); len(evs) != 0 {
		t.Errorf("published with no change: %q", evs)
	}
	if _, ok := wd.s.pauses.get("create-service"); !ok {
		t.Error("a pause in force is forgotten")
	}
	wd.s.observeSuspended(ctx, "create-service", running, nil)
	if _, ok := wd.s.pauses.get("create-service"); ok {
		t.Error("a pause resumed outside is kept")
	}
	if evs := got(2); len(evs) != 2 {
		t.Errorf("resumed: %q", evs)
	}
	// Dagu not answering is no change.
	wd.s.observeSuspended(ctx, "create-service", nil, context.DeadlineExceeded)
	wd.s.observeSuspended(ctx, "create-service", paused, nil)
	if evs := got(4); len(evs) != 4 {
		t.Errorf("paused again: %q", evs)
	}
}

// TestSuspendReadBack: Dagu answering a pause it did not make is a 502,
// and no pause is kept.
func TestSuspendReadBack(t *testing.T) {
	wd := newWorld(t)
	wd.dag = scheduledDAG
	wd.hook = func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method == "POST" && strings.HasSuffix(r.URL.Path, "/suspend") {
			return true // 200, and nothing done
		}
		return false
	}
	rec := wd.call("PUT", suspendPath, `{"suspended": true, "reason": "x"}`)
	if rec.Code != 502 || !strings.Contains(rec.Body.String(), "didn't apply the schedule change") {
		t.Errorf("%d %s", rec.Code, rec.Body)
	}
	if len(wd.notified) != 0 {
		t.Errorf("told of a pause Dagu did not make: %v", wd.notified)
	}
	if _, ok := wd.s.pauses.get("create-service"); ok {
		t.Error("kept a pause Dagu did not make")
	}
}

// TestPausesNext: the earliest until still ahead, which resumePauses waits
// for; one already due waits for the next round instead. Keeping a pause
// tells resumePauses to look again.
func TestPausesNext(t *testing.T) {
	p, err := openPauses(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := p.next(watchNow); ok {
		t.Error("no pauses, yet a next")
	}
	at := func(d time.Duration) *time.Time { u := watchNow.Add(d); return &u }
	for dag, until := range map[string]*time.Time{"a": at(time.Hour), "b": at(5 * time.Second), "c": at(-time.Minute), "d": nil} {
		if err := p.set(dag, pauseRecord{By: "user:default/alice", At: watchNow, Reason: "x", Until: until}); err != nil {
			t.Fatal(err)
		}
	}
	if got, ok := p.next(watchNow); !ok || !got.Equal(*at(5 * time.Second)) {
		t.Errorf("next %v %v, want b's until", got, ok)
	}
	select {
	case <-p.keptSignal():
	default:
		t.Error("a pause kept did not say so")
	}
	var none *pauses
	if _, ok := none.next(watchNow); ok || none.keptSignal() != nil {
		t.Error("a nil pauses has a next or a signal")
	}
}

// Status text, written once for everyone, is in kigumi.yml's zone, with
// the zone written.
func TestPauseMessageOrgZone(t *testing.T) {
	t.Setenv("KIGUMI_TIMEZONE", "Europe/Berlin")
	wd := newWorld(t)
	wd.s.now = func() time.Time { return watchNow }
	wd.s.pauses.set("create-service", pauseRecord{By: "user:default/alice", At: watchNow, Reason: "x"})
	if msg, _ := wd.s.pauseMessage("create-service"); msg != "Paused by alice at Nov 15, 2026, 13:00 CET, with no end set: x" {
		t.Errorf("%q", msg)
	}
}
