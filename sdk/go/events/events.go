// Package events publishes a plugin's events through core's event hub
// (POST /_kigumi/events), the types its manifest declares in
// events.publishes. An event is a hint that something the plugin owns
// changed, never the state nor a command: watchers ask the plugin for the
// current state, so a lost event only delays them until they list again.
// Publish therefore never blocks or fails the change itself: it queues,
// and Run sends the queue in batches, in order, retrying while core is
// away or busy.
package events

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"sync"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/logs"
)

const (
	publishPath = "/_kigumi/events"
	// maxBatch is the most core takes in one publish.
	maxBatch = 500
	// DefaultMaxQueue is how many events Publish holds before it drops the
	// oldest.
	DefaultMaxQueue = 10000
	retryMin        = 500 * time.Millisecond
	retryMax        = 30 * time.Second
	// flushFor bounds the last send once Run's context ends.
	flushFor = 2 * time.Second
)

// Event is one event to publish.
type Event struct {
	// Type is one of the manifest's events.publishes, such as
	// notifications.inbox.changed.v1.
	Type string `json:"type"`
	// Subject is what changed, such as an entity or user ref.
	Subject string `json:"subject,omitempty"`
	// Data matches the type's schema; nil for a type without one.
	Data any `json:"data,omitempty"`
	// To names who hears an event of a browser-visible type in their
	// browsers: full user, group or service account refs. Nil for other
	// types.
	To []string `json:"to,omitempty"`
	// ID and Time are core's to set when left empty.
	ID   string     `json:"id,omitempty"`
	Time *time.Time `json:"time,omitempty"`
	// TraceParent is the W3C traceparent of the work that caused the
	// event, so what its watchers do joins that trace; PublishContext
	// sets it from the context.
	TraceParent string `json:"traceparent,omitempty"`
}

// Publisher queues events and sends them to Core with the plugin's Token.
// The zero value is not usable: make one with NewPublisher, and run Run.
type Publisher struct {
	core, token string
	http        *http.Client
	log         *slog.Logger
	maxQueue    int

	mu      sync.Mutex
	queue   []queued // oldest first
	seq     uint64   // the latest queued event's number
	dropped int
	wake    chan struct{}
}

// queued is an event with its number in the queue.
type queued struct {
	seq uint64
	ev  Event
}

// Option changes a Publisher.
type Option func(*Publisher)

// WithHTTP sends with c rather than a client with a 10 s timeout.
func WithHTTP(c *http.Client) Option { return func(p *Publisher) { p.http = c } }

// WithLogger logs with l rather than slog's default.
func WithLogger(l *slog.Logger) Option { return func(p *Publisher) { p.log = l } }

// WithMaxQueue holds at most n events before dropping the oldest.
func WithMaxQueue(n int) Option { return func(p *Publisher) { p.maxQueue = max(n, 1) } }

// NewPublisher makes a Publisher for core (KIGUMI_CORE) and token
// (KIGUMI_TOKEN).
func NewPublisher(core, token string, opts ...Option) *Publisher {
	p := &Publisher{core: core, token: token, http: &http.Client{Timeout: 10 * time.Second, Transport: logs.Transport(nil)}, log: slog.Default(),
		maxQueue: DefaultMaxQueue, wake: make(chan struct{}, 1)}
	for _, o := range opts {
		o(p)
	}
	return p
}

// Publish queues evs and returns at once; it never blocks, so it may be
// called while holding a lock. Past the queue's size it drops the oldest
// events, which watchers make up for when they list again. A nil
// Publisher publishes nothing.
func (p *Publisher) Publish(evs ...Event) {
	if p == nil || len(evs) == 0 {
		return
	}
	p.mu.Lock()
	for _, e := range evs {
		p.seq++
		p.queue = append(p.queue, queued{p.seq, e})
	}
	if over := len(p.queue) - p.maxQueue; over > 0 {
		p.queue = append(p.queue[:0:0], p.queue[over:]...)
		p.dropped += over
	}
	p.mu.Unlock()
	select {
	case p.wake <- struct{}{}:
	default:
	}
}

// PublishContext is Publish with the trace of ctx, such as the request
// that changed what the events tell of, on each event that has none.
func (p *Publisher) PublishContext(ctx context.Context, evs ...Event) {
	if tp := logs.TraceParent(ctx); tp != "" {
		evs = slices.Clone(evs)
		for i := range evs {
			if evs[i].TraceParent == "" {
				evs[i].TraceParent = tp
			}
		}
	}
	p.Publish(evs...)
}

// Run sends queued events until ctx ends, then tries once more for a
// moment. Events core refuses as wrong (400, 403: a bug, such as a type
// the manifest lacks) are logged and dropped; while core is away, busy
// (429, 5xx) or the plugin not yet registered (401), Run waits and tries
// again, keeping the order.
func (p *Publisher) Run(ctx context.Context) {
	backoff := retryMin
	for {
		if ctx.Err() != nil {
			fctx, cancel := context.WithTimeout(context.Background(), flushFor)
			for p.sendOne(fctx) == nil && p.pending() > 0 {
			}
			cancel()
			return
		}
		if p.pending() == 0 {
			select {
			case <-p.wake:
			case <-ctx.Done():
			}
			continue
		}
		err := p.sendOne(ctx)
		if err == nil {
			backoff = retryMin
			continue
		}
		wait := backoff
		if r, ok := err.(*retryError); ok && r.after > 0 {
			wait = r.after
		}
		p.log.Warn("cannot publish events yet; trying again", "err", err, "queued", p.pending(), "in", wait)
		select {
		case <-time.After(wait):
		case <-ctx.Done():
		}
		backoff = min(backoff*2, retryMax)
	}
}

// pending is how many events wait.
func (p *Publisher) pending() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.queue)
}

// retryError is a send to try again, after a while.
type retryError struct {
	err   error
	after time.Duration
}

func (e *retryError) Error() string { return e.err.Error() }

// sendOne sends the oldest batch. It answers nil once the batch is sent
// or dropped as refused, and a *retryError to try again later.
func (p *Publisher) sendOne(ctx context.Context) error {
	p.mu.Lock()
	n := min(len(p.queue), maxBatch)
	batch := make([]Event, n)
	var last uint64
	for i, q := range p.queue[:n] {
		batch[i], last = q.ev, q.seq
	}
	dropped := p.dropped
	p.dropped = 0
	p.mu.Unlock()
	if dropped > 0 {
		p.log.Warn("dropped events past the queue's size; watchers catch up when they list again", "dropped", dropped)
	}
	if n == 0 {
		return nil
	}
	err := p.post(ctx, batch)
	var refused *RefusedError
	switch {
	case errors.As(err, &refused):
		p.log.Error("core refused events; dropping them", "err", err, "events", n, "first", batch[0].Type)
	case err != nil:
		return err
	}
	p.done(last)
	return nil
}

// RefusedError is core refusing events as wrong (400, 403), such as of a
// type the manifest lacks: sending them again won't help.
type RefusedError struct {
	Status int
	Answer string
}

func (e *RefusedError) Error() string {
	return fmt.Sprintf("core refused events: %d %s", e.Status, e.Answer)
}

// Send publishes evs now, at most 500, and answers once core has taken
// them: for a plugin that keeps events itself and must know they reached
// core before it lets go of them, such as one that took them from a tool
// with a promise to deliver them. A *RefusedError is core refusing them;
// another error (core away, busy, or the plugin not yet registered) is
// worth trying again, after RetryAfter(err) when core said. Send doesn't
// use the queue, so Run need not be running.
func (p *Publisher) Send(ctx context.Context, evs ...Event) error {
	if len(evs) > maxBatch {
		return fmt.Errorf("at most %d events at once", maxBatch)
	}
	if len(evs) == 0 {
		return nil
	}
	if tp := logs.TraceParent(ctx); tp != "" {
		evs = slices.Clone(evs)
		for i := range evs {
			if evs[i].TraceParent == "" {
				evs[i].TraceParent = tp
			}
		}
	}
	return p.post(ctx, evs)
}

// RetryAfter is how long core asked a sender to wait, from an error Send
// answered; 0 when it didn't say.
func RetryAfter(err error) time.Duration {
	var re *retryError
	if errors.As(err, &re) {
		return re.after
	}
	return 0
}

// post sends batch, answering nil once core took it, a *RefusedError, or
// a *retryError.
func (p *Publisher) post(ctx context.Context, batch []Event) error {
	body, err := json.Marshal(map[string]any{"events": batch})
	if err != nil {
		return &RefusedError{Answer: "cannot encode events: " + err.Error()}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.core+publishPath, bytes.NewReader(body))
	if err != nil {
		return &retryError{err: err}
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+p.token)
	resp, err := p.http.Do(req)
	if err != nil {
		return &retryError{err: err}
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	switch {
	case resp.StatusCode == http.StatusAccepted:
		return nil
	case resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode == http.StatusUnauthorized || resp.StatusCode >= 500:
		after := time.Duration(0)
		if s, err := strconv.Atoi(resp.Header.Get("Retry-After")); err == nil && s > 0 {
			after = time.Duration(s) * time.Second
		}
		return &retryError{err: fmt.Errorf("core answered %d: %s", resp.StatusCode, bytes.TrimSpace(raw)), after: after}
	default:
		return &RefusedError{Status: resp.StatusCode, Answer: string(bytes.TrimSpace(raw))}
	}
}

// done removes the events up to number last, sent or dropped, from the
// queue, those Publish has not dropped already for want of room.
func (p *Publisher) done(last uint64) {
	p.mu.Lock()
	defer p.mu.Unlock()
	n := 0
	for n < len(p.queue) && p.queue[n].seq <= last {
		n++
	}
	p.queue = append(p.queue[:0:0], p.queue[n:]...)
}
