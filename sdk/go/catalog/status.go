package catalog

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/core"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/logs"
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
	// Severity is how bad being False is: Error ("", the default) or
	// Warning, problems the entity's page counts, or Info, none, such as
	// a schedule that is off now.
	Severity string `json:"severity,omitempty"`
}

// ConditionReady is the condition type every plugin that acts on an
// entity reports: True when it does as the entity says, False with why
// when it cannot, summing up its other conditions, so tools ask every
// plugin the same question. The other types are each plugin's own.
const ConditionReady = "Ready"

// The severities of a False Condition.
const (
	SeverityError   = "Error"
	SeverityWarning = "Warning"
	SeverityInfo    = "Info"
)

// StatusReporter sends the plugin's statuses of entities to the catalog.
// It keeps each entity's conditions, by type, as the plugin set them last,
// and the catalog's copy of them follows: Report and Remove never block,
// and Run sends each entity's latest conditions, all of them, once,
// skipping what the catalog has already, and tries again while the
// catalog is away. Make one with NewStatusReporter and run Run.
type StatusReporter struct {
	core, token string
	http        *http.Client
	log         *slog.Logger
	resend      time.Duration

	mu      sync.Mutex
	want    map[string][]Condition // ref -> the conditions set; none: clear
	sent    map[string][]Condition // ref -> what the catalog has
	dirty   map[string]bool        // refs to send
	flying  string                 // the ref being sent, whose sent is not known yet
	pending []string               // the dirty refs, oldest first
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
	r := &StatusReporter{core: strings.TrimSuffix(core, "/"), token: token, http: &http.Client{Timeout: 10 * time.Second, Transport: logs.Transport(nil)},
		log: slog.Default(), resend: DefaultStatusResend,
		want: map[string][]Condition{}, sent: map[string][]Condition{}, dirty: map[string]bool{}, wake: make(chan struct{}, 1)}
	for _, o := range opts {
		o(r)
	}
	return r
}

// Report sets conditions of the entity ref (kind:namespace/name, a full
// ref), each replacing the one of its type, as Kubernetes'
// SetStatusCondition does; the plugin's other conditions of ref stay.
// Setting what the catalog has already sends nothing. A nil
// StatusReporter reports nothing.
func (r *StatusReporter) Report(ref string, conds ...Condition) {
	if r == nil || len(conds) == 0 {
		return
	}
	r.change(ref, func(cur []Condition) []Condition {
		for _, c := range conds {
			if i := slices.IndexFunc(cur, func(o Condition) bool { return o.Type == c.Type }); i >= 0 {
				cur[i] = c
			} else {
				cur = append(cur, c)
			}
		}
		return cur
	})
}

// Remove drops the conditions of types from ref's, as when the plugin no
// longer observes them.
func (r *StatusReporter) Remove(ref string, types ...string) {
	if r == nil {
		return
	}
	r.change(ref, func(cur []Condition) []Condition {
		return slices.DeleteFunc(cur, func(c Condition) bool { return slices.Contains(types, c.Type) })
	})
}

// Clear forgets the plugin's status of ref, as when it no longer acts on
// the entity.
func (r *StatusReporter) Clear(ref string) {
	if r == nil {
		return
	}
	r.change(ref, func([]Condition) []Condition { return nil })
}

// change applies fn to a copy of ref's conditions and marks ref to send
// when they then differ from what the catalog has.
func (r *StatusReporter) change(ref string, fn func([]Condition) []Condition) {
	r.mu.Lock()
	cur := fn(slices.Clone(r.want[ref]))
	if len(cur) == 0 {
		delete(r.want, ref)
	} else {
		r.want[ref] = cur
	}
	sent, known := r.sent[ref]
	same := known && slices.Equal(sent, cur) || !known && len(cur) == 0
	// While ref is sent, sent is what the catalog had before: send again
	// after, or a change back to it would be lost.
	if same && r.flying != ref || r.dirty[ref] {
		r.mu.Unlock()
		return // nothing to send, or sent with what it is then
	}
	r.mark(ref)
	r.mu.Unlock()
	select {
	case r.wake <- struct{}{}:
	default:
	}
}

// mark has ref sent; r.mu is held.
func (r *StatusReporter) mark(ref string) {
	if !r.dirty[ref] {
		r.dirty[ref] = true
		r.pending = append(r.pending, ref)
	}
}

// ResendAll sends every status the catalog should have again, as after
// it restarted.
func (r *StatusReporter) ResendAll() {
	if r == nil {
		return
	}
	r.mu.Lock()
	r.sent = map[string][]Condition{}
	for ref := range r.want {
		r.mark(ref)
	}
	r.mu.Unlock()
	select {
	case r.wake <- struct{}{}:
	default:
	}
}

// Reset forgets every status without clearing it at the catalog, as when
// another replica reports them from now on (store.DB.Lead).
func (r *StatusReporter) Reset() {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.want, r.sent, r.dirty, r.pending = map[string][]Condition{}, map[string][]Condition{}, map[string]bool{}, nil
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
		r.mu.Lock()
		r.flying = ""
		r.mu.Unlock()
		switch {
		case ctx.Err() != nil:
			return
		case retry:
			r.requeue(ref)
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

// take is the oldest ref to send and its conditions now, nil to clear.
func (r *StatusReporter) take() (string, []Condition, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.pending) == 0 {
		return "", nil, false
	}
	ref := r.pending[0]
	r.pending = r.pending[1:]
	delete(r.dirty, ref)
	r.flying = ref
	return ref, slices.Clone(r.want[ref]), true
}

// requeue has ref sent again later.
func (r *StatusReporter) requeue(ref string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.want[ref] == nil && r.sent[ref] == nil {
		return // forgotten meanwhile (Reset)
	}
	r.mark(ref)
}

// send puts (or with nil conds, deletes) ref's status. retry is for an
// answer to try again later: the catalog away, starting or busy.
func (r *StatusReporter) send(ctx context.Context, ref string, conds []Condition) (retry bool, err error) {
	kind, rest, ok := strings.Cut(ref, ":")
	ns, name, ok2 := strings.Cut(rest, "/")
	if !ok || !ok2 || kind == "" || ns == "" || name == "" {
		return false, fmt.Errorf("%q is not a full entity ref", ref)
	}
	u := statusPath + url.PathEscape(kind) + "/" + url.PathEscape(ns) + "/" + url.PathEscape(name)
	method, body := http.MethodDelete, []byte(nil)
	if conds != nil {
		method = http.MethodPut
		body, _ = json.Marshal(map[string]any{"conditions": conds})
	}
	req := core.Request{Method: method, Path: u, MaxAnswer: 64 << 10, Repeatable: true}
	if body != nil {
		req.Body = body
	}
	resp, err := (&core.Client{URL: r.core, Token: r.token, HTTP: r.http}).Do(ctx, req)
	if err != nil {
		return true, err
	}
	raw := resp.Body
	switch c := resp.Status; {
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
