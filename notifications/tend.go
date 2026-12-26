package main

import (
	"context"
	"sync"
	"time"
)

// countEvery is how often the waiting deliveries are counted.
const countEvery = 10 * time.Second

// tend is what one replica does for all: tells of platform health, reports
// the status of policies and schedules, forgets what is old and counts
// what waits. Every replica sends and delivers. changed tells of a policy
// or schedule that did.
func (s *server) tend(ctx context.Context, changed <-chan struct{}) {
	var wg sync.WaitGroup
	wg.Go(func() { s.run(ctx, expireEvery) })
	wg.Go(func() {
		t := time.NewTicker(countEvery)
		defer t.Stop()
		for {
			s.countQueue(ctx, s.now())
			select {
			case <-ctx.Done():
				// Counted by the next one from now on.
				s.metrics.pending.Reset()
				s.metrics.oldest.Reset()
				return
			case <-t.C:
			}
		}
	})
	if s.core != "" {
		wg.Go(func() { s.healthW.run(ctx) })
		wg.Go(func() { s.reconcileStatus(ctx, changed) })
	}
	wg.Wait()
	s.status.Reset() // the next one's to report
}
