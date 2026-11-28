package catalog

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/logs"
)

// hub is a fake event hub: its head, then one watch stream that sends
// what send gets.
func hub(t *testing.T) (*httptest.Server, chan string) {
	t.Helper()
	send := make(chan string, 10)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/_kigumi/events" || r.URL.Query().Get("types") != EntityChanged || r.Header.Get("Authorization") != "Bearer tok" {
			t.Errorf("%s %q", r.URL, r.Header.Get("Authorization"))
		}
		if r.URL.Query().Get("watch") == "" {
			fmt.Fprint(w, `{"items":[],"resourceVersion":"e.1"}`)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "event: ready\ndata: {\"resourceVersion\":\"e.1\"}\n\n")
		w.(http.Flusher).Flush()
		n := 1
		for {
			select {
			case <-r.Context().Done():
				return
			case data := <-send:
				n++
				fmt.Fprintf(w, "id: e.%d\ndata: {\"type\":%q,\"source\":\"catalog\",\"id\":\"x\",\"traceparent\":%q,\"data\":%s}\n\n", n, EntityChanged, hubTrace, data)
				w.(http.Flusher).Flush()
			}
		}
	}))
	t.Cleanup(srv.Close)
	return srv, send
}

// hubTrace is the trace of every change hub tells of.
const hubTrace = "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01"

type seen struct {
	mu sync.Mutex
	l  []string
}

func (s *seen) add(c Change) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.l = append(s.l, c.Change+" "+c.Ref())
}

func (s *seen) get() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return strings.Join(s.l, ",")
}

func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if cond() {
			return
		}
	}
	t.Fatalf("not %s in time", what)
}

// Handlers hear Relist once listed, then the changes of their kinds, as
// a Query names them; a cache that watches reads again at its next Load.
func TestWatcher(t *testing.T) {
	srv, send := hub(t)
	w := NewWatcher(srv.URL, "tok", WatcherOptions{Resync: -1})
	var webhooks, all seen
	w.On([]string{"Webhook"}, webhooks.add)
	traces := make(chan string, 10)
	w.On([]string{"Component"}, func(c Change) {
		if c.Change != Relist {
			traces <- logs.TraceParent(c.Context(context.Background()))
		}
	})
	w.On(nil, all.add)
	fetches := 0
	c := &Cache[int]{What: "things", TTL: time.Hour, Fetch: func(context.Context) (int, bool, error) { fetches++; return fetches, true, nil }}
	c.Watch(w, "policy.rbac.kigumi")
	c.Load(context.Background())

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { w.Run(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	eventually(t, "live", w.Live)
	if v, _ := c.Load(context.Background()); v != 2 {
		t.Errorf("not read again after the first list: %d", v)
	}

	send <- `{"kind":"webhook","kindName":"Webhook","namespace":"default","name":"ops","change":"updated"}`
	send <- `{"kind":"component","kindName":"Component","namespace":"default","name":"a","change":"created"}`
	send <- `{"kind":"policy.rbac.kigumi","kindName":"Policy","change":"many"}`
	send <- `"not a change"`
	eventually(t, "all heard", func() bool { return strings.Count(all.get(), ",") == 4 })
	if got := webhooks.get(); got != "relist ,updated webhook:default/ops,relist " {
		t.Errorf("webhook handler heard %q", got)
	}
	if got := all.get(); got != "relist ,updated webhook:default/ops,created component:default/a,many ,relist " {
		t.Errorf("all heard %q", got)
	}
	// A change carries the trace of the work that made it.
	if got := <-traces; got != hubTrace {
		t.Errorf("change in trace %q, want %q", got, hubTrace)
	}
	if v, _ := c.Load(context.Background()); v != 3 {
		t.Errorf("the policy cache did not read again: %d", v)
	}
	if v, _ := c.Load(context.Background()); v != 3 {
		t.Errorf("read again without a change: %d", v)
	}
}

func TestChangeOf(t *testing.T) {
	c := Change{Kind: "policy.rbac.kigumi", KindName: "Policy", Change: Updated}
	for k, want := range map[string]bool{"Policy": true, "policy": true, "policy.rbac.kigumi": true, "": true, "component": false} {
		if c.Of(k) != want {
			t.Errorf("Of(%q) = %v", k, !want)
		}
	}
	if !(Change{Change: Relist}).Of("component") {
		t.Error("Relist is not of every kind")
	}
}

func TestNilWatcher(t *testing.T) {
	var w *Watcher
	w.Run(context.Background())
	if w.Live() {
		t.Error("live")
	}
	(&Cache[int]{}).Watch(nil, "x")
}
