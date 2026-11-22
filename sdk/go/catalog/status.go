package catalog

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// A plugin that acts on catalog entities reports what it observes about
// each through entity-status.v1, which the catalog shows on the entity's
// page, as a Kubernetes controller writes an object's status: a Webhook
// whose last delivery failed, a Workflow its engine cannot find. The
// manifest names entity-status.v1 in requires or optional.

const (
	statusPath = "/_kigumi/cap/entity-status.v1/entities/"
	// DefaultStatusResend is how often a StatusReporter sends every
	// status again: the catalog keeps them in memory, so one that
	// restarted has them back within it.
	DefaultStatusResend = 2 * time.Minute
)

// Condition is one aspect of what a plugin observes about an entity.
type Condition struct {
	Type    string `json:"type"`   // CamelCase, such as Delivering
	Status  string `json:"status"` // True, False or Unknown
	Reason  string `json:"reason,omitempty"`
	Message string `json:"message,omitempty"` // for whoever may read the entity: no secrets
}

// StatusReporter sends the plugin's statuses of entities to the catalog.
// Report never blocks: Run sends the latest status of each entity, once,
// skipping what the catalog has already, and tries again while the
// catalog is away. Make one with NewStatusReporter and run Run.
type StatusReporter struct {
	core, token string
	http        *http.Client
	log         *slog.Logger
	resend      time.Duration

	mu      sync.Mutex
	want    map[string][]Condition // ref -> latest; nil conditions: clear
	sent    map[string][]Condition // ref -> what the catalog has
	pending []string               // refs to send, oldest first
	wake    chan struct{}
}

// StatusOption changes a StatusReporter.
type StatusOption func(*StatusReporter)

// WithStatusHTTP sends with c rather than a client with a 10 s timeout.
func WithStatusHTTP(c *http.Client) StatusOption { return func(r *StatusReporter) { r.http = c } }

// WithStatusLogger logs with l rather than slog's default.
func WithStatusLogger(l *slog.Logger) StatusOption { return func(r *StatusReporter) { r.log = l } }

// WithStatusResend sends every status again every d, ±10%; 0 or less
// never.
func WithStatusResend(d time.Duration) StatusOption { return func(r *StatusReporter) { r.resend = d } }

// NewStatusReporter makes a StatusReporter for core (KIGUMI_CORE) and
// token (KIGUMI_TOKEN).
func NewStatusReporter(core, token string, opts ...StatusOption) *StatusReporter {
	r := &StatusReporter{core: strings.TrimSuffix(core, "/"), token: token, http: &http.Client{Timeout: 10 * time.Second},
		log: slog.Default(), resend: DefaultStatusResend,
		want: map[string][]Condition{}, sent: map[string][]Condition{}, wake: make(chan struct{}, 1)}
	for _, o := range opts {
		o(r)
	}
	return r
}

// Report sets the plugin's status of the entity ref (kind:namespace/name,
// a full ref) to conds. Reporting what the catalog has already sends
// nothing. A nil StatusReporter reports nothing.
func (r *StatusReporter) Report(ref string, conds ...Condition) {
	if r == nil || len(conds) == 0 {
		return
	}
	r.queue(ref, slices.Clone(conds))
}

// Clear forgets the plugin's status of ref, as when it no longer acts on
// the entity.
func (r *StatusReporter) Clear(ref string) {
	if r == nil {
		return
	}
	r.queue(ref, nil)
}

func (r *StatusReporter) queue(ref string, conds []Condition) {
	r.mu.Lock()
	if _, waiting := r.want[ref]; !waiting {
		// Nothing to send for what the catalog has, or a clear of nothing.
		if sent, known := r.sent[ref]; known && slices.Equal(sent, conds) || !known && conds == nil {
			r.mu.Unlock()
			return
		}
		r.pending = append(r.pending, ref)
	}
	r.want[ref] = conds
	r.mu.Unlock()
	select {
	case r.wake <- struct{}{}:
	default:
	}
}

// ResendAll sends every status the catalog should have again, as after
// it restarted.
func (r *StatusReporter) ResendAll() {
	if r == nil {
		return
	}
	r.mu.Lock()
	sent := r.sent
	r.sent = map[string][]Condition{}
	r.mu.Unlock()
	for ref, conds := range sent {
		r.queue(ref, conds)
	}
}

// Run sends until ctx ends.
func (r *StatusReporter) Run(ctx context.Context) {
	var resend <-chan time.Time
	next := func() {
		if r.resend > 0 {
			resend = time.After(r.resend + time.Duration((rand.Float64()*0.2-0.1)*float64(r.resend)))
		}
	}
	next()
	backoff := 500 * time.Millisecond
	for {
		ref, conds, ok := r.take()
		if !ok {
			select {
			case <-ctx.Done():
				return
			case <-r.wake:
			case <-resend:
				r.ResendAll()
				next()
			}
			continue
		}
		retry, err := r.send(ctx, ref, conds)
		switch {
		case ctx.Err() != nil:
			return
		case retry:
			r.requeue(ref, conds)
			r.log.Warn("cannot report an entity's status yet; trying again", "ref", ref, "err", err, "in", backoff)
			select {
			case <-ctx.Done():
				return
			case <-time.After(backoff):
			}
			backoff = min(backoff*2, 30*time.Second)
			continue
		case err != nil:
			r.log.Error("the catalog refused an entity's status; dropping it", "ref", ref, "err", err)
		}
		backoff = 500 * time.Millisecond
	}
}

// take is the oldest ref to send and its latest conditions.
func (r *StatusReporter) take() (string, []Condition, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.pending) == 0 {
		return "", nil, false
	}
	ref := r.pending[0]
	r.pending = r.pending[1:]
	conds := r.want[ref]
	delete(r.want, ref)
	return ref, conds, true
}

// requeue puts ref back, unless a newer status came meanwhile.
func (r *StatusReporter) requeue(ref string, conds []Condition) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, newer := r.want[ref]; newer {
		return
	}
	r.want[ref] = conds
	r.pending = append(r.pending, ref)
}

// send puts (or with nil conds, deletes) ref's status. retry is for an
// answer to try again later: the catalog away, starting or busy.
func (r *StatusReporter) send(ctx context.Context, ref string, conds []Condition) (retry bool, err error) {
	kind, rest, ok := strings.Cut(ref, ":")
	ns, name, ok2 := strings.Cut(rest, "/")
	if !ok || !ok2 || kind == "" || ns == "" || name == "" {
		return false, fmt.Errorf("%q is not a full entity ref", ref)
	}
	u := r.core + statusPath + url.PathEscape(kind) + "/" + url.PathEscape(ns) + "/" + url.PathEscape(name)
	method, body := http.MethodDelete, []byte(nil)
	if conds != nil {
		method = http.MethodPut
		body, _ = json.Marshal(map[string]any{"conditions": conds})
	}
	req, err := http.NewRequestWithContext(ctx, method, u, bytes.NewReader(body))
	if err != nil {
		return false, err
	}
	req.Header.Set("Authorization", "Bearer "+r.token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := r.http.Do(req)
	if err != nil {
		return true, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	switch c := resp.StatusCode; {
	case c == http.StatusNoContent || c == http.StatusOK:
		r.mu.Lock()
		if conds == nil {
			delete(r.sent, ref)
		} else {
			r.sent[ref] = conds
		}
		r.mu.Unlock()
		return false, nil
	case c == http.StatusNotFound:
		// The entity is gone, or not the catalog's: nothing to report on.
		return false, nil
	case c == http.StatusTooManyRequests || c == http.StatusUnauthorized || c >= 500:
		return true, fmt.Errorf("core answered %s: %s", strconv.Itoa(c), bytes.TrimSpace(raw))
	default:
		return false, fmt.Errorf("core answered %d: %s", c, bytes.TrimSpace(raw))
	}
}
