package controller

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/logs"
)

var quiet = slog.New(slog.NewTextHandler(io.Discard, nil))

func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("never: %s", what)
		}
		time.Sleep(time.Millisecond)
	}
}

func get(t *testing.T, q *Queue) string {
	t.Helper()
	got := make(chan string, 1)
	go func() { k, _ := q.Get(); got <- k }()
	select {
	case k := <-got:
		return k
	case <-time.After(5 * time.Second):
		t.Fatal("Get never answered")
		return ""
	}
}

// A key added while it waits waits once.
func TestQueueDedupes(t *testing.T) {
	q := NewQueue(QueueOptions{})
	q.Add("a")
	q.Add("b")
	q.Add("a")
	if q.Len() != 2 {
		t.Fatalf("len %d", q.Len())
	}
	if k := get(t, q); k != "a" {
		t.Errorf("got %q", k)
	}
	if k := get(t, q); k != "b" {
		t.Errorf("got %q", k)
	}
	if q.Len() != 0 {
		t.Errorf("len %d", q.Len())
	}
}

// A key added while a worker has it is not handed out again until Done,
// and then once more.
func TestQueueDirtyWhileProcessing(t *testing.T) {
	q := NewQueue(QueueOptions{})
	q.Add("a")
	k := get(t, q)
	q.Add("a")
	q.Add("a")
	if q.Len() != 0 {
		t.Fatalf("a key being processed is queued: len %d", q.Len())
	}
	q.Done(k)
	if q.Len() != 1 {
		t.Fatalf("not queued again after Done: len %d", q.Len())
	}
	q.Done(get(t, q))
	if q.Len() != 0 {
		t.Errorf("queued again without being added: len %d", q.Len())
	}
}

// Many workers never hold the same key at once, and every add after a
// Get is reconciled.
func TestQueueNoConcurrentKey(t *testing.T) {
	q := NewQueue(QueueOptions{})
	var held sync.Map
	var clash, handled atomic.Int32
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for {
				k, shutdown := q.Get()
				if shutdown {
					return
				}
				if _, dup := held.LoadOrStore(k, true); dup {
					clash.Add(1)
				}
				time.Sleep(100 * time.Microsecond)
				held.Delete(k)
				handled.Add(1)
				q.Done(k)
			}
		})
	}
	for i := range 400 {
		q.Add([]string{"a", "b", "c"}[i%3])
	}
	eventually(t, "drained", func() bool {
		q.mu.Lock()
		defer q.mu.Unlock()
		return len(q.queue) == 0 && len(q.processing) == 0
	})
	q.ShutDown()
	wg.Wait()
	if clash.Load() != 0 {
		t.Errorf("%d times two workers held a key", clash.Load())
	}
	if handled.Load() < 3 {
		t.Errorf("handled %d", handled.Load())
	}
}

// Backoff doubles from the base, ±10%, up to the maximum; Forget resets
// it.
func TestQueueBackoff(t *testing.T) {
	q := NewQueue(QueueOptions{})
	near := func(d, want time.Duration) bool { return d >= want*9/10 && d <= want*11/10 }
	for n, want := range []time.Duration{100, 200, 400, 800} {
		if d := q.backoff("a"); !near(d, want*time.Millisecond) {
			t.Errorf("failure %d waits %v, want about %v", n, d, want*time.Millisecond)
		}
	}
	for range 30 {
		q.backoff("a")
	}
	if d := q.backoff("a"); d > DefaultMaxBackoff || d < DefaultMaxBackoff*9/10 {
		t.Errorf("capped at %v", d)
	}
	if d := q.backoff("b"); !near(d, 100*time.Millisecond) {
		t.Errorf("another key waits %v", d)
	}
	q.Forget("a")
	if q.Failures("a") != 0 {
		t.Errorf("failures %d after Forget", q.Failures("a"))
	}
	if d := q.backoff("a"); !near(d, 100*time.Millisecond) {
		t.Errorf("after Forget waits %v", d)
	}
}

// AddRateLimited and AddAfter add the key once its time comes, the
// sooner of two times.
func TestQueueAddAfter(t *testing.T) {
	q := NewQueue(QueueOptions{BaseBackoff: 5 * time.Millisecond})
	q.AddAfter("a", time.Hour)
	q.AddAfter("a", 10*time.Millisecond)
	q.AddAfter("a", time.Hour) // the sooner time stays
	if q.Len() != 0 {
		t.Fatal("added before its time")
	}
	start := time.Now()
	if k := get(t, q); k != "a" || time.Since(start) < 5*time.Millisecond {
		t.Errorf("got %q after %v", k, time.Since(start))
	}
	q.Done("a")
	q.AddRateLimited("b")
	if k := get(t, q); k != "b" || q.Failures("b") != 1 {
		t.Errorf("got %q, failures %d", k, q.Failures("b"))
	}
	q.AddAfter("c", 0)
	if q.Len() != 1 {
		t.Errorf("AddAfter 0 did not add at once")
	}
}

// ShutDown unblocks Get and drops what is added after.
func TestQueueShutDown(t *testing.T) {
	q := NewQueue(QueueOptions{})
	done := make(chan bool)
	go func() { _, sd := q.Get(); done <- sd }()
	time.Sleep(5 * time.Millisecond)
	q.AddAfter("later", time.Millisecond)
	q.ShutDown()
	select {
	case sd := <-done:
		if !sd {
			t.Error("Get did not say shutdown")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Get still blocks")
	}
	q.Add("a")
	time.Sleep(5 * time.Millisecond)
	if q.Len() != 0 {
		t.Errorf("added after shutdown: len %d", q.Len())
	}
	if _, sd := q.Get(); !sd {
		t.Error("Get after shutdown")
	}
}

func run(t *testing.T, c *Controller) context.CancelFunc {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { c.Run(ctx); close(done) }()
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Error("Run did not return after its context ended")
		}
	})
	return cancel
}

// Each key enqueued is reconciled; a failing one is retried with backoff
// until it succeeds, and Stats counts it.
func TestControllerRetries(t *testing.T) {
	var mu sync.Mutex
	calls := map[string]int{}
	c := New("test", func(_ context.Context, key string) (Result, error) {
		mu.Lock()
		defer mu.Unlock()
		calls[key]++
		if key == "bad" && calls[key] < 3 {
			return Result{}, errors.New("not yet")
		}
		return Result{}, nil
	}, Options{Workers: 2, Log: quiet, BaseBackoff: 2 * time.Millisecond, MaxBackoff: 10 * time.Millisecond})
	run(t, c)
	c.Enqueue("good", "bad")
	eventually(t, "bad succeeds", func() bool { mu.Lock(); defer mu.Unlock(); return calls["bad"] == 3 })
	time.Sleep(20 * time.Millisecond)
	mu.Lock()
	if calls["good"] != 1 || calls["bad"] != 3 {
		t.Errorf("calls %v", calls)
	}
	mu.Unlock()
	s := c.Stats()
	if s.Reconciles != 4 || s.Errors != 2 || s.Panics != 0 || s.LastError != "bad: not yet" || s.LastErrorAt.IsZero() || s.Queued != 0 {
		t.Errorf("stats %+v", s)
	}
	if c.q.Failures("bad") != 0 {
		t.Error("backoff not forgotten after success")
	}
}

// A success with RequeueAfter comes again after it.
func TestControllerRequeueAfter(t *testing.T) {
	var n atomic.Int32
	c := New("test", func(context.Context, string) (Result, error) {
		if n.Add(1) < 3 {
			return Result{RequeueAfter: 2 * time.Millisecond}, nil
		}
		return Result{}, nil
	}, Options{Log: quiet})
	run(t, c)
	c.Enqueue("a")
	eventually(t, "three reconciles", func() bool { return n.Load() == 3 })
	time.Sleep(20 * time.Millisecond)
	if n.Load() != 3 {
		t.Errorf("%d reconciles", n.Load())
	}
}

// A panic is recovered, counted as an error and retried.
func TestControllerPanic(t *testing.T) {
	var n atomic.Int32
	c := New("test", func(context.Context, string) (Result, error) {
		if n.Add(1) == 1 {
			panic("boom")
		}
		return Result{}, nil
	}, Options{Log: quiet, BaseBackoff: time.Millisecond})
	run(t, c)
	c.Enqueue("a")
	eventually(t, "the retry", func() bool { return n.Load() == 2 })
	eventually(t, "stats", func() bool { return c.Stats().Reconciles == 2 })
	s := c.Stats()
	if s.Panics != 1 || s.Errors != 1 || s.LastError != "a: panic: boom" {
		t.Errorf("stats %+v", s)
	}
}

// Run returns once its context ends, after the reconcile in flight, which
// sees the context end.
func TestControllerRunWaits(t *testing.T) {
	started := make(chan struct{})
	var finished atomic.Bool
	c := New("test", func(ctx context.Context, _ string) (Result, error) {
		close(started)
		<-ctx.Done()
		time.Sleep(5 * time.Millisecond)
		finished.Store(true)
		return Result{}, ctx.Err()
	}, Options{Log: quiet})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { c.Run(ctx); close(done) }()
	c.Enqueue("a")
	<-started
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return")
	}
	if !finished.Load() {
		t.Error("Run returned before the reconcile in flight")
	}
	c.Enqueue("b")
	if c.Stats().Queued != 0 {
		t.Error("queued after Run ended")
	}
}

// TestEnqueueTraced: a key's reconciles run with the trace it was queued
// with, retries too, until one succeeds; a key queued without one has none.
func TestEnqueueTraced(t *testing.T) {
	const tp = "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01"
	var mu sync.Mutex
	seen := map[string][]string{}
	c := New("test", func(ctx context.Context, key string) (Result, error) {
		mu.Lock()
		defer mu.Unlock()
		seen[key] = append(seen[key], logs.TraceParent(ctx))
		if key == "flaky" && len(seen[key]) < 2 {
			return Result{}, errors.New("not yet")
		}
		return Result{}, nil
	}, Options{Log: quiet, BaseBackoff: 2 * time.Millisecond, MaxBackoff: 10 * time.Millisecond})
	run(t, c)
	c.EnqueueTraced(tp, "flaky")
	c.EnqueueTraced("not a traceparent", "plain")
	eventually(t, "both reconciled", func() bool { mu.Lock(); defer mu.Unlock(); return len(seen["flaky"]) == 2 && len(seen["plain"]) == 1 })
	c.Enqueue("flaky")
	eventually(t, "flaky again", func() bool { mu.Lock(); defer mu.Unlock(); return len(seen["flaky"]) == 3 })
	mu.Lock()
	defer mu.Unlock()
	if want := []string{tp, tp, ""}; !slices.Equal(seen["flaky"], want) {
		t.Errorf("flaky ran with %q, want %q", seen["flaky"], want)
	}
	if seen["plain"][0] != "" {
		t.Errorf("plain ran with %q", seen["plain"][0])
	}
}
