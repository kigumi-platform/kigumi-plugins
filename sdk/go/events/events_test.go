package events

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/logs"
)

// fakeCore takes publishes, answering each in turn with the status
// answers holds (202 once they run out), and keeps the subjects of the
// events it took.
type fakeCore struct {
	t       *testing.T
	mu      sync.Mutex
	answers []int
	batches [][]string
	took    chan struct{}
}

func newFakeCore(t *testing.T, answers ...int) (*fakeCore, *httptest.Server) {
	f := &fakeCore{t: t, answers: answers, took: make(chan struct{}, 100)}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || r.URL.Path != "/_kigumi/events" || r.Header.Get("Authorization") != "Bearer tok" {
			t.Errorf("%s %s %q", r.Method, r.URL.Path, r.Header.Get("Authorization"))
		}
		var in struct{ Events []Event }
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			t.Error(err)
		}
		f.mu.Lock()
		code := 202
		if len(f.answers) > 0 {
			code, f.answers = f.answers[0], f.answers[1:]
		}
		if code == 202 {
			var subs []string
			for _, e := range in.Events {
				subs = append(subs, e.Subject)
			}
			f.batches = append(f.batches, subs)
		}
		f.mu.Unlock()
		if code == 429 {
			w.Header().Set("Retry-After", "1")
		}
		w.WriteHeader(code)
		io.WriteString(w, `{}`)
		f.took <- struct{}{}
	}))
	t.Cleanup(srv.Close)
	return f, srv
}

func (f *fakeCore) wait(n int) {
	f.t.Helper()
	for range n {
		select {
		case <-f.took:
		case <-time.After(5 * time.Second):
			f.t.Fatal("core heard nothing in time")
		}
	}
}

func (f *fakeCore) taken() [][]string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([][]string(nil), f.batches...)
}

var quiet = slog.New(slog.NewTextHandler(io.Discard, nil))

func ev(s string) Event { return Event{Type: "p.thing.changed.v1", Subject: s} }

// Events go in order, in batches of at most 500, retried while core is
// away or busy, without losing or repeating any.
func TestPublishRetries(t *testing.T) {
	f, srv := newFakeCore(t, 503, 429)
	p := NewPublisher(srv.URL, "tok", WithLogger(quiet))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() { p.Run(ctx); close(done) }()
	var evs []Event
	for i := range 501 {
		evs = append(evs, ev(string(rune('a'+i%26))))
	}
	p.Publish(evs...)
	f.wait(4)
	got := f.taken()
	if len(got) != 2 || len(got[0]) != 500 || len(got[1]) != 1 || got[0][0] != "a" || got[1][0] != evs[500].Subject {
		t.Fatalf("batches %d", len(got))
	}
	cancel()
	<-done
}

// A batch core refuses as wrong is dropped, so it does not hold back the
// rest.
func TestPublishDropsRefused(t *testing.T) {
	f, srv := newFakeCore(t, 403)
	p := NewPublisher(srv.URL, "tok", WithLogger(quiet))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go p.Run(ctx)
	p.Publish(ev("bad"))
	f.wait(1)
	p.Publish(ev("good"))
	f.wait(1)
	if got := f.taken(); len(got) != 1 || got[0][0] != "good" {
		t.Errorf("%v", got)
	}
}

// Past its size the queue drops the oldest events, never blocking.
func TestPublishQueueBounded(t *testing.T) {
	f, srv := newFakeCore(t)
	p := NewPublisher(srv.URL, "tok", WithLogger(quiet), WithMaxQueue(2))
	p.Publish(ev("1"), ev("2"), ev("3"))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go p.Run(ctx)
	f.wait(1)
	if got := f.taken(); len(got) != 1 || len(got[0]) != 2 || got[0][0] != "2" || got[0][1] != "3" {
		t.Errorf("%v", got)
	}
}

// Once its context ends Run sends what is queued, for a moment.
func TestPublishFlushes(t *testing.T) {
	f, srv := newFakeCore(t)
	p := NewPublisher(srv.URL, "tok", WithLogger(quiet))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	p.Publish(ev("last"))
	p.Run(ctx)
	if got := f.taken(); len(got) != 1 || got[0][0] != "last" {
		t.Errorf("%v", got)
	}
}

func TestNilPublisher(t *testing.T) {
	var p *Publisher
	p.Publish(ev("x"))
}

// TestPublishContextTrace: an event published for a request carries the
// request's trace, unless it names its own, and a received one hands its
// trace on.
func TestPublishContextTrace(t *testing.T) {
	const tp = "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01"
	const own = "00-aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa-bbbbbbbbbbbbbbbb-01"
	got := make(chan []Event, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in struct{ Events []Event }
		json.NewDecoder(r.Body).Decode(&in)
		w.WriteHeader(202)
		got <- in.Events
	}))
	defer srv.Close()
	p := NewPublisher(srv.URL, "tok", WithLogger(quiet))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go p.Run(ctx)
	mine := ev("b")
	mine.TraceParent = own
	evs := []Event{ev("a"), mine}
	p.PublishContext(logs.WithTraceParent(context.Background(), tp), evs...)
	select {
	case sent := <-got:
		if len(sent) != 2 || sent[0].TraceParent != tp || sent[1].TraceParent != own {
			t.Errorf("sent %+v", sent)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("nothing sent")
	}
	if evs[0].TraceParent != "" {
		t.Error("the caller's events were changed")
	}
	if logs.TraceParent(Received{TraceParent: tp}.Context(context.Background())) != tp {
		t.Error("a received event does not hand its trace on")
	}
}

// Send answers once core took the events, or why not: refused, or worth
// trying again.
func TestSend(t *testing.T) {
	f, srv := newFakeCore(t, 503, 400)
	p := NewPublisher(srv.URL, "tok", WithLogger(quiet))
	ctx := context.Background()
	var refused *RefusedError
	if err := p.Send(ctx, ev("a")); err == nil || errors.As(err, &refused) {
		t.Fatalf("busy: %v", err)
	}
	if err := p.Send(ctx, ev("b")); !errors.As(err, &refused) || refused.Status != 400 {
		t.Fatalf("refused: %v", err)
	}
	if err := p.Send(ctx, ev("c")); err != nil {
		t.Fatal(err)
	}
	if got := f.taken(); len(got) != 1 || got[0][0] != "c" {
		t.Errorf("%v", got)
	}
	if err := p.Send(ctx, make([]Event, 501)...); err == nil {
		t.Error("501 events sent")
	}
}
