package main

import (
	"context"
	"maps"
	"testing"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/store/storetest"
)

// What one replica told of, the next one knows; a run is told of once.
func TestTendHandsOn(t *testing.T) {
	storetest.Run(t, migrations, func(t *testing.T, e *storetest.Env) {
		db := e.Open(t)
		wd := newWorld(t)
		wd.workflows = watchedWorkflows
		wd.s.db = db
		wd.s.now = func() time.Time { return watchNow }
		wd.s.started = watchNow
		wd.s.watcher = openWatcher(t, db, watchNow.Add(-time.Hour))
		wd.runs = runs(run("create-service", "r1", "failed", "default/alice", -time.Minute))
		if err := wd.s.watchOnce(t.Context()); err != nil || len(wd.notified) != 1 {
			t.Fatalf("%v, told %v", err, wd.notified)
		}
		before := wd.s.watcher.state

		// The next one goes on from there, until it stops.
		ctx, stop := context.WithCancel(t.Context())
		done := make(chan struct{})
		first := wd.s.watcher
		go func() { defer close(done); db.Lead(ctx, "runs", wd.s.tend) }()
		wd.s.kickWatch()
		time.Sleep(200 * time.Millisecond)
		stop()
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			t.Fatal("it doesn't stop")
		}
		after := wd.s.watcher.state
		if wd.s.watcher == first || !after.Since.Equal(before.Since) || !maps.EqualFunc(after.Seen, before.Seen, time.Time.Equal) || !maps.Equal(after.Last, before.Last) || len(wd.notified) != 1 {
			t.Errorf("before %+v\nafter %+v\ntold %v", before, after, wd.notified)
		}
	})
}
