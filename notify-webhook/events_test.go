package main

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"
)

// TestQueue checks that a subscription's queue keeps its items in order
// across a restart, takes finished ones off, and on overflow drops the
// oldest events behind one resync.
func TestQueue(t *testing.T) {
	dir := t.TempDir()
	ref := subscriptionKind + ":default/dev"
	q, err := openQueue(dir, ref)
	if err != nil {
		t.Fatal(err)
	}
	at := time.Unix(1700000000, 0).UTC()
	for _, id := range []string{"a", "b", "c"} {
		if _, err := q.add(item{ID: id, At: at, Event: json.RawMessage(`{}`)}, 100); err != nil {
			t.Fatal(err)
		}
	}
	first, _ := q.head()
	if err := q.finish(first.Seq); err != nil {
		t.Fatal(err)
	}
	q.close(false)

	if got := keptQueues(dir); got[ref] == "" {
		t.Fatalf("kept queues: %v", got)
	}
	q, err = openQueue(dir, ref)
	if err != nil {
		t.Fatal(err)
	}
	if n, oldest := q.depth(); n != 2 || !oldest.Equal(at) {
		t.Fatalf("after reopening: %d items, oldest %v", n, oldest)
	}
	if it, _ := q.head(); it.ID != "b" {
		t.Fatalf("head after reopening: %q", it.ID)
	}

	// Two resyncs in a row are one.
	q.add(item{ID: "r1", Resync: resyncGap}, 100)
	q.add(item{ID: "r2", Resync: resyncGap}, 100)
	if n, _ := q.depth(); n != 3 {
		t.Fatalf("resyncs coalesce: %d items", n)
	}

	// Overflow: the oldest go, a resync comes first.
	q.clear()
	for i := range 105 {
		if _, err := q.add(item{ID: string(rune('A' + i%26)), At: at, Event: json.RawMessage(`{}`)}, 100); err != nil {
			t.Fatal(err)
		}
	}
	n, _ := q.depth()
	head, _ := q.head()
	if n != 100 || head.Resync != "overflow" {
		t.Fatalf("overflow: %d items, head %+v", n, head)
	}
	q.close(true)
	if len(keptQueues(dir)) != 0 {
		t.Fatal("a removed queue is still kept")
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
	e := newExporter(g.s, t.TempDir())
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
