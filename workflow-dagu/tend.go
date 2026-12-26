package main

import (
	"context"
	"embed"
	"log/slog"
	"sync"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/store"
)

//go:embed migrations/*.sql
var migrationFiles embed.FS

var migrations = store.MustLoad(migrationFiles, "migrations")

// tend follows Dagu while this replica is the one to: it tells people of
// runs, publishes what changed and reports each Workflow's status, all of
// which twice would be told, sent and reported twice.
func (s *server) tend(ctx context.Context) {
	w := &watcher{kept: store.NewMirror(s.db, "watched")}
	for {
		err := w.load(ctx, s.now())
		if err == nil {
			break
		}
		if ctx.Err() == nil {
			slog.Warn("cannot read which workflow runs were told of; trying again", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Second):
		}
	}
	s.watcher = w
	// Another replica may have followed Dagu since this one last did.
	s.live.mu.Lock()
	s.live.known, s.live.primed = map[string]liveRun{}, false
	s.live.mu.Unlock()
	s.mu.Lock()
	s.suspended = map[string]bool{}
	s.mu.Unlock()
	var wg sync.WaitGroup
	wg.Go(func() { s.reconcileStatus(ctx, s.statusKick) })
	wg.Go(func() { s.watchRuns(ctx) })
	wg.Go(func() { s.watch(ctx) })
	wg.Wait()
	if s.status != nil {
		s.status.Reset() // the next one's to report
	}
}
