package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/catalog"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/core"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/events"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/store"
)

// The exporter hears every event that may leave kigumi (core's
// exportable watch, which kigumi.yml lets the plugin make with
// plugins[].exportEvents) and queues it for each subscription that takes
// its type. Whether the receiver may have it is decided as it is sent, as
// the subscription's account, so a permission taken away in between holds.
//
// One replica hears and sends at a time, holding the lease exporterLease;
// another goes on where it was when it stops. So it keeps in the store the
// hub's version it reached once every event before it was queued, and watches from there after a
// restart. When that is gone, as after core restarted, or events came
// while the catalog had not listed every subscription, each subscription
// is sent a resync: its receiver reads again what it keeps.

const (
	exporterLease = "events-out"
	rvName        = "resource-version"
	knownName     = "subscriptions-listed" // the catalog listed every one once
	rvFlush       = time.Second
	resyncGap     = "gap"
	resyncBulk    = "bulk"
	resyncStart   = "start"
	resyncResume  = "resume"
)

type exporter struct {
	s *server
	q *queues

	// refused is set while core refuses the watch (403): kigumi.yml does
	// not let the plugin export events.
	refused atomic.Bool
	// missed is set when events came before the catalog listed every
	// subscription: once it has, each one is sent a resync.
	missed atomic.Bool
	// resyncing is set while the resyncs for what was missed are queued.
	resyncing atomic.Bool

	mu        sync.Mutex
	senders   map[string]*sender // by subscription ref, while this replica sends
	rv, saved string
}

const (
	holdEvery = time.Second
	lookupFor = time.Minute // how long an event waits for the list of types
)

// sender sends one subscription's queue.
type sender struct {
	kick chan struct{} // something was queued
	stop context.CancelFunc
	done chan struct{}
}

func newExporter(s *server, db *store.DB) *exporter {
	return &exporter{s: s, q: &queues{db}, senders: map[string]*sender{}}
}

// run hears and sends while this replica is the one to, until ctx ends.
// changed tells when subscriptions did.
func (e *exporter) run(ctx context.Context, changed <-chan struct{}) {
	go e.probing(ctx)
	e.q.db.Lead(ctx, exporterLease, func(ctx context.Context) { e.lead(ctx, changed) })
}

// lead hears and sends until ctx ends and every sender has stopped.
func (e *exporter) lead(ctx context.Context, changed <-chan struct{}) {
	var start string
	for { // where to go on from has to be known
		var err error
		if start, err = e.q.recall(ctx, rvName); err == nil {
			break
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Second):
		}
	}
	e.mu.Lock()
	e.rv, e.saved = start, start
	e.mu.Unlock()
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
	var wg sync.WaitGroup
	wg.Go(func() { e.flush(ctx) })
	wg.Go(func() { e.follow(ctx, changed) })
	if e.q.db.Engine() == store.Postgres {
		wg.Go(func() { e.look(ctx) })
	}
	inf.Run(ctx)
	wg.Wait()
	e.mu.Lock()
	senders := e.senders
	e.senders = map[string]*sender{}
	e.mu.Unlock()
	for _, x := range senders {
		x.stop()
		<-x.done
	}
	e.save(context.WithoutCancel(ctx))
}

// look wakes the senders for what another replica queued: a dead letter
// tried again.
func (e *exporter) look(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(2 * time.Second):
		}
		refs, _ := e.q.waiting(ctx)
		for _, ref := range refs {
			e.wake(ref)
		}
	}
}

func (e *exporter) wake(ref string) {
	e.mu.Lock()
	x := e.senders[ref]
	e.mu.Unlock()
	if x != nil {
		select {
		case x.kick <- struct{}{}:
		default:
		}
	}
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
			e.save(ctx)
		}
	}
}

func (e *exporter) save(ctx context.Context) {
	// What was missed is only known here until its resyncs are queued: with
	// the version kept from before it, another replica hears it again.
	if e.missed.Load() || e.resyncing.Load() {
		return
	}
	e.mu.Lock()
	rv, saved := e.rv, e.saved
	e.mu.Unlock()
	if rv == saved || rv == "" {
		return
	}
	if err := e.q.remember(ctx, rvName, rv); err != nil {
		if !errors.Is(err, store.ErrUnavailable) && ctx.Err() == nil {
			slog.Error("cannot keep the events' resource version; a restart hears more again", "err", err)
		}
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
	var x *export
	since := time.Now()
	err := e.hold(ctx, func() (again bool, err error) {
		x, err = e.s.types.lookup(ctx, ev.Type)
		return time.Since(since) < lookupFor, err
	})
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
		// Core keeps the events: while the store is away this one waits, and
		// those after it with it.
		_ = e.hold(ctx, func() (bool, error) {
			err := e.add(ctx, sub.Ref, it)
			return errors.Is(err, store.ErrUnavailable), err
		})
	}
}

// hold calls do until it works, isn't worth trying again or ctx ends.
func (e *exporter) hold(ctx context.Context, do func() (again bool, err error)) error {
	for {
		again, err := do()
		if err == nil || !again {
			return err
		}
		select {
		case <-ctx.Done():
			e.missed.Store(true)
			return err
		case <-time.After(holdEvery):
		}
	}
}

// add queues it for ref.
func (e *exporter) add(ctx context.Context, ref string, it item) error {
	dropped, err := e.q.add(ctx, ref, it, e.s.config().eventsMaxQueue())
	if errors.Is(err, store.ErrUnavailable) && it.Resync == "" && ctx.Err() == nil {
		return err // it is tried again
	}
	if err != nil {
		slog.Error("cannot queue an event; its subscription is sent a resync once it can", "subscription", ref, "err", err)
		e.missed.Store(true)
		return err
	}
	e.queued(ref, dropped)
	if it.Resync != "" {
		e.s.m.resyncs.WithLabelValues(it.Resync).Inc()
	}
	return nil
}

// queued counts what a full queue dropped for something queued for ref, and
// has it sent.
func (e *exporter) queued(ref string, dropped int) {
	if dropped > 0 {
		e.s.m.dropped.Add(float64(dropped))
		e.s.m.resyncs.WithLabelValues("overflow").Inc()
	}
	e.wake(ref)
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
			e.add(ctx, sub.Ref, item{ID: newID(), At: e.s.now().UTC(), Resync: why})
		}
	}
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

// probing probes until ctx ends: every replica answers how subscriptions
// are.
func (e *exporter) probing(ctx context.Context) {
	t := time.NewTicker(5 * time.Second)
	defer t.Stop()
	for {
		e.probe(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// reconcile follows the subscriptions: a sender for each, a resync for
// one new or resumed, and a suspended one's queue emptied; the queue of
// one gone, once the catalog has listed every subscription, removed.
func (e *exporter) reconcile(ctx context.Context) {
	subs, complete := e.s.subs.Load(ctx)
	// While the store is away nothing is known to have changed: next time.
	had, err := e.q.known(ctx)
	if err != nil {
		return
	}
	listed, err := e.q.recall(ctx, knownName)
	if err != nil {
		return
	}
	if complete && e.missed.Load() {
		e.resyncing.Store(true)
		e.missed.Store(false)
		e.resyncAll(ctx, resyncGap)
		e.resyncing.Store(false)
	}
	live := map[string]bool{}
	for _, sub := range subs {
		live[sub.Ref] = true
		was, there := had[sub.Ref]
		seen := there && was >= 0
		err = nil
		switch {
		case sub.Suspend && (!seen || was == 0):
			err = e.q.clear(ctx, sub.Ref)
		case !sub.Suspend && seen && was == 1:
			err = e.add(ctx, sub.Ref, item{ID: newID(), At: e.s.now().UTC(), Resync: resyncResume})
		case !sub.Suspend && !seen && listed != "":
			err = e.add(ctx, sub.Ref, item{ID: newID(), At: e.s.now().UTC(), Resync: resyncStart})
		}
		if err == nil && (!seen || (was == 1) != sub.Suspend) {
			err = e.q.seen(ctx, sub.Ref, sub.Suspend)
		}
		if err != nil {
			slog.Error("cannot follow an event subscription; trying again", "subscription", sub.Ref, "err", err)
		}
		e.mu.Lock()
		if e.senders[sub.Ref] == nil {
			sctx, stop := context.WithCancel(ctx)
			x := &sender{kick: make(chan struct{}, 1), stop: stop, done: make(chan struct{})}
			e.senders[sub.Ref] = x
			go func() { defer close(x.done); e.s.send(sctx, e.q, sub.Ref, x.kick) }()
		}
		e.mu.Unlock()
	}
	if !complete {
		return
	}
	if listed == "" {
		if err := e.q.remember(ctx, knownName, "true"); err != nil {
			slog.Error("cannot keep that every event subscription was listed", "err", err)
		}
	}
	for ref := range had {
		if live[ref] {
			continue
		}
		e.mu.Lock()
		x := e.senders[ref]
		delete(e.senders, ref)
		e.mu.Unlock()
		if x != nil {
			x.stop()
			<-x.done
		}
		if err := e.q.forget(ctx, ref); err != nil {
			slog.Error("cannot remove what is kept of a removed event subscription; trying again", "subscription", ref, "err", err)
		}
	}
}

// watchSubscriptions tells of each change to what subscriptions are made of.
func (s *server) watchSubscriptions(w *catalog.Watcher) <-chan struct{} {
	kick := make(chan struct{}, 1)
	w.On([]string{subscriptionKind, webhookKind, "serviceaccount"}, func(catalog.Change) {
		select {
		case kick <- struct{}{}:
		default:
		}
	})
	return kick
}

// follow reconciles at each change and every few seconds.
func (e *exporter) follow(ctx context.Context, changed <-chan struct{}) {
	t := time.NewTicker(5 * time.Second)
	defer t.Stop()
	for {
		e.reconcile(ctx)
		select {
		case <-ctx.Done():
			return
		case <-changed:
			e.s.subs.Forget()
		case <-t.C:
		}
	}
}

// depth is every queue's items, and the oldest's age; none without core.
func (e *exporter) depth() (int, time.Duration) {
	if e == nil {
		return 0, 0
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	n, oldest, err := e.q.depth(ctx, "")
	if err != nil || oldest.IsZero() {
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
