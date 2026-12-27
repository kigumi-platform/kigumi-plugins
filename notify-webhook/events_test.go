package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/notifychannel/sent"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/store"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/store/storetest"
)

// TestQueue checks that a subscription's queue keeps its items in order,
// takes finished ones off, and on overflow drops the oldest events behind
// one resync.
func TestQueue(t *testing.T) {
	storetest.Run(t, migrations, func(t *testing.T, e *storetest.Env) {
		db, ctx, ref := e.Open(t), t.Context(), subscriptionKind+":default/dev"
		q := &queues{db}
		at := time.Unix(1700000000, 0).UTC()
		recs := &records{db: db, now: func() time.Time { return at }}
		ok := func(err error) {
			t.Helper()
			if err != nil {
				t.Fatal(err)
			}
		}
		add := func(it item) (dropped int) {
			t.Helper()
			dropped, err := q.add(ctx, ref, it, 100)
			ok(err)
			return dropped
		}
		head := func() item {
			t.Helper()
			it, _, err := q.head(ctx, ref)
			ok(err)
			return it
		}
		for _, id := range []string{"a", "b", "c"} {
			add(item{ID: id, At: at, Event: json.RawMessage(`{}`)})
		}
		add(item{ID: "other", At: at, Event: json.RawMessage(`{}`)})
		ok(recs.finish(ctx, ref, head(), outcome{done: resultDelivered}, 1, at))
		if n, oldest, err := q.depth(ctx, ref); err != nil || n != 3 || !oldest.Equal(at) {
			t.Fatalf("%d items, oldest %v, %v", n, oldest, err)
		}
		if it := head(); it.ID != "b" || string(it.Event) != `{}` {
			t.Fatalf("head: %+v", it)
		}

		// Two resyncs in a row are one.
		add(item{ID: "r1", At: at, Resync: resyncGap})
		add(item{ID: "r2", At: at, Resync: resyncGap})
		if n, _, _ := q.depth(ctx, ref); n != 4 {
			t.Fatalf("resyncs coalesce: %d items", n)
		}

		// Overflow: the oldest go, a resync comes first.
		ok(q.clear(ctx, ref))
		dropped := 0
		for i := range 105 {
			dropped += add(item{ID: strconv.Itoa(i), At: at, Event: json.RawMessage(`{}`)})
		}
		n, _, _ := q.depth(ctx, ref)
		if it := head(); n != 100 || it.Resync != "overflow" || dropped != 6 {
			t.Fatalf("overflow: %d items, %d dropped, head %+v", n, dropped, it)
		}
		ok(recs.finish(ctx, ref, head(), outcome{done: resultDelivered}, 1, at))
		if it := head(); it.ID != "6" {
			t.Errorf("after the resync: %q", it.ID)
		}

		// Removed: nothing is left, and what was being sent leaves nothing.
		sending := head()
		ok(q.forget(ctx, ref))
		ok(recs.finish(ctx, ref, sending, outcome{done: resultDelivered}, 1, at))
		known, err := q.known(ctx)
		ok(err)
		if _, total, _, err := recs.list(ctx, ref, 10, 0); err != nil || total != 0 || len(known) != 0 {
			t.Errorf("left %d records, %v, %v", total, known, err)
		}
	})
}

// TestRecords checks what the Deliveries tab keeps, and that a dead letter
// tried again is queued once, whoever asks at the same time.
func TestRecords(t *testing.T) {
	storetest.Run(t, migrations, func(t *testing.T, e *storetest.Env) {
		db, ctx, ref := e.Open(t), t.Context(), subscriptionKind+":default/dev"
		now := time.Unix(1700000000, 0).UTC()
		q, recs := &queues{db}, &records{db: db, now: func() time.Time { return now }}
		send := func(id, done string) {
			t.Helper()
			if _, err := q.add(ctx, ref, item{ID: id, At: now, Event: json.RawMessage(`{"type":"t","subject":"s"}`)}, 1000); err != nil {
				t.Fatal(err)
			}
			it, _, err := q.head(ctx, ref)
			if err != nil {
				t.Fatal(err)
			}
			if err := recs.finish(ctx, ref, it, outcome{done: done, res: result{status: 200, exchange: &exchange{}}}, 2, now); err != nil {
				t.Fatal(err)
			}
		}
		send("dead", resultDeadLettered)
		for i := range maxRecords + 5 {
			send(strconv.Itoa(i), resultDelivered)
		}
		page, total, dead, err := recs.list(ctx, ref, 2, 0)
		if err != nil || total != maxRecords+1 || dead != 1 || len(page) != 2 || page[0].ID != "204" || page[0].Type != "t" || page[0].Attempts != 2 || page[0].Exchange == nil {
			t.Fatalf("%d of %d, %d dead, %+v, %v", len(page), total, dead, page, err)
		}
		if rec, found, err := recs.get(ctx, ref, "10"); err != nil || !found || rec.Exchange != nil {
			t.Errorf("an old one's request: %+v %v %v", rec, found, err)
		}
		if rec, found, err := recs.get(ctx, ref, "dead"); err != nil || !found || !rec.Dead || rec.Exchange == nil {
			t.Errorf("the dead letter: %+v %v %v", rec, found, err)
		}
		var again atomic.Int32
		var wg sync.WaitGroup
		for range 5 {
			wg.Go(func() {
				switch _, err := recs.retry(ctx, ref, "dead", now.Add(time.Hour), 1000); {
				case err == nil:
					again.Add(1)
				case !errors.Is(err, errNoDeadLetter):
					t.Error(err)
				}
			})
		}
		wg.Wait()
		it, _, _ := q.head(ctx, ref)
		if n, _, _ := q.depth(ctx, ref); again.Load() != 1 || n != 1 || it.ID != "dead" || !it.At.Equal(now.Add(time.Hour)) || it.Event == nil {
			t.Errorf("tried again %d times: %d queued, %+v", again.Load(), n, it)
		}
		send("dead2", resultDeadLettered)
		now = now.Add(keepRecords + time.Hour)
		if n, err := recs.deadLetters(ctx); err != nil || n != 0 {
			t.Errorf("%d dead letters after their time, %v", n, err)
		}
	})
}

// TestFollow checks what following the subscriptions queues, also across
// restarts: nothing for those of the first start, a resync for one new or
// resumed, nothing for a suspended one, and all of a removed one gone.
func TestFollow(t *testing.T) {
	storetest.Run(t, migrations, func(t *testing.T, env *storetest.Env) {
		g := newRig(t)
		db := env.Open(t)
		g.s.db, g.s.records.db = db, db
		sub := func(name string, suspend bool) *subscription {
			return &subscription{Ref: subscriptionKind + ":default/" + name, Owner: "group:default/dev", Webhook: webhookKind + ":default/none", Suspend: suspend}
		}
		var subs []*subscription
		complete := true
		g.s.subs.Fetch = func(context.Context) ([]*subscription, bool, error) { return subs, complete, nil }
		// follow is one start of the plugin that sees now, and what waits.
		follow := func(now ...*subscription) string {
			t.Helper()
			subs = now
			g.s.subs.Invalidate()
			e := newExporter(g.s, db)
			ctx, stop := context.WithCancel(t.Context())
			e.reconcile(ctx)
			e.reconcile(ctx) // the same again changes nothing
			stop()
			for _, x := range e.senders {
				<-x.done
			}
			var out []string
			if err := db.Each(t.Context(), `SELECT subscription, resync FROM queued ORDER BY subscription, seq`, nil, func(scan func(...any) error) error {
				var ref, why string
				err := scan(&ref, &why)
				out = append(out, strings.TrimPrefix(ref, subscriptionKind+":default/")+" "+why)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			return strings.Join(out, ", ")
		}
		if got := follow(sub("a", false)); got != "" {
			t.Errorf("first start: %s", got)
		}
		if got := follow(sub("a", false), sub("b", false)); got != "b start" {
			t.Errorf("one made while stopped: %s", got)
		}
		if got := follow(sub("a", false), sub("b", true)); got != "" {
			t.Errorf("suspended: %s", got)
		}
		if got := follow(sub("a", false), sub("b", false)); got != "b resume" {
			t.Errorf("resumed: %s", got)
		}
		complete = false
		if got := follow(sub("a", false)); got != "b resume" {
			t.Errorf("not listed yet is not removed: %s", got)
		}
		complete = true
		if got := follow(sub("a", false)); got != "" {
			t.Errorf("removed: %s", got)
		}
	})
}

// TestMissedKeepsVersion checks that the version reached is not kept past
// an event that could not be queued until its subscriptions have a resync,
// so a replica that takes over in between hears the event again.
func TestMissedKeepsVersion(t *testing.T) {
	g := newRig(t)
	sub := &subscription{Ref: subscriptionKind + ":default/a", Owner: "group:default/dev", Webhook: webhookKind + ":default/none"}
	g.s.subs.Fetch = func(context.Context) ([]*subscription, bool, error) { return []*subscription{sub}, true, nil }
	e := newExporter(g.s, g.s.db)
	kept := func() string {
		t.Helper()
		e.save(t.Context())
		v, err := e.q.recall(t.Context(), rvName)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	e.rv = "1"
	if got := kept(); got != "1" {
		t.Fatalf("kept %q", got)
	}
	// Its turn ends while an event is being queued.
	over, stop := context.WithCancel(t.Context())
	stop()
	if err := e.add(over, sub.Ref, item{ID: "x", At: g.now, Event: json.RawMessage(`{}`)}); err == nil {
		t.Fatal("queued after its turn")
	}
	e.rv = "2"
	if got := kept(); got != "1" {
		t.Errorf("kept %q past a missed event", got)
	}
	ctx, end := context.WithCancel(t.Context())
	e.reconcile(ctx)
	end()
	for _, x := range e.senders {
		<-x.done
	}
	if got := kept(); got != "2" {
		t.Errorf("kept %q once the resync is queued", got)
	}
}

// TestHandover checks that of two replicas one sends at a time, and that
// when it stops the other goes on: every event once, each subscription's in
// order.
func TestHandover(t *testing.T) {
	url := storetest.Schema(t)
	var subs []*subscription
	for _, name := range []string{"a", "b", "c"} {
		subs = append(subs, &subscription{Ref: subscriptionKind + ":default/" + name, Owner: "group:default/dev", Webhook: webhookKind + ":default/ops"})
	}
	const each = 12
	replica := func() (*rig, *exporter) {
		g := newRig(t)
		db, err := store.Open(t.Context(), store.Options{URL: url, Migrations: migrations})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { db.Close() })
		g.s.db, g.s.records.db = db, db
		g.s.subs.Fetch = func(context.Context) ([]*subscription, bool, error) { return subs, true, nil }
		g.s.exporter = newExporter(g.s, db)
		return g, g.s.exporter
	}
	one, a := replica()
	two, b := replica()
	for i := range each {
		for _, sub := range subs {
			// Straight in: add makes resyncs in a row one.
			if _, err := a.q.db.Exec(t.Context(), `INSERT INTO queued (subscription, seq, id, at, event, resync) VALUES (?, ?, ?, ?, '', 'gap')`,
				sub.Ref, i+1, sub.Ref+" "+strconv.Itoa(i+10), store.Nanos(one.now)); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, sub := range subs {
		if _, err := a.q.db.Exec(t.Context(), `INSERT INTO subscriptions (ref, next, suspended) VALUES (?, ?, 0)`, sub.Ref, each+1); err != nil {
			t.Fatal(err)
		}
	}
	start := func(e *exporter) (stop func()) {
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan struct{})
		go func() { defer close(done); e.run(ctx, nil) }()
		stop = func() { cancel(); <-done }
		t.Cleanup(stop)
		return stop
	}
	wait := func(what string, ok func() bool) {
		t.Helper()
		for end := time.Now().Add(20 * time.Second); !ok(); time.Sleep(2 * time.Millisecond) {
			if time.Now().After(end) {
				t.Fatalf("%s: %d and %d sent", what, one.hook.count(), two.hook.count())
			}
		}
	}
	stopA := start(a)
	wait("the first sends", func() bool { return one.hook.count() > 3 })
	start(b)
	if n := two.hook.count(); n != 0 {
		t.Errorf("both send: the second sent %d", n)
	}
	stopA()
	wait("the second goes on", func() bool {
		n, _, err := b.q.depth(t.Context(), "")
		return err == nil && n == 0
	})
	seen, last := map[string]bool{}, map[string]string{}
	for _, g := range []*rig{one, two} {
		g.hook.mu.Lock()
		for _, r := range g.hook.got {
			id := r.Header.Get("webhook-id")
			ref, n, _ := strings.Cut(id, " ")
			if seen[id] || n <= last[ref] {
				t.Errorf("%s sent again or out of order, after %s", id, last[ref])
			}
			seen[id], last[ref] = true, n
		}
		g.hook.mu.Unlock()
	}
	if len(seen) != each*len(subs) || two.hook.count() == 0 {
		t.Errorf("%d events sent, %d by the second", len(seen), two.hook.count())
	}
}

// TestStoreDown checks that a notification is not sent while the plugin
// can't tell whether it was, and that the hub is asked to try again.
func TestStoreDown(t *testing.T) {
	g := newRig(t)
	db, err := store.Open(t.Context(), store.Options{URL: "postgres://127.0.0.1:1/none", Migrations: migrations})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	g.s.db, g.s.sent = db, sent.New(db)
	if rec := g.deliver("d1", "default/ops"); rec.Code != http.StatusServiceUnavailable || rec.Header().Get("Retry-After") == "" || g.hook.count() != 0 {
		t.Errorf("%d %s, %d requests", rec.Code, rec.Body, g.hook.count())
	}
}

// TestDeliveryID checks that an event's id is the same on every try and
// different for each subscription, so receivers deduplicate on it.
func TestDeliveryID(t *testing.T) {
	a := deliveryID("sub-a", "src", "1")
	if a != deliveryID("sub-a", "src", "1") || a == deliveryID("sub-b", "src", "1") || a == deliveryID("sub-a", "src", "2") {
		t.Fatal("delivery ids are not stable and distinct")
	}
}

// TestRefsAndFilter checks that what an event is about is read from its
// subject or data, and that refs the account can't read are left out.
func TestRefsAndFilter(t *testing.T) {
	data := json.RawMessage(`{"repositories":["repository:default/a","repository:default/b"],"entity":"component:default/x","startedBy":"user:default/bob","n":1}`)
	if got := refsAt("subject", "component:default/s", data); !slices.Equal(got, []string{"component:default/s"}) {
		t.Fatalf("subject: %v", got)
	}
	if got := refsAt("data.repositories", "", data); len(got) != 2 {
		t.Fatalf("list: %v", got)
	}
	if got := refsAt("data.entity", "", data); !slices.Equal(got, []string{"component:default/x"}) {
		t.Fatalf("one: %v", got)
	}
	if got := refsAt("data.missing", "", data); len(got) != 0 {
		t.Fatalf("missing: %v", got)
	}

	x := &export{Entities: "data.repositories", Refs: []string{"data.entity", "data.startedBy"}}
	paths := map[string][]string{"data.entity": {"component:default/x"}, "data.startedBy": {"user:default/bob"}}
	out := filtered(data, x, []string{"repository:default/a"}, paths, func(ref string) bool { return ref == "component:default/x" })
	var got map[string]any
	json.Unmarshal(out, &got)
	if repos := got["repositories"].([]any); len(repos) != 1 || repos[0] != "repository:default/a" {
		t.Fatalf("entities field: %v", got["repositories"])
	}
	if got["entity"] != "component:default/x" {
		t.Fatalf("a readable ref is kept: %v", got)
	}
	if _, ok := got["startedBy"]; ok {
		t.Fatalf("an unreadable ref is left out: %v", got)
	}
	if got["n"] != 1.0 {
		t.Fatalf("other fields stay: %v", got)
	}
}

// TestReadSubscription checks what an EventSubscription must be.
func TestReadSubscription(t *testing.T) {
	ok := func() *subEntity {
		var e subEntity
		e.Metadata.Name, e.Metadata.Namespace = "dev", "default"
		e.Spec.Owner = "group:default/dev"
		e.Spec.Webhook = webhookKind + ":default/dev-argo"
		e.Spec.ServiceAccount = "serviceaccount:default/dev-events"
		e.Spec.Types = []string{"deployment-source.*", "workflow.run.changed.v1"}
		return &e
	}
	sub, err := readSubscription(ok())
	if err != nil {
		t.Fatal(err)
	}
	if sub.Include != includeHint {
		t.Fatalf("include defaults to hint: %q", sub.Include)
	}
	for typ, want := range map[string]bool{
		"deployment-source.deployment.changed.v1": true, "workflow.run.changed.v1": true,
		"workflow.run.changed.v2": false, "deployment-sourcex.a.v1": false, "catalog.entity.changed.v1": false,
	} {
		if sub.covers(typ) != want {
			t.Errorf("covers(%s) = %v", typ, !want)
		}
	}
	for name, change := range map[string]func(*subEntity){
		"owner":   func(e *subEntity) { e.Spec.Owner = "user:default/bob" },
		"webhook": func(e *subEntity) { e.Spec.Webhook = "component:default/x" },
		"account": func(e *subEntity) { e.Spec.ServiceAccount = "user:default/bob" },
		"types":   func(e *subEntity) { e.Spec.Types = nil },
		"type":    func(e *subEntity) { e.Spec.Types = []string{"*"} },
		"include": func(e *subEntity) { e.Spec.Include = "all" },
	} {
		e := ok()
		change(e)
		if _, err := readSubscription(e); err == nil {
			t.Errorf("%s: a bad subscription was read", name)
		}
	}
}

// TestExchangeMasks checks that what the Deliveries tab keeps of a
// request never holds a secret: not the token, the signature, a header
// from a secret, or a URL from urlSecret.
func TestExchangeMasks(t *testing.T) {
	h := &webhook{URLSecret: "u", Headers: []header{{Name: "X-Api-Key", ValueSecret: "k"}, {Name: "X-Route", Value: "dev"}}}
	req, _ := http.NewRequest(http.MethodPost, "https://hooks.example.com/t0ken/path", nil)
	req.Header.Set("Authorization", "Bearer secret-token")
	req.Header.Set("webhook-signature", "v1,secret-sig")
	req.Header.Set("X-Api-Key", "secret-key")
	req.Header.Set("X-Route", "dev")
	x := newExchange(h, req.URL.String(), req, []byte(strings.Repeat("x", maxExchangeBody+10)))
	b, _ := json.Marshal(x)
	for _, secret := range []string{"secret-token", "secret-sig", "secret-key", "t0ken"} {
		if strings.Contains(string(b), secret) {
			t.Errorf("the exchange keeps %s: %s", secret, b)
		}
	}
	if x.Request["X-Route"][0] != "dev" || !x.Truncated || len(x.Body) != maxExchangeBody {
		t.Fatalf("exchange: %+v", x.Request)
	}
}

// TestCatalogIncompleteSubscriptions: a webhook the catalog hasn't read yet
// isn't missing, and a subscription it hasn't read yet gets the resync the
// others got once it has.
func TestCatalogIncompleteSubscriptions(t *testing.T) {
	g := newRig(t)
	sub := &subscription{Ref: "eventsubscription:default/dev", Owner: "group:default/dev", Webhook: webhookKind + ":default/later"}
	g.s.subs.Fetch = func(context.Context) ([]*subscription, bool, error) { return []*subscription{sub}, !g.incomplete, nil }
	it := item{ID: "1", At: g.now, Resync: resyncGap}
	g.incomplete = true
	if o := g.s.sendItem(context.Background(), sub.Ref, it); o.wait == 0 || o.reason != "" || o.done != "" {
		t.Errorf("not read yet: %+v", o)
	}
	e := newExporter(g.s, g.s.db)
	e.resyncAll(context.Background(), resyncGap)
	if !e.missed.Load() {
		t.Error("the subscriptions not read yet get no resync")
	}
	g.incomplete = false
	g.now = g.now.Add(time.Hour)
	if o := g.s.sendItem(context.Background(), sub.Ref, item{ID: "1", At: g.now, Resync: resyncGap}); o.reason != "WebhookMissing" {
		t.Errorf("read: %+v", o)
	}
}

// TestFinishing: a request under way outlives its sender's turn for a
// moment, and ends with its own.
func TestFinishing(t *testing.T) {
	ctx, stop := context.WithCancel(t.Context())
	under, end := finishing(ctx)
	stop()
	select {
	case <-under.Done():
		t.Error("cut off as its sender stops")
	case <-time.After(50 * time.Millisecond):
	}
	end()
	if under.Err() == nil {
		t.Error("goes on after its end")
	}
	if sendGrace >= 10*time.Second {
		t.Error("longer than core waits for a plugin to end, and than a lost lease has left")
	}
}

// TestHold: an event that can't be kept now is tried until it can; one whose
// turn ends meanwhile counts as missed.
func TestHold(t *testing.T) {
	e := &exporter{}
	n := 0
	err := e.hold(t.Context(), func() (bool, error) {
		if n++; n < 2 {
			return true, store.ErrUnavailable
		}
		return false, nil
	})
	if err != nil || n != 2 || e.missed.Load() {
		t.Errorf("%v after %d tries, missed %v", err, n, e.missed.Load())
	}
	ctx, stop := context.WithCancel(t.Context())
	err = e.hold(ctx, func() (bool, error) { stop(); return true, store.ErrUnavailable })
	if err == nil || !e.missed.Load() {
		t.Errorf("its turn ended: %v, missed %v", err, e.missed.Load())
	}
}
