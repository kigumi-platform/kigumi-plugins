package catalog

import (
	"context"
	"time"
)

// Reconcile calls pass now, at each kick and at the latest every so often
// until ctx ends. pass answers when it is next due by itself (0: no sooner
// than every), and whether it did all there was to do. After one that did
// not, such as while the catalog starts, it is called again after
// DefaultRetry, doubling up to every.
//
// A kick means something changed, so the waits start over with it: else a
// busy start, where each kick finds the catalog not ready yet, would use up
// the short waits and leave the last failure standing for as long as every.
func Reconcile(ctx context.Context, kick <-chan struct{}, every time.Duration, pass func(context.Context) (next time.Duration, ok bool)) {
	retry := DefaultRetry
	for {
		next, ok := pass(ctx)
		wait := every
		if next > 0 {
			wait = min(wait, next)
		}
		if ok {
			retry = DefaultRetry
		} else {
			wait, retry = min(wait, retry), min(retry*2, every)
		}
		t := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-kick:
			t.Stop()
			retry = DefaultRetry
		case <-t.C:
		}
	}
}
