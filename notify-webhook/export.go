package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/catalog"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/core"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/events"
)

// The exporter hears every event that may leave kigumi (core's
// exportable watch, which kigumi.yml lets the plugin make with
// plugins[].exportEvents) and queues it for each subscription that takes
// its type. Whether the receiver may have it is decided as it is sent, as
// the subscription's account, so a permission taken away in between holds.
//
// It keeps the hub's version it reached once every event before it was
// queued (events/resource-version), and watches from there after a
// restart. When that is gone, as after core restarted, or events came
// while the catalog had not listed every subscription, each subscription
// is sent a resync: its receiver reads again what it keeps.

const (
	rvFile       = "resource-version"
	rvFlush      = time.Second
	resyncGap    = "gap"
	resyncBulk   = "bulk"
	resyncStart  = "start"
	resyncResume = "resume"
)

type exporter struct {
	s   *server
	dir string

	// refused is set while core refuses the watch (403): kigumi.yml does
	// not let the plugin export events.
	refused atomic.Bool
	// missed is set when events came before the catalog listed every
	// subscription: once it has, each one is sent a resync.
	missed atomic.Bool

	mu        sync.Mutex
	queues    map[string]*queue // by subscription ref
	senders   map[string]context.CancelFunc
	suspended map[string]bool // as last seen
	known     bool            // the catalog listed every subscription once
	rv, saved string
}

func newExporter(s *server, dir string) *exporter {
	return &exporter{s: s, dir: dir, queues: map[string]*queue{}, senders: map[string]context.CancelFunc{}, suspended: map[string]bool{}}
}

// run watches until ctx ends.
func (e *exporter) run(ctx context.Context) {
	for ref := range keptQueues(e.dir) {
		if _, err := e.queue(ref); err != nil {
			slog.Error("cannot open an event subscription's queue", "subscription", ref, "err", err)
		}
	}
	b, _ := os.ReadFile(filepath.Join(e.dir, queueDir, rvFile))
	start := strings.TrimSpace(string(b))
	e.rv, e.saved = start, start
	first := start == "" // nothing was heard before: nothing was missed
	inf := events.NewInformer(e.s.catalog.Core, e.s.coreToken, events.InformerOptions{
		Name: "exportable", Exportable: true, ResourceVersion: start, Resync: -1,
		List: func(ctx context.Context) error {
			if first {
				first = false
				return nil
			}
			e.resyncAll(ctx, resyncGap)
			return nil
		},
		OnEvent:   func(ev events.Received) { e.heard(ev.Context(ctx), ev) },
		OnVersion: func(rv string) { e.mu.Lock(); e.rv = rv; e.mu.Unlock() },
	})
	go e.flush(ctx)
	inf.Run(ctx)
	e.save()
}

// flush keeps the version reached, at most every rvFlush: after a crash
// the plugin hears at most that much again, and receivers drop what they
// had by webhook-id.
func (e *exporter) flush(ctx context.Context) {
	t := time.NewTicker(rvFlush)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			e.save()
		}
	}
}

func (e *exporter) save() {
	e.mu.Lock()
	rv, saved := e.rv, e.saved
	e.mu.Unlock()
	if rv == saved || rv == "" {
		return
	}
	if err := writePrivate(filepath.Join(e.dir, queueDir, rvFile), []byte(rv+"\n")); err != nil {
		slog.Error("cannot keep the events' resource version; a restart hears more again", "err", err)
		return
	}
	e.mu.Lock()
	e.saved = rv
	e.mu.Unlock()
}

// heard queues ev for each subscription that takes its type: as it is,
// or as a resync when it is about no entity, such as the catalog's
// "many changed".
func (e *exporter) heard(ctx context.Context, ev events.Received) {
	subs, complete := e.s.subs.Load(ctx)
	if !complete {
		e.missed.Store(true)
	}
	x, err := e.s.types.lookup(ctx, ev.Type)
	if err != nil || x == nil {
		// Core sends only exportable types: one not listed yet is a gap.
		e.missed.Store(true)
		return
	}
	raw, _ := json.Marshal(ev)
	ents := entitiesOf(x, ev.Subject, ev.Data)
	about := len(ents) > 0
	for _, sub := range subs {
		if sub.Suspend || !sub.covers(ev.Type) {
			continue
		}
		// What spec.entities rules out by kind, namespace or name is not
		// the subscription's at all: not queued, not on its Deliveries tab.
		if about && sub.Entities != nil && !slices.ContainsFunc(ents, sub.Entities.MayMatchRef) {
			continue
		}
		it := item{ID: deliveryID(sub.Ref, ev.Source, ev.ID), At: e.s.now().UTC(), Event: raw}
		if !about {
			it = item{ID: newID(), At: it.At, Resync: resyncBulk}
		}
		e.add(sub.Ref, it)
	}
}

// add queues it for ref.
func (e *exporter) add(ref string, it item) {
	q, err := e.queue(ref)
	if err == nil {
		var dropped int
		dropped, err = q.add(it, e.s.config().eventsMaxQueue())
		if dropped > 0 {
			e.s.m.dropped.Add(float64(dropped))
			e.s.m.resyncs.WithLabelValues("overflow").Inc()
		}
	}
	if err != nil {
		slog.Error("cannot queue an event; its subscription is sent a resync once it can", "subscription", ref, "err", err)
		e.missed.Store(true)
		return
	}
	if it.Resync != "" {
		e.s.m.resyncs.WithLabelValues(it.Resync).Inc()
	}
}

// resyncAll queues a resync for every subscription that is not suspended.
// Those the catalog hasn't read yet get theirs once it has (reconcile).
func (e *exporter) resyncAll(ctx context.Context, why string) {
	subs, complete := e.s.subs.Load(ctx)
	if !complete {
		e.missed.Store(true)
	}
	for _, sub := range subs {
		if !sub.Suspend {
			e.add(sub.Ref, item{ID: newID(), At: e.s.now().UTC(), Resync: why})
		}
	}
}

// queue is ref's queue, opened once.
func (e *exporter) queue(ref string) (*queue, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if q, ok := e.queues[ref]; ok {
		return q, nil
	}
	q, err := openQueue(e.dir, ref)
	if err != nil {
		return nil, err
	}
	e.queues[ref] = q
	return q, nil
}

// probe asks core whether it lets the plugin export events, as a watch
// would, so subscriptions say so while it doesn't.
func (e *exporter) probe(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	calls := &core.Client{URL: e.s.catalog.Core, Token: e.s.coreToken, HTTP: e.s.coreHTTP}
	ans, err := calls.Do(ctx, core.Request{Path: "/_kigumi/events?exportable=true&limit=0"})
	if err != nil {
		return
	}
	e.refused.Store(ans.Status == http.StatusForbidden)
}

// reconcile follows the subscriptions: a sender for each, a resync for
// one new or resumed, and a suspended one's queue emptied; the queue of
// one gone, once the catalog has listed every subscription, removed.
func (e *exporter) reconcile(ctx context.Context) {
	e.probe(ctx)
	subs, complete := e.s.subs.Load(ctx)
	if complete && e.missed.Swap(false) {
		e.resyncAll(ctx, resyncGap)
	}
	live := map[string]bool{}
	for _, sub := range subs {
		live[sub.Ref] = true
		q, err := e.queue(sub.Ref)
		if err != nil {
			slog.Error("cannot open an event subscription's queue", "subscription", sub.Ref, "err", err)
			continue
		}
		e.mu.Lock()
		was, seen := e.suspended[sub.Ref]
		_, sending := e.senders[sub.Ref]
		e.suspended[sub.Ref] = sub.Suspend
		known := e.known
		e.mu.Unlock()
		switch {
		case sub.Suspend && (!seen || !was):
			if err := q.clear(); err != nil {
				slog.Error("cannot empty a suspended subscription's queue", "subscription", sub.Ref, "err", err)
			}
		case !sub.Suspend && seen && was:
			e.add(sub.Ref, item{ID: newID(), At: e.s.now().UTC(), Resync: resyncResume})
		case !sub.Suspend && !seen && known:
			e.add(sub.Ref, item{ID: newID(), At: e.s.now().UTC(), Resync: resyncStart})
		}
		if !sending {
			sctx, cancel := context.WithCancel(ctx)
			e.mu.Lock()
			e.senders[sub.Ref] = cancel
			e.mu.Unlock()
			go e.s.send(sctx, q)
		}
	}
	if !complete {
		return
	}
	e.mu.Lock()
	e.known = true
	var gone []*queue
	for ref, q := range e.queues {
		if !live[ref] {
			if cancel := e.senders[ref]; cancel != nil {
				cancel()
			}
			delete(e.senders, ref)
			delete(e.queues, ref)
			delete(e.suspended, ref)
			gone = append(gone, q)
		}
	}
	e.mu.Unlock()
	for _, q := range gone {
		q.close(true)
		e.s.records.forget(q.ref)
	}
}

// reconcileSubscriptions follows the subscriptions at each change the
// Watcher hears and every few seconds: their senders and queues, their
// Ready conditions.
func (s *server) reconcileSubscriptions(ctx context.Context, w *catalog.Watcher) {
	kick := make(chan struct{}, 1)
	w.On([]string{subscriptionKind, webhookKind, "serviceaccount"}, func(catalog.Change) {
		select {
		case kick <- struct{}{}:
		default:
		}
	})
	t := time.NewTicker(5 * time.Second)
	defer t.Stop()
	for {
		s.exporter.reconcile(ctx)
		select {
		case <-ctx.Done():
			return
		case <-kick:
			s.subs.Forget()
		case <-t.C:
		}
	}
}

// depth is every queue's items, and the oldest's age; none without core.
func (e *exporter) depth() (int, time.Duration) {
	if e == nil {
		return 0, 0
	}
	e.mu.Lock()
	qs := make([]*queue, 0, len(e.queues))
	for _, q := range e.queues {
		qs = append(qs, q)
	}
	e.mu.Unlock()
	n, oldest := 0, time.Time{}
	for _, q := range qs {
		d, at := q.depth()
		n += d
		if d > 0 && (oldest.IsZero() || at.Before(oldest)) {
			oldest = at
		}
	}
	if oldest.IsZero() {
		return n, 0
	}
	return n, e.s.now().Sub(oldest)
}

// deliveryID is the webhook-id and CloudEvent id of an event for a
// subscription: the same each time it is sent, different for each
// subscription, so receivers drop one sent twice.
func deliveryID(sub, source, id string) string {
	sum := sha256.Sum256([]byte(sub + "\x00" + source + "\x00" + id))
	return hex.EncodeToString(sum[:16])
}

// refsAt answers the refs at path in an event: its subject, or a data
// field of one ref or a list of them.
func refsAt(path, subject string, data json.RawMessage) []string {
	if path == "subject" {
		if subject == "" {
			return nil
		}
		return []string{subject}
	}
	f, ok := strings.CutPrefix(path, "data.")
	if !ok {
		return nil
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(data, &fields) != nil {
		return nil
	}
	var one string
	if json.Unmarshal(fields[f], &one) == nil {
		if one == "" {
			return nil
		}
		return []string{one}
	}
	var many []string
	_ = json.Unmarshal(fields[f], &many)
	out := many[:0]
	for _, v := range many {
		if v != "" {
			out = append(out, v)
		}
	}
	return out
}

// entitiesOf answers what an event of a type exported as x is about.
func entitiesOf(x *export, subject string, data json.RawMessage) []string {
	return refsAt(x.Entities, subject, data)
}
