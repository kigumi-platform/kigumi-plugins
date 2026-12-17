// Package audit records a plugin's events in core's audit trail (POST
// /_kigumi/audit): the types of the capabilities it provides, which their
// contracts declare, and its own, which its manifest declares in
// audit.types.
//
// The actor of an event is the person the request it acted on came from:
// pass that request, and core checks the identity it signed for the plugin.
// Without one, the actor is the plugin itself.
//
// Record waits until the events are on disk and fails with ErrUnavailable
// when the trail cannot take them, for actions that must not happen
// unrecorded: record first, then act. Report queues them and returns at
// once, for actions already done; Run sends the queue, retrying while core
// is away or busy.
package audit

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"sync"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/identity"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/logs"
)

const (
	reportPath = "/_kigumi/audit"
	// maxBatch is the most core takes in one call.
	maxBatch = 100
	// DefaultMaxQueue is how many events Report holds before it drops the
	// oldest.
	DefaultMaxQueue = 10000
	retryMin        = 500 * time.Millisecond
	retryMax        = 30 * time.Second
	// flushFor bounds the last send once Run's context ends.
	flushFor = 5 * time.Second
)

// Outcomes of an action.
const (
	Success = "success"
	Failure = "failure"
	Denied  = "denied"
)

// Event is one action to record.
type Event struct {
	// Type is a type the plugin may record, such as
	// auth-token.token.create.
	Type string `json:"type"`
	// Outcome is Success, Failure or Denied.
	Outcome string `json:"outcome"`
	// Reason says why it failed or was denied, such as not_found:
	// lower-case letters, digits and _.
	Reason string `json:"reason,omitempty"`
	// Severity raises the type's, such as for a denial; "" keeps it.
	Severity string    `json:"severity,omitempty"`
	Resource *Resource `json:"resource,omitempty"`
	// Data is what the type's schema allows: never a secret.
	Data map[string]any `json:"data,omitempty"`
	// Actor names who acted, for an action no request of theirs carried,
	// such as a CI job's token exchanged. Core takes it only from a
	// trust-root plugin (a provider of auth.v1, permission.v1 or
	// catalog.v1), which it already trusts to say who people are; with
	// it, the request's identity is not sent.
	Actor *Actor `json:"actor,omitempty"`
	// Changes are the fields the action changed, each one the type
	// declares among its changes (manifest audit.types[].changes). Core
	// leaves out the values of a sensitive one. Fill it only when the
	// value before is known.
	Changes []Change `json:"changes,omitempty"`
	// CorrelationID ties the event to others of the same action, such as
	// a run's id: letters, digits and . _ : ~ / -, at most 256.
	CorrelationID string `json:"correlationId,omitempty"`
	// Status and DurationMS say how the request acted on was answered:
	// its HTTP status, and how long answering took in milliseconds.
	Status     int   `json:"status,omitempty"`
	DurationMS int64 `json:"durationMs,omitempty"`
}

// Change is one field an action changed. From is nil when the field was
// added, To when it was removed; values are strings, integers, booleans or
// lists of them.
type Change struct {
	Field string `json:"field"`
	From  any    `json:"from,omitempty"`
	To    any    `json:"to,omitempty"`
}

// Actor is who acted, as a trust-root plugin says.
type Actor struct {
	// Type is user, serviceaccount or anonymous.
	Type string `json:"type"`
	// Sub is their ref, such as serviceaccount:default/deploy-bot.
	Sub        string      `json:"sub"`
	Credential *Credential `json:"credential,omitempty"`
	Federation *Federation `json:"federation,omitempty"`
}

// Credential is what the actor proved who they are with: session, token,
// cli or federation, and its id, never its secret.
type Credential struct {
	Type string `json:"type"`
	ID   string `json:"id,omitempty"`
}

// Federation is the CI platform's token a service account's was
// exchanged for.
type Federation struct {
	Issuer  string `json:"issuer"`
	Subject string `json:"subject"`
	JTI     string `json:"jti,omitempty"`
}

// Resource is what was acted on: Kind, Namespace and Name name a catalog
// entity, ID anything else.
type Resource struct {
	Type      string `json:"type"`
	Kind      string `json:"kind,omitempty"`
	Namespace string `json:"namespace,omitempty"`
	Name      string `json:"name,omitempty"`
	ID        string `json:"id,omitempty"`
	// Owner is the resource's owner when the action was taken, an entity
	// ref such as group:default/platform.
	Owner string `json:"owner,omitempty"`
}

// ErrUnavailable is Record's error when the trail cannot take events now,
// or core cannot be reached: refuse the action, or try again later.
var ErrUnavailable = errors.New("audit trail unavailable")

// Error is core refusing events as wrong, such as of a type the plugin
// may not record: a bug in the plugin.
type Error struct {
	Status  int
	Code    string
	Message string
}

func (e *Error) Error() string {
	return fmt.Sprintf("core refused audit events: %d %s: %s", e.Status, e.Code, e.Message)
}

// sent is an event as core takes it: with who and which request it came
// from.
type sent struct {
	Event
	Identity    string `json:"identity,omitempty"`
	RequestID   string `json:"requestId,omitempty"`
	TraceParent string `json:"traceparent,omitempty"`
}

// Recorder records events with the plugin's token. Make one with New, and
// run Run for Report.
type Recorder struct {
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
	ev  sent
}

// Option changes a Recorder.
type Option func(*Recorder)

// WithHTTP sends with c rather than a client with a 10 s timeout.
func WithHTTP(c *http.Client) Option { return func(r *Recorder) { r.http = c } }

// WithLogger logs with l rather than slog's default.
func WithLogger(l *slog.Logger) Option { return func(r *Recorder) { r.log = l } }

// WithMaxQueue holds at most n reported events before dropping the
// oldest.
func WithMaxQueue(n int) Option { return func(r *Recorder) { r.maxQueue = max(n, 1) } }

// New makes a Recorder for core (KIGUMI_CORE) and token (KIGUMI_TOKEN).
func New(core, token string, opts ...Option) *Recorder {
	r := &Recorder{core: core, token: token, http: &http.Client{Timeout: 10 * time.Second, Transport: logs.Transport(nil)}, log: slog.Default(),
		maxQueue: DefaultMaxQueue, wake: make(chan struct{}, 1)}
	for _, o := range opts {
		o(r)
	}
	return r
}

// stamp makes evs as core takes them, from req: who made it, its id and
// its trace. A nil req leaves the actor the plugin.
func stamp(ctx context.Context, req *http.Request, evs []Event) []sent {
	out := make([]sent, len(evs))
	for i, e := range evs {
		out[i] = sent{Event: e, TraceParent: logs.TraceParent(ctx)}
		if req != nil {
			out[i].RequestID = req.Header.Get("X-Request-Id")
			if e.Actor == nil {
				out[i].Identity = req.Header.Get(identity.Header)
			}
		}
	}
	return out
}

// Record records evs, all or none, and returns once they are on disk.
// It fails with ErrUnavailable when the trail cannot take them now, and
// with an *Error when core refuses them as wrong. req is the request the
// action was asked in, nil for the plugin's own. A nil Recorder records
// nothing.
func (r *Recorder) Record(ctx context.Context, req *http.Request, evs ...Event) error {
	if r == nil || len(evs) == 0 {
		return nil
	}
	all := stamp(ctx, req, evs)
	for len(all) > 0 {
		n := min(len(all), maxBatch)
		if err := r.send(ctx, all[:n]); err != nil {
			if re, ok := errors.AsType[*retryError](err); ok {
				return fmt.Errorf("%w: %w", ErrUnavailable, re.err)
			}
			return err
		}
		all = all[n:]
	}
	return nil
}

// Report queues evs and returns at once; it never blocks, so it may be
// called while holding a lock. Run sends them. Past the queue's size it
// drops the oldest, logging how many. A nil Recorder records nothing.
func (r *Recorder) Report(ctx context.Context, req *http.Request, evs ...Event) {
	if r == nil || len(evs) == 0 {
		return
	}
	r.mu.Lock()
	for _, e := range stamp(ctx, req, evs) {
		r.seq++
		r.queue = append(r.queue, queued{r.seq, e})
	}
	if over := len(r.queue) - r.maxQueue; over > 0 {
		r.queue = append(r.queue[:0:0], r.queue[over:]...)
		r.dropped += over
	}
	r.mu.Unlock()
	select {
	case r.wake <- struct{}{}:
	default:
	}
}

// Run sends reported events until ctx ends, then tries once more for a
// moment. Events core refuses as wrong are logged and dropped; while core
// is away, busy or the trail unavailable, Run waits and tries again,
// keeping the order. Core takes a request's identity up to 10 minutes
// after it expired: events queued longer lose it, and are refused.
func (r *Recorder) Run(ctx context.Context) {
	if r == nil {
		return
	}
	backoff := retryMin
	for {
		if ctx.Err() != nil {
			fctx, cancel := context.WithTimeout(context.Background(), flushFor)
			for r.pending() > 0 && r.sendQueued(fctx) == nil {
			}
			cancel()
			if n := r.pending(); n > 0 {
				r.log.Error("audit events not recorded at shutdown", "events", n)
			}
			return
		}
		if r.pending() == 0 {
			select {
			case <-r.wake:
			case <-ctx.Done():
			}
			continue
		}
		err := r.sendQueued(ctx)
		if err == nil {
			backoff = retryMin
			continue
		}
		wait := backoff
		if re, ok := err.(*retryError); ok && re.after > 0 {
			wait = re.after
		}
		r.log.Warn("cannot record audit events yet; trying again", "err", err, "queued", r.pending(), "in", wait)
		select {
		case <-time.After(wait):
		case <-ctx.Done():
		}
		backoff = min(backoff*2, retryMax)
	}
}

// Flush sends what Report queued, in order, until none is left or core
// cannot take them now (a nil error, or why not). Events core refuses as
// wrong are dropped as Run drops them. It is for tests and for a shutdown
// that cannot wait for Run.
func (r *Recorder) Flush(ctx context.Context) error {
	if r == nil {
		return nil
	}
	for r.pending() > 0 {
		if err := r.sendQueued(ctx); err != nil {
			return err
		}
	}
	return nil
}

func (r *Recorder) pending() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.queue)
}

// sendQueued sends the oldest batch: nil once it is recorded or dropped as
// refused, a *retryError to try again later.
func (r *Recorder) sendQueued(ctx context.Context) error {
	r.mu.Lock()
	n := min(len(r.queue), maxBatch)
	batch := make([]sent, n)
	var last uint64
	for i, q := range r.queue[:n] {
		batch[i], last = q.ev, q.seq
	}
	dropped := r.dropped
	r.dropped = 0
	r.mu.Unlock()
	if dropped > 0 {
		r.log.Error("dropped audit events past the queue's size", "dropped", dropped)
	}
	if n == 0 {
		return nil
	}
	err := r.send(ctx, batch)
	if _, ok := errors.AsType[*retryError](err); ok {
		return err
	}
	if err != nil {
		r.log.Error("core refused audit events; dropping them", "err", err, "events", n, "first", batch[0].Type)
	}
	// Remove the batch, but for what Report dropped since for want of room.
	r.mu.Lock()
	i := 0
	for i < len(r.queue) && r.queue[i].seq <= last {
		i++
	}
	r.queue = r.queue[i:]
	r.mu.Unlock()
	return nil
}

// retryError is a send to try again, after a while.
type retryError struct {
	err   error
	after time.Duration
}

func (e *retryError) Error() string { return e.err.Error() }

// send posts batch: nil once recorded, a *retryError for a send to try
// again, an *Error for one core refuses as wrong.
func (r *Recorder) send(ctx context.Context, batch []sent) error {
	body, err := json.Marshal(map[string]any{"events": batch})
	if err != nil {
		return &Error{Status: 0, Code: "unencodable", Message: err.Error()}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, r.core+reportPath, bytes.NewReader(body))
	if err != nil {
		return &retryError{err: err}
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+r.token)
	resp, err := r.http.Do(req)
	if err != nil {
		return &retryError{err: err}
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	switch {
	case resp.StatusCode == http.StatusOK:
		return nil
	case resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode == http.StatusUnauthorized || resp.StatusCode >= 500:
		after := time.Duration(0)
		if s, err := strconv.Atoi(resp.Header.Get("Retry-After")); err == nil && s > 0 {
			after = time.Duration(s) * time.Second
		}
		return &retryError{err: fmt.Errorf("core answered %d: %s", resp.StatusCode, bytes.TrimSpace(raw)), after: after}
	default:
		var e struct {
			Error struct{ Code, Message string } `json:"error"`
		}
		_ = json.Unmarshal(raw, &e)
		return &Error{Status: resp.StatusCode, Code: e.Error.Code, Message: e.Error.Message}
	}
}
