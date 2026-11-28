// Package controller reconciles by key, as Kubernetes' controllers do. An
// event is a hint and the owner's state the truth, so a controller does
// not act on what an event says: it takes a key (such as the event's
// subject, or every key after a list), reads the desired and the actual
// state for that key, and makes them meet. Reconciling is level-triggered
// and idempotent, so a key reconciled twice, late or after a missed event
// (healed by the informer's resync) comes out the same.
//
// Queue is the rate-limited work queue beneath: a key waits at most once,
// is never handled by two workers at once, and a failing key backs off
// exponentially. Controller runs workers over a Queue.
package controller

import (
	"math/rand/v2"
	"sync"
	"time"
)

// Backoff defaults: a failing key waits 100 ms, doubling to 5 minutes.
const (
	DefaultBaseBackoff = 100 * time.Millisecond
	DefaultMaxBackoff  = 5 * time.Minute
)

// QueueOptions set a Queue's backoff; zero values are the defaults.
type QueueOptions struct {
	BaseBackoff, MaxBackoff time.Duration
	// Name, when set, names the queue in its metrics (workqueue_*); a
	// Controller's queue has the Controller's.
	Name string
}

// Queue is a work queue of keys with client-go's semantics. A key added
// while it waits is not added again; a key added while a worker has it
// (between Get and Done) waits until Done and is then queued once more.
// The zero value is not usable: make one with NewQueue.
type Queue struct {
	base, max time.Duration

	mu         sync.Mutex
	cond       *sync.Cond
	queue      []string
	dirty      map[string]struct{} // waiting, or added again while processing
	processing map[string]struct{}
	failures   map[string]int
	later      map[string]*delayed
	shutdown   bool
	name       string
	queuedAt   map[string]time.Time // when each waiting key was queued, for workqueue_queue_duration_seconds
}

// delayed is a key AddAfter adds when its timer fires.
type delayed struct {
	at    time.Time
	timer *time.Timer
}

// NewQueue makes a Queue.
func NewQueue(opts QueueOptions) *Queue {
	q := &Queue{base: opts.BaseBackoff, max: opts.MaxBackoff,
		dirty: map[string]struct{}{}, processing: map[string]struct{}{},
		failures: map[string]int{}, later: map[string]*delayed{}, name: opts.Name, queuedAt: map[string]time.Time{}}
	if q.base <= 0 {
		q.base = DefaultBaseBackoff
	}
	if q.max <= 0 {
		q.max = DefaultMaxBackoff
	}
	q.max = max(q.max, q.base)
	q.cond = sync.NewCond(&q.mu)
	if q.name != "" { // from 0, so an increase() alert sees the first
		queueAdds.WithLabelValues(q.name)
		queueRetries.WithLabelValues(q.name)
		queueDepth.WithLabelValues(q.name)
	}
	return q
}

// Add queues key, unless it waits already.
func (q *Queue) Add(key string) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.add(key)
}

func (q *Queue) add(key string) {
	if q.shutdown {
		return
	}
	if _, ok := q.dirty[key]; ok {
		return
	}
	q.dirty[key] = struct{}{}
	if _, ok := q.processing[key]; ok {
		return
	}
	q.push(key)
}

// push puts key at the back, counting it.
func (q *Queue) push(key string) {
	q.queue = append(q.queue, key)
	q.cond.Signal()
	if q.name != "" {
		q.queuedAt[key] = time.Now()
		queueAdds.WithLabelValues(q.name).Inc()
		queueDepth.WithLabelValues(q.name).Set(float64(len(q.queue)))
	}
}

// AddAfter adds key once d has passed; a key already due sooner keeps
// the sooner time.
func (q *Queue) AddAfter(key string, d time.Duration) {
	if d <= 0 {
		q.Add(key)
		return
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.shutdown {
		return
	}
	at := time.Now().Add(d)
	if old, ok := q.later[key]; ok {
		if !old.at.After(at) {
			return
		}
		old.timer.Stop()
	}
	e := &delayed{at: at}
	e.timer = time.AfterFunc(d, func() {
		q.mu.Lock()
		defer q.mu.Unlock()
		if q.later[key] == e {
			delete(q.later, key)
		}
		q.add(key)
	})
	q.later[key] = e
}

// AddRateLimited adds key after its backoff, which doubles with each
// failure since the last Forget, ±10%, up to the maximum.
func (q *Queue) AddRateLimited(key string) {
	if q.name != "" {
		queueRetries.WithLabelValues(q.name).Inc()
	}
	q.AddAfter(key, q.backoff(key))
}

// backoff counts a failure of key and answers how long it waits.
func (q *Queue) backoff(key string) time.Duration {
	q.mu.Lock()
	n := q.failures[key]
	q.failures[key] = n + 1
	q.mu.Unlock()
	d := q.max
	if n < 62 && q.base<<n > 0 && q.base<<n < q.max {
		d = q.base << n
	}
	d += time.Duration((rand.Float64()*0.2 - 0.1) * float64(d))
	return min(d, q.max)
}

// Failures is how many times key failed since it was last forgotten.
func (q *Queue) Failures(key string) int {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.failures[key]
}

// Forget resets key's backoff, as after it succeeded.
func (q *Queue) Forget(key string) {
	q.mu.Lock()
	defer q.mu.Unlock()
	delete(q.failures, key)
}

// Len is how many keys wait now, not counting those due later.
func (q *Queue) Len() int {
	q.mu.Lock()
	defer q.mu.Unlock()
	return len(q.queue)
}

// Get waits for a key and hands it to the caller, who must call Done
// with it. shutdown is true once the queue is shut down, at once: keys
// still waiting are dropped.
func (q *Queue) Get() (key string, shutdown bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	for len(q.queue) == 0 && !q.shutdown {
		q.cond.Wait()
	}
	if q.shutdown {
		return "", true
	}
	key, q.queue = q.queue[0], q.queue[1:]
	q.processing[key] = struct{}{}
	delete(q.dirty, key)
	if q.name != "" {
		if at, ok := q.queuedAt[key]; ok {
			queueWait.WithLabelValues(q.name).Observe(time.Since(at).Seconds())
			delete(q.queuedAt, key)
		}
		queueDepth.WithLabelValues(q.name).Set(float64(len(q.queue)))
	}
	return key, false
}

// Done ends the handling of key; if it was added meanwhile, it is queued
// again.
func (q *Queue) Done(key string) {
	q.mu.Lock()
	defer q.mu.Unlock()
	delete(q.processing, key)
	if _, ok := q.dirty[key]; ok && !q.shutdown {
		q.push(key)
	}
}

// ShutDown stops the queue: Get answers shutdown and adds are ignored.
func (q *Queue) ShutDown() {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.shutdown = true
	for _, e := range q.later {
		e.timer.Stop()
	}
	q.later = map[string]*delayed{}
	q.cond.Broadcast()
}
