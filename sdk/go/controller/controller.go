package controller

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/logs"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/metrics"
)

// Reconciler makes the state for key what it should be. It must be
// idempotent and level-triggered: read the desired and the actual state
// for key now, not what an event said, as a key comes again after a
// failure, a requeue or a resync.
type Reconciler func(ctx context.Context, key string) (Result, error)

// Result says when to reconcile a key again after it succeeded.
type Result struct {
	// RequeueAfter, when above zero, reconciles the key again after it,
	// such as to check on something slow.
	RequeueAfter time.Duration
}

// Options change a Controller.
type Options struct {
	// Workers is how many keys are reconciled at once; 0 is 1.
	Workers int
	// Log is slog's default when nil.
	Log *slog.Logger
	// BaseBackoff and MaxBackoff bound a failing key's backoff; 0 is
	// DefaultBaseBackoff and DefaultMaxBackoff.
	BaseBackoff, MaxBackoff time.Duration
}

// Stats is how a Controller has fared, for health conditions and
// metrics.
type Stats struct {
	Queued                     int
	Reconciles, Errors, Panics uint64 // Errors counts panics too
	LastError                  string
	LastErrorAt                time.Time
}

// Controller reconciles keys from its queue with Workers workers: a
// failure (an error or a panic) is retried with backoff, a success
// forgets the key's backoff. Make one with New, Enqueue keys (from an
// informer's OnEvent and List) and run Run once.
type Controller struct {
	name      string
	reconcile Reconciler
	q         *Queue
	workers   int
	log       *slog.Logger

	mu    sync.Mutex
	stats Stats
	// traces are the traceparents keys were last queued with, kept until
	// a reconcile of the key succeeds.
	traces map[string]string
}

// New makes a Controller named name, for its logs.
func New(name string, reconcile Reconciler, opts Options) *Controller {
	c := &Controller{name: name, reconcile: reconcile, workers: max(opts.Workers, 1), log: opts.Log,
		q: NewQueue(QueueOptions{BaseBackoff: opts.BaseBackoff, MaxBackoff: opts.MaxBackoff, Name: name})}
	if c.log == nil {
		c.log = slog.Default()
	}
	c.log = c.log.With("controller", name)
	for _, result := range []string{"success", "requeue", "error"} { // from 0, so an increase() alert sees the first
		reconciles.WithLabelValues(name, result)
	}
	reconcilePanics.WithLabelValues(name)
	return c
}

// Enqueue queues keys to reconcile; a key already waiting waits once.
func (c *Controller) Enqueue(keys ...string) {
	for _, k := range keys {
		c.q.Add(k)
	}
}

// EnqueueTraced queues keys, as Enqueue, for work with the W3C
// traceparent tp, such as an event's (Received.TraceParent): their
// reconciles run with it in their context, so the calls they make to core
// join that trace. A key queued again keeps the latest.
func (c *Controller) EnqueueTraced(tp string, keys ...string) {
	if logs.TraceParent(logs.WithTraceParent(context.Background(), tp)) != "" {
		c.mu.Lock()
		if c.traces == nil {
			c.traces = map[string]string{}
		}
		for _, k := range keys {
			c.traces[k] = tp
		}
		c.mu.Unlock()
	}
	c.Enqueue(keys...)
}

// Run reconciles until ctx ends, then shuts the queue down and waits for
// the reconciles in flight, which see ctx end.
func (c *Controller) Run(ctx context.Context) {
	var wg sync.WaitGroup
	for range c.workers {
		wg.Go(func() {
			for {
				key, shutdown := c.q.Get()
				if shutdown {
					return
				}
				c.handle(ctx, key)
			}
		})
	}
	<-ctx.Done()
	c.q.ShutDown()
	wg.Wait()
}

// handle reconciles key once and queues it again as the outcome says.
func (c *Controller) handle(ctx context.Context, key string) {
	defer c.q.Done(key)
	c.mu.Lock()
	tp := c.traces[key]
	c.mu.Unlock()
	// A span of its own when the plugin traces: in the event's trace when
	// it came with one, else a trace of its own.
	sctx, end := logs.Internal(logs.WithTraceParent(ctx, tp), "reconcile "+c.name, map[string]string{"kigumi.controller": c.name, "kigumi.key": key})
	start := time.Now()
	res, err, panicked := c.call(sctx, key)
	end(err)
	metrics.Observe(ctx, reconcileTime.WithLabelValues(c.name), time.Since(start).Seconds())
	switch {
	case err != nil:
		reconciles.WithLabelValues(c.name, "error").Inc()
		if panicked {
			reconcilePanics.WithLabelValues(c.name).Inc()
		}
	case res.RequeueAfter > 0:
		reconciles.WithLabelValues(c.name, "requeue").Inc()
	default:
		reconciles.WithLabelValues(c.name, "success").Inc()
	}
	c.mu.Lock()
	if err == nil && c.traces[key] == tp {
		delete(c.traces, key)
	}
	c.stats.Reconciles++
	if err != nil {
		c.stats.Errors++
		if panicked {
			c.stats.Panics++
		}
		c.stats.LastError, c.stats.LastErrorAt = key+": "+err.Error(), time.Now()
	}
	c.mu.Unlock()
	if err != nil {
		if ctx.Err() != nil {
			return
		}
		c.q.AddRateLimited(key)
		c.log.Warn("cannot reconcile; trying again", "key", key, "err", err, "failures", c.q.Failures(key))
		return
	}
	c.q.Forget(key)
	if res.RequeueAfter > 0 {
		c.q.AddAfter(key, res.RequeueAfter)
	}
}

// call calls the Reconciler, answering a panic as an error.
func (c *Controller) call(ctx context.Context, key string) (res Result, err error, panicked bool) {
	defer func() {
		if r := recover(); r != nil {
			c.log.Error("reconcile panicked", "key", key, "panic", r)
			res, err, panicked = Result{}, fmt.Errorf("panic: %v", r), true
		}
	}()
	res, err = c.reconcile(ctx, key)
	return res, err, false
}

// Stats is how the Controller has fared so far.
func (c *Controller) Stats() Stats {
	c.mu.Lock()
	s := c.stats
	c.mu.Unlock()
	s.Queued = c.q.Len()
	return s
}
