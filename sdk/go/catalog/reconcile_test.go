package catalog

import (
	"context"
	"slices"
	"testing"
	"testing/synctest"
	"time"
)

// passes runs Reconcile for d, kicked at the given times, and answers when
// it called pass, in seconds; ok says whether the nth pass succeeds.
func passes(t *testing.T, d time.Duration, kicks []time.Duration, next time.Duration, ok func(n int) bool) []int {
	t.Helper()
	var at []int
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), d)
		defer cancel()
		kick := make(chan struct{}, 1)
		for _, k := range kicks {
			time.AfterFunc(k, func() { kick <- struct{}{} })
		}
		start := time.Now()
		Reconcile(ctx, kick, time.Minute, func(context.Context) (time.Duration, bool) {
			at = append(at, int(time.Since(start)/time.Second))
			return next, ok(len(at))
		})
	})
	return at
}

func TestReconcile(t *testing.T) {
	never, always := func(int) bool { return false }, func(int) bool { return true }
	for name, c := range map[string]struct {
		d     time.Duration
		kicks []time.Duration
		next  time.Duration
		ok    func(int) bool
		want  []int
	}{
		"every minute":                {d: 130 * time.Second, ok: always, want: []int{0, 60, 120}},
		"sooner when due":             {d: 50 * time.Second, next: 20 * time.Second, ok: always, want: []int{0, 20, 40}},
		"failures wait longer":        {d: 140 * time.Second, ok: never, want: []int{0, 5, 15, 35, 75, 135}},
		"a success starts over":       {d: 85 * time.Second, ok: func(n int) bool { return n == 3 }, want: []int{0, 5, 15, 75, 80}},
		"a kick calls it at once":     {d: 50 * time.Second, kicks: []time.Duration{7 * time.Second}, ok: always, want: []int{0, 7}},
		"kicks don't lengthen a wait": {d: 10 * time.Second, kicks: []time.Duration{time.Second, 2 * time.Second, 3 * time.Second, 4 * time.Second}, ok: never, want: []int{0, 1, 2, 3, 4, 9}},
	} {
		t.Run(name, func(t *testing.T) {
			if got := passes(t, c.d, c.kicks, c.next, c.ok); !slices.Equal(got, c.want) {
				t.Errorf("called at %v seconds, want %v", got, c.want)
			}
		})
	}
}
