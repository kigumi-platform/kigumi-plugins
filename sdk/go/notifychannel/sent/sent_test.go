package sent

import (
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/store/storetest"
)

// TestSentOnce checks that of tries at one delivery at the same moment, on
// any replica, one sends, and that one whose sender crashed goes later.
func TestSentOnce(t *testing.T) {
	storetest.Run(t, Migrations, func(t *testing.T, e *storetest.Env) {
		l, ctx, now := New(e.Open(t)), t.Context(), time.Now()
		var mine atomic.Int32
		var wg sync.WaitGroup
		for range 8 {
			wg.Go(func() {
				at, busy, err := l.Begin(ctx, "d", now)
				if err != nil || !at.IsZero() {
					t.Error(at, err)
				}
				if !busy {
					mine.Add(1)
				}
			})
		}
		wg.Wait()
		if mine.Load() != 1 {
			t.Fatalf("%d send it", mine.Load())
		}
		if _, busy, _ := l.Begin(ctx, "d", now.Add(Sending+time.Second)); busy {
			t.Error("a crashed one's is never tried again")
		}
		if err := l.Failed(ctx, "d"); err != nil {
			t.Fatal(err)
		}
		if _, busy, _ := l.Begin(ctx, "d", now); busy {
			t.Error("a failed one can't be tried again at once")
		}
		if err := l.Add(ctx, "d", now); err != nil {
			t.Fatal(err)
		}
		if at, _, _ := l.Begin(ctx, "d", now.Add(time.Hour)); !at.Equal(now) {
			t.Errorf("sent at %v, want %v", at, now)
		}
		// Forgotten once it is older than any retry.
		if err := l.Add(ctx, "other", now.Add(Keep+time.Hour)); err != nil {
			t.Fatal(err)
		}
		if at, busy, err := l.Begin(ctx, "d", now.Add(Keep+time.Hour)); err != nil || busy || !at.IsZero() {
			t.Errorf("kept past %v: %v %v %v", Keep, at, busy, err)
		}
	})
}
