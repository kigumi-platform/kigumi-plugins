package events

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeHub is core's event hub for an Informer: it answers heads with head
// (or the statuses in headAnswers first) and each watch with the next of
// streams, holding the stream open once that returns true.
type fakeHub struct {
	t           *testing.T
	mu          sync.Mutex
	head        []string // answered in turn, the last for good
	headAnswers []int
	heads       []url.Values
	watches     []url.Values
	streams     []func(w http.ResponseWriter) (hold bool)
}

func newFakeHub(t *testing.T, head ...string) (*fakeHub, *httptest.Server) {
	f := &fakeHub{t: t, head: head}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.URL.Path != "/_kigumi/events" || r.Header.Get("Authorization") != "Bearer tok" {
			t.Errorf("%s %s %q", r.Method, r.URL.Path, r.Header.Get("Authorization"))
		}
		q := r.URL.Query()
		f.mu.Lock()
		if q.Get("watch") != "true" {
			f.heads = append(f.heads, q)
			code := 200
			if len(f.headAnswers) > 0 {
				code, f.headAnswers = f.headAnswers[0], f.headAnswers[1:]
			}
			head := f.head[0]
			if code == 200 && len(f.head) > 1 {
				f.head = f.head[1:]
			}
			f.mu.Unlock()
			if code != 200 {
				http.Error(w, `{"error":"forbidden"}`, code)
				return
			}
			fmt.Fprintf(w, `{"items":[],"resourceVersion":%q}`, head)
			return
		}
		f.watches = append(f.watches, q)
		var stream func(http.ResponseWriter) bool
		if len(f.streams) > 0 {
			stream, f.streams = f.streams[0], f.streams[1:]
		}
		f.mu.Unlock()
		if stream == nil || stream(w) {
			if stream == nil {
				w.Header().Set("Content-Type", "text/event-stream")
				w.WriteHeader(200)
			}
			w.(http.Flusher).Flush()
			<-r.Context().Done()
		}
	}))
	t.Cleanup(srv.Close)
	return f, srv
}

func (f *fakeHub) addStreams(s ...func(http.ResponseWriter) bool) {
	f.mu.Lock()
	f.streams = append(f.streams, s...)
	f.mu.Unlock()
}

func (f *fakeHub) watched() []url.Values {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]url.Values(nil), f.watches...)
}

func (f *fakeHub) headCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.heads)
}

// sse is a stream that writes body and then holds or ends.
func sse(body string, hold bool) func(http.ResponseWriter) bool {
	return func(w http.ResponseWriter) bool {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(200)
		fmt.Fprint(w, body)
		return hold
	}
}

// gone is a watch core answers 410.
func gone(w http.ResponseWriter) bool {
	http.Error(w, `{"error":"gone"}`, http.StatusGone)
	return false
}

func ready(rv string) string {
	return "retry: 3000\nevent: ready\ndata: {\"resourceVersion\":\"" + rv + "\",\"relist\":false}\n\n"
}

func message(rv, subject string) string {
	return "id: " + rv + "\ndata: {\"specversion\":\"1.0\",\"id\":\"x" + rv + "\",\"source\":\"p\",\"type\":\"p.thing.changed.v1\",\"time\":\"2026-11-22T10:00:00Z\",\"subject\":\"" + subject + "\",\"resourceversion\":\"" + rv + "\"}\n\n"
}

func bookmark(rv string) string {
	return "id: " + rv + "\nevent: bookmark\ndata: {\"resourceVersion\":\"" + rv + "\"}\n\n"
}

func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("never: %s", what)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

// recorder keeps what an Informer calls.
type recorder struct {
	mu       sync.Mutex
	lists    int
	listErrs []error // answered by the first lists, in turn
	listRVs  []string
	subjects []string
}

// errPanic in listErrs makes that list panic.
var errPanic = errors.New("panic")

func (r *recorder) list(context.Context) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.lists++
	if len(r.listErrs) > 0 {
		err := r.listErrs[0]
		r.listErrs = r.listErrs[1:]
		if err == errPanic {
			panic("list blew up")
		}
		return err
	}
	return nil
}

func (r *recorder) onEvent(e Received) {
	r.mu.Lock()
	r.subjects = append(r.subjects, e.Subject)
	r.mu.Unlock()
}

func (r *recorder) listCount() int { r.mu.Lock(); defer r.mu.Unlock(); return r.lists }

func (r *recorder) heard() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.subjects...)
}

func startInformer(t *testing.T, srv *httptest.Server, rec *recorder, opts InformerOptions) *Informer {
	t.Helper()
	opts.List, opts.OnEvent = rec.list, rec.onEvent
	if opts.Log == nil {
		opts.Log = quiet
	}
	if opts.Resync == 0 {
		opts.Resync = -1
	}
	inf := NewInformer(srv.URL, "tok", opts)
	inf.retryMin, inf.retryMax, inf.stableFor = 5*time.Millisecond, 20*time.Millisecond, time.Hour
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { inf.Run(ctx); close(done) }()
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Error("Run did not return after its context ended")
		}
	})
	return inf
}

// The Informer takes the head with its filters, lists, then watches from
// the head, hearing events and moving on with bookmarks; a stream that
// ends is watched again from the last version, and a version gone (410)
// means the head and a list again, then a watch from the new head.
func TestInformerListsThenWatches(t *testing.T) {
	f, srv := newFakeHub(t, "e.5", "e.20")
	f.addStreams(
		sse(ready("e.5")+message("e.6", "thing:a")+": a comment\n\n"+bookmark("e.9"), false),
		gone,
	)
	rec := &recorder{}
	inf := startInformer(t, srv, rec, InformerOptions{Types: []string{"p.*", "q.thing.v1"}, Subject: "thing:a"})
	eventually(t, "a third watch", func() bool { return len(f.watched()) >= 3 })
	eventually(t, "live", inf.Live)
	w := f.watched()
	for n, want := range []string{"e.5", "e.9", "e.20"} {
		if got := w[n].Get("resourceVersion"); got != want {
			t.Errorf("watch %d from %q, want %q", n, got, want)
		}
	}
	if n := rec.listCount(); n != 2 {
		t.Errorf("listed %d times, want 2", n)
	}
	if n := f.headCount(); n != 2 {
		t.Errorf("asked for the head %d times, want 2", n)
	}
	f.mu.Lock()
	for _, q := range append(w, f.heads...) {
		if q.Get("types") != "p.*,q.thing.v1" || q.Get("subject") != "thing:a" {
			t.Errorf("filters %v", q)
		}
	}
	if f.heads[0].Get("limit") != "0" {
		t.Errorf("head %v", f.heads[0])
	}
	f.mu.Unlock()
	if got := rec.heard(); len(got) != 1 || got[0] != "thing:a" {
		t.Errorf("heard %v", got)
	}
	if !inf.HasSynced() || inf.ResourceVersion() != "e.20" {
		t.Errorf("synced %v at %q", inf.HasSynced(), inf.ResourceVersion())
	}
}

// A bookmark moves the version on while the stream stays open.
func TestInformerBookmark(t *testing.T) {
	f, srv := newFakeHub(t, "e.1")
	f.addStreams(sse(ready("e.1")+message("e.2", "a")+bookmark("e.7"), true))
	rec := &recorder{}
	inf := startInformer(t, srv, rec, InformerOptions{})
	eventually(t, "the bookmark", func() bool { return inf.ResourceVersion() == "e.7" })
	if !inf.Live() || len(f.watched()) != 1 {
		t.Errorf("live %v, watches %d", inf.Live(), len(f.watched()))
	}
	if q := f.watched()[0]; q.Has("types") || q.Has("subject") {
		t.Errorf("filters without options: %v", q)
	}
}

// An Informer given a version starts watching there, without the head or
// a list, asking for every exportable event; OnVersion hears each version
// once the event up to it was handled, and bookmarks; a version gone
// lists as after any gap.
func TestInformerResumes(t *testing.T) {
	f, srv := newFakeHub(t, "e.30")
	f.addStreams(sse(ready("e.5")+message("e.6", "a")+bookmark("e.9"), false), gone)
	rec := &recorder{}
	var mu sync.Mutex
	var versions []string
	var heardAt []int // how many events OnEvent had when each version came
	inf := startInformer(t, srv, rec, InformerOptions{ResourceVersion: "e.5", Exportable: true, OnVersion: func(v string) {
		mu.Lock()
		versions, heardAt = append(versions, v), append(heardAt, len(rec.heard()))
		mu.Unlock()
	}})
	eventually(t, "a third watch", func() bool { return len(f.watched()) >= 3 })
	w := f.watched()
	if w[0].Get("resourceVersion") != "e.5" || w[0].Get("exportable") != "true" || w[2].Get("resourceVersion") != "e.30" {
		t.Errorf("watches %v", w)
	}
	if n := rec.listCount(); n != 1 {
		t.Errorf("listed %d times: only after the gap", n)
	}
	mu.Lock()
	defer mu.Unlock()
	if want := []string{"e.6", "e.9", "e.30"}; !slices.Equal(versions, want) || heardAt[0] != 1 {
		t.Errorf("versions %v (events heard %v), want %v", versions, heardAt, want)
	}
	_ = inf
}

// A ready saying relist lists again, as a 410 does.
func TestInformerReadyRelist(t *testing.T) {
	f, srv := newFakeHub(t, "e.1", "e.4")
	f.addStreams(sse("event: ready\ndata: {\"resourceVersion\":\"e.3\",\"relist\":true}\n\n", false))
	rec := &recorder{}
	startInformer(t, srv, rec, InformerOptions{})
	eventually(t, "a second watch", func() bool { return len(f.watched()) >= 2 })
	if n := rec.listCount(); n != 2 {
		t.Errorf("listed %d times", n)
	}
	if got := f.watched()[1].Get("resourceVersion"); got != "e.4" {
		t.Errorf("watched from %q", got)
	}
}

// The resync lists again every so often without dropping the watch.
func TestInformerResync(t *testing.T) {
	f, srv := newFakeHub(t, "e.1")
	rec := &recorder{}
	startInformer(t, srv, rec, InformerOptions{Resync: 20 * time.Millisecond})
	eventually(t, "three lists", func() bool { return rec.listCount() >= 3 })
	if n := len(f.watched()); n != 1 {
		t.Errorf("%d watches, want the one", n)
	}
}

// A failed or panicking List is tried again; HasSynced waits for one to
// succeed, and nothing is watched before it.
func TestInformerListRetried(t *testing.T) {
	f, srv := newFakeHub(t, "e.1")
	rec := &recorder{listErrs: []error{errors.New("owner away"), errPanic}}
	rec.mu.Lock() // holds the first list until checked
	inf := startInformer(t, srv, rec, InformerOptions{})
	time.Sleep(20 * time.Millisecond)
	if inf.HasSynced() || len(f.watched()) != 0 {
		t.Error("synced or watching before a list")
	}
	rec.mu.Unlock()
	eventually(t, "synced", inf.HasSynced)
	if n := rec.listCount(); n != 3 {
		t.Errorf("listed %d times, want 3", n)
	}
	eventually(t, "a watch", func() bool { return len(f.watched()) == 1 })
}

// A malformed message or a panicking OnEvent is skipped and logged; long
// lines are read whole.
func TestInformerMalformed(t *testing.T) {
	f, srv := newFakeHub(t, "e.1")
	long := strings.Repeat("x", 300<<10)
	f.addStreams(sse(ready("e.1")+
		"id: e.2\ndata: {not json\n\n"+
		"nonsense without a colon\n\n"+
		"event: bookmark\ndata: nope\n\n"+
		message("e.3", "boom")+
		message("e.4", long)+
		message("e.5", "after"), true))
	rec := &recorder{}
	inf := NewInformer(srv.URL, "tok", InformerOptions{Log: quiet, Resync: -1, OnEvent: func(e Received) {
		if e.Subject == "boom" {
			panic("consumer blew up")
		}
		rec.onEvent(e)
	}})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go inf.Run(ctx)
	eventually(t, "the last event", func() bool { return inf.ResourceVersion() == "e.5" })
	got := rec.heard()
	if len(got) != 2 || got[0] != long || got[1] != "after" {
		t.Errorf("heard %d events", len(got))
	}
}

// lockedBuffer is a log both Run and the test touch.
type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string { l.mu.Lock(); defer l.mu.Unlock(); return l.b.String() }

// 401 and 403 (the plugin not registered yet, a manifest without the
// subscription) are tried again; a 403 streak is logged as an error once.
func TestInformerForbiddenRetried(t *testing.T) {
	f, srv := newFakeHub(t, "e.1")
	f.headAnswers = []int{403, 403, 403, 401}
	var log lockedBuffer
	rec := &recorder{}
	inf := startInformer(t, srv, rec, InformerOptions{Log: slog.New(slog.NewTextHandler(&log, &slog.HandlerOptions{Level: slog.LevelDebug}))})
	eventually(t, "synced", inf.HasSynced)
	if n := f.headCount(); n != 5 {
		t.Errorf("asked for the head %d times, want 5", n)
	}
	if n := strings.Count(log.String(), "level=ERROR"); n != 1 {
		t.Errorf("%d errors logged, want 1:\n%s", n, log.String())
	}
	if n := strings.Count(log.String(), "level=WARN"); n != 1 {
		t.Errorf("%d warnings logged, want 1 (the 401)", n)
	}
}

// While core starts, a 503 or no answer is logged at debug, for a while;
// later, a warning.
func TestInformerQuietWhileCoreStarts(t *testing.T) {
	for _, c := range []struct {
		quiet time.Duration
		warns int
	}{{time.Hour, 0}, {0, 2}} {
		f, srv := newFakeHub(t, "e.1")
		f.headAnswers = []int{503, 503}
		var log lockedBuffer
		rec := &recorder{}
		inf := NewInformer(srv.URL, "tok", InformerOptions{List: rec.list, OnEvent: rec.onEvent, Resync: -1,
			Log: slog.New(slog.NewTextHandler(&log, &slog.HandlerOptions{Level: slog.LevelDebug}))})
		inf.retryMin, inf.retryMax, inf.quiet = 5*time.Millisecond, 20*time.Millisecond, c.quiet
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() { inf.Run(ctx); close(done) }()
		eventually(t, "synced", inf.HasSynced)
		cancel()
		<-done
		if n := strings.Count(log.String(), "level=WARN"); n != c.warns {
			t.Errorf("quiet %v: %d warnings, want %d:\n%s", c.quiet, n, c.warns, log.String())
		}
	}
}
