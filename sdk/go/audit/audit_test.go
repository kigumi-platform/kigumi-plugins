package audit

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/identity"
)

// fakeCore takes audit events, answering each call in turn with the status
// answers holds (200 once they run out), and keeps what it recorded.
type fakeCore struct {
	mu       sync.Mutex
	answers  []int
	recorded []sent
	calls    int
	took     chan struct{}
}

func newFakeCore(t *testing.T, answers ...int) (*fakeCore, *httptest.Server) {
	f := &fakeCore{answers: answers, took: make(chan struct{}, 100)}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || r.URL.Path != "/_kigumi/audit" || r.Header.Get("Authorization") != "Bearer tok" {
			t.Errorf("%s %s %q", r.Method, r.URL.Path, r.Header.Get("Authorization"))
		}
		var in struct{ Events []sent }
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			t.Error(err)
		}
		if len(in.Events) == 0 || len(in.Events) > maxBatch {
			t.Errorf("a batch of %d", len(in.Events))
		}
		f.mu.Lock()
		f.calls++
		code := 200
		if len(f.answers) > 0 {
			code, f.answers = f.answers[0], f.answers[1:]
		}
		if code == 200 {
			f.recorded = append(f.recorded, in.Events...)
		}
		f.mu.Unlock()
		w.WriteHeader(code)
		switch code {
		case 200:
			io.WriteString(w, `{"recorded":1}`)
		default:
			io.WriteString(w, `{"error":{"code":"audit_type_not_declared","message":"no"}}`)
		}
		f.took <- struct{}{}
	}))
	t.Cleanup(srv.Close)
	return f, srv
}

func (f *fakeCore) types() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, e := range f.recorded {
		out = append(out, e.Type)
	}
	return out
}

func quiet() *slog.Logger { return slog.New(slog.DiscardHandler) }

// Record sends the request's identity and id with the events, waits for
// core, and says ErrUnavailable when the trail cannot take them, an *Error
// when core refuses them as wrong.
func TestRecord(t *testing.T) {
	f, srv := newFakeCore(t, 503, 403)
	r := New(srv.URL, "tok", WithLogger(quiet()))
	req := httptest.NewRequest("POST", "/x", nil)
	req.Header.Set(identity.Header, "signed-for-me")
	req.Header.Set("X-Request-Id", "r-1")
	ev := Event{Type: "app.thing.make", Outcome: Success, Resource: &Resource{Type: "thing", ID: "t1"}}
	ctx := context.Background()

	if err := r.Record(ctx, req, ev); !errors.Is(err, ErrUnavailable) {
		t.Errorf("503: %v", err)
	}
	var refused *Error
	if err := r.Record(ctx, req, ev); !errors.As(err, &refused) || refused.Status != 403 || refused.Code != "audit_type_not_declared" {
		t.Errorf("403: %v", err)
	}
	if err := r.Record(ctx, req, ev); err != nil {
		t.Fatal(err)
	}
	if err := r.Record(ctx, nil, ev); err != nil { // the plugin's own
		t.Fatal(err)
	}
	if len(f.recorded) != 2 {
		t.Fatalf("recorded %+v", f.recorded)
	}
	if e := f.recorded[0]; e.Identity != "signed-for-me" || e.RequestID != "r-1" || e.Resource.ID != "t1" {
		t.Errorf("from the request: %+v", e)
	}
	if e := f.recorded[1]; e.Identity != "" || e.RequestID != "" {
		t.Errorf("the plugin's own: %+v", e)
	}
	if err := (*Recorder)(nil).Record(ctx, req, ev); err != nil {
		t.Errorf("a nil Recorder: %v", err)
	}
	srv.Close()
	if err := r.Record(ctx, req, ev); !errors.Is(err, ErrUnavailable) {
		t.Errorf("core away: %v", err)
	}
}

// Record sends more than a batch in turn.
func TestRecordBatches(t *testing.T) {
	f, srv := newFakeCore(t)
	r := New(srv.URL, "tok")
	evs := make([]Event, 250)
	for i := range evs {
		evs[i] = Event{Type: "app.thing.make", Outcome: Success}
	}
	if err := r.Record(context.Background(), nil, evs...); err != nil {
		t.Fatal(err)
	}
	if f.calls != 3 || len(f.recorded) != 250 {
		t.Errorf("%d calls, %d recorded", f.calls, len(f.recorded))
	}
}

// Report queues; Run sends in order, retrying while the trail is
// unavailable, and drops what core refuses as wrong.
func TestReportRun(t *testing.T) {
	f, srv := newFakeCore(t, 503, 200, 403)
	r := New(srv.URL, "tok", WithLogger(quiet()))
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { r.Run(ctx); close(done) }()

	r.Report(ctx, nil, Event{Type: "a.b.one", Outcome: Success}, Event{Type: "a.b.two", Outcome: Success})
	<-f.took // 503
	<-f.took // 200
	r.Report(ctx, nil, Event{Type: "a.b.bad", Outcome: Success})
	<-f.took // 403: dropped
	r.Report(ctx, nil, Event{Type: "a.b.three", Outcome: Success})
	<-f.took
	deadline := time.Now().Add(5 * time.Second)
	for r.pending() > 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	<-done
	if got := f.types(); !slices.Equal(got, []string{"a.b.one", "a.b.two", "a.b.three"}) {
		t.Errorf("recorded %v", got)
	}
}

// Past its size the queue drops the oldest.
func TestReportQueueBound(t *testing.T) {
	r := New("http://127.0.0.1:1", "tok", WithMaxQueue(2), WithLogger(quiet()))
	for _, typ := range []string{"a.b.one", "a.b.two", "a.b.three"} {
		r.Report(context.Background(), nil, Event{Type: typ, Outcome: Success})
	}
	if r.pending() != 2 || r.queue[0].ev.Type != "a.b.two" || r.dropped != 1 {
		t.Errorf("queue %+v, dropped %d", r.queue, r.dropped)
	}
}

// An event naming its actor goes without the request's identity, but with
// its id.
func TestRecordActor(t *testing.T) {
	f, srv := newFakeCore(t)
	r := New(srv.URL, "tok")
	req := httptest.NewRequest("POST", "/x", nil)
	req.Header.Set(identity.Header, "signed-for-me")
	req.Header.Set("X-Request-Id", "r-1")
	ev := Event{Type: "token-exchange.token.exchange", Outcome: Success,
		Actor: &Actor{Type: "serviceaccount", Sub: "serviceaccount:default/a", Federation: &Federation{Issuer: "https://ci", Subject: "repo"}}}
	if err := r.Record(context.Background(), req, ev); err != nil {
		t.Fatal(err)
	}
	if e := f.recorded[0]; e.Identity != "" || e.RequestID != "r-1" || e.Actor.Federation.Issuer != "https://ci" {
		t.Errorf("%+v", e)
	}
}

// Flush sends the queue, or says why it cannot.
func TestFlush(t *testing.T) {
	f, srv := newFakeCore(t, 503)
	r := New(srv.URL, "tok", WithLogger(quiet()))
	r.Report(context.Background(), nil, Event{Type: "a.b.one", Outcome: Success}, Event{Type: "a.b.two", Outcome: Success})
	if err := r.Flush(context.Background()); err == nil || r.pending() != 2 {
		t.Fatalf("503: %v, %d queued", err, r.pending())
	}
	if err := r.Flush(context.Background()); err != nil || r.pending() != 0 || !slices.Equal(f.types(), []string{"a.b.one", "a.b.two"}) {
		t.Errorf("%v, %d queued, %v", err, r.pending(), f.types())
	}
}
