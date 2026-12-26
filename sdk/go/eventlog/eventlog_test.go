package eventlog

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/events"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/store"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/store/storetest"
)

// testLog opens the event log of e as at *now.
func testLog(t *testing.T, e *storetest.Env, now *time.Time) *Log {
	t.Helper()
	db, err := store.Open(context.Background(), e.Opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return New(db, 24*time.Hour, func() time.Time { return *now })
}

func (l *Log) held(t *testing.T) []Event {
	t.Helper()
	evs, err := l.read(t.Context(), 0, 1000)
	if err != nil {
		t.Fatal(err)
	}
	return evs
}

func add(t *testing.T, l *Log, now time.Time, ids ...string) {
	t.Helper()
	for _, id := range ids {
		if _, err := l.Append(t.Context(), []Event{{ID: id, Key: id, By: "a", Time: now, Data: json.RawMessage(`{}`)}}, Limits{}); err != nil {
			t.Fatal(err)
		}
	}
}

func all(evs []Event) ([]bool, error) {
	ok := make([]bool, len(evs))
	for i := range ok {
		ok[i] = true
	}
	return ok, nil
}

func ids(evs []Event) string {
	var out []string
	for _, e := range evs {
		out = append(out, e.ID)
	}
	return strings.Join(out, ",")
}

// What is dropped stays gone after a restart, and numbers aren't given
// twice, so a reader's old cursor is told so rather than skipping events.
func TestGoneAfterRestart(t *testing.T) { storetest.Run(t, Migrations, testGoneAfterRestart) }

func testGoneAfterRestart(t *testing.T, e *storetest.Env) {
	now := time.Now().UTC()
	l := testLog(t, e, &now)
	add(t, l, now, "a", "b")
	now = now.Add(20 * time.Hour)
	add(t, l, now, "c")
	if err := l.markPublished(t.Context(), 3); err != nil {
		t.Fatal(err)
	}
	for _, after := range []time.Duration{10 * time.Hour, 48 * time.Hour} { // c is kept, then nothing is
		now = now.Add(after)
		if _, _, err := l.List(t.Context(), "1", 10, all); !errors.Is(err, ErrGone) {
			t.Errorf("after %s, a cursor before what is gone: %v", after, err)
		}
		if _, next, err := l.List(t.Context(), "3", 10, all); err != nil || next != "3" {
			t.Errorf("after %s, a reader that has all: %s %v", after, next, err)
		}
	}
	add(t, l, now, "d")
	if evs, next, err := l.List(t.Context(), "3", 10, all); err != nil || ids(evs) != "d" || next != "4" {
		t.Errorf("after an empty log: %s %s %v", ids(evs), next, err)
	}
}

// A sender's events, and all together, have a limit; one's doesn't take
// another's room.
func TestRoom(t *testing.T) { storetest.Run(t, Migrations, testRoom) }

func testRoom(t *testing.T, e *storetest.Env) {
	now := time.Now().UTC()
	l := testLog(t, e, &now)
	const max = 80 << 10
	seq := 0
	send := func(by string, n int) error {
		var err error
		for i := 0; i < n && err == nil; i++ {
			seq++
			_, err = l.Append(t.Context(), []Event{{ID: "x", Key: fmt.Sprint(by, seq), By: by, Time: now, Data: json.RawMessage(`"` + strings.Repeat("x", 9<<10) + `"`)}}, Limits{Bytes: max, Each: max / 4})
		}
		return err
	}
	if err := send("a", 3); !errors.Is(err, ErrSenderFull) {
		t.Errorf("a: %v", err)
	}
	for _, by := range []string{"b", "c", "d"} {
		if err := send(by, 2); err != nil {
			t.Errorf("%s: %v", by, err)
		}
	}
	if err := send("e", 1); !errors.Is(err, ErrFull) {
		t.Errorf("e: %v", err)
	}
	// A day later there is room again.
	st, _ := l.state(t.Context())
	if err := l.markPublished(t.Context(), uint64(st.seq)); err != nil {
		t.Fatal(err)
	}
	now = now.Add(25 * time.Hour)
	if err := send("a", 1); err != nil || l.Bytes() > 20<<10 || len(l.held(t)) != 1 {
		t.Errorf("a day later: %v, %d bytes, %d events", err, l.Bytes(), len(l.held(t)))
	}
}

// A page ends at about its size, and looks at so many events, whoever's.
func TestPages(t *testing.T) { storetest.Run(t, Migrations, testPages) }

func testPages(t *testing.T, e *storetest.Env) {
	now := time.Now().UTC()
	l := testLog(t, e, &now)
	big := json.RawMessage(`"` + strings.Repeat("x", 15<<10) + `"`)
	var evs []Event
	for i := range 200 {
		evs = append(evs, Event{ID: fmt.Sprint(i), Key: fmt.Sprint(i), Time: now, Data: big})
	}
	if _, err := l.Append(t.Context(), evs, Limits{}); err != nil {
		t.Fatal(err)
	}
	got, cursor, asked := 0, "", 0
	for {
		page, next, err := l.List(t.Context(), cursor, 500, func(evs []Event) ([]bool, error) { asked++; return all(evs) })
		if err != nil {
			t.Fatal(err)
		}
		var bytes int
		for _, e := range page {
			bytes += len(e.Data)
		}
		if bytes > scanBytes {
			t.Fatalf("a page of %d bytes", bytes)
		}
		if got += len(page); next == cursor {
			break
		}
		cursor = next
	}
	if got != 200 {
		t.Errorf("read %d of 200", got)
	}
	// Nothing for the caller: checked in chunks, whatever the limit.
	asked = 0
	page, next, err := l.List(t.Context(), "", 1, func(evs []Event) ([]bool, error) { asked++; return make([]bool, len(evs)), nil })
	if err != nil || len(page) != 0 || next != "200" || asked != 2 {
		t.Errorf("%d events, cursor %s, asked %d times, %v", len(page), next, asked, err)
	}
}

// Room for trusted senders is made by dropping the oldest events early,
// never one core hasn't taken.
func TestDropOldest(t *testing.T) { storetest.Run(t, Migrations, testDropOldest) }

func testDropOldest(t *testing.T, e *storetest.Env) {
	now := time.Now().UTC()
	l := testLog(t, e, &now)
	max := Limits{Bytes: 3 * (overhead + 2), DropOldest: true}
	send := func(id string) error {
		_, err := l.Append(t.Context(), []Event{{ID: id, Key: id, Origin: "o", Time: now, Data: json.RawMessage(`{}`)}}, max)
		return err
	}
	for _, id := range []string{"a", "b", "c"} {
		if err := send(id); err != nil {
			t.Fatal(err)
		}
	}
	if err := send("d"); !errors.Is(err, ErrFull) {
		t.Fatalf("dropped one that isn't published: %v", err)
	}
	l.markPublished(t.Context(), 2)
	if err := send("d"); err != nil {
		t.Fatal(err)
	}
	a, _ := l.HasKey(t.Context(), "a")
	b, _ := l.HasKey(t.Context(), "b")
	if o, err := l.HasOrigin(t.Context(), "o"); a || !b || !o || err != nil {
		t.Errorf("a %v, b %v, origin %v, %v", a, b, o, err)
	}
	if _, _, err := l.List(t.Context(), "0", 10, nil); !errors.Is(err, ErrGone) {
		t.Errorf("a reader that far behind: %v", err)
	}
}

// What core hasn't taken is published after a restart, in order, large
// data shortened and one wrong event left out.
func TestPublish(t *testing.T) { storetest.Run(t, Migrations, testPublish) }

func testPublish(t *testing.T, e *storetest.Env) {
	var mu sync.Mutex
	var got []string
	down := true
	core := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if down {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		b, _ := io.ReadAll(r.Body)
		var in struct {
			Events []struct {
				ID   string          `json:"id"`
				Data json.RawMessage `json:"data"`
			} `json:"events"`
		}
		json.Unmarshal(b, &in)
		for _, e := range in.Events {
			if e.ID == "bad" || len(e.Data) > MaxData {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
		}
		for _, e := range in.Events {
			got = append(got, e.ID)
		}
		w.WriteHeader(http.StatusAccepted)
	}))
	defer core.Close()
	now := time.Now().UTC()
	l := testLog(t, e, &now)
	run := func() (skipped []string) {
		ctx, cancel := context.WithCancel(context.Background())
		ended := make(chan struct{})
		var smu sync.Mutex
		go func() {
			defer close(ended)
			l.Publish(ctx, events.NewPublisher(core.URL, "t"), PublishOptions{
				State: func(waits error) {
					if (waits != nil) != down {
						t.Errorf("waits: %v", waits)
					}
					cancel()
				},
				Skipped: func(e Event) { smu.Lock(); skipped = append(skipped, e.ID); smu.Unlock() },
				Shorten: func(Event) json.RawMessage { return json.RawMessage(`{}`) },
			})
		}()
		select {
		case <-ended:
		case <-time.After(10 * time.Second):
			t.Fatal("never published")
		}
		return skipped
	}
	add(t, l, now, "a", "bad", "b")
	if _, err := l.Append(t.Context(), []Event{{ID: "large", Time: now, Data: json.RawMessage(`"` + strings.Repeat("x", MaxData) + `"`)}}, Limits{}); err != nil {
		t.Fatal(err)
	}
	run() // core away; then the plugin stops
	down = false
	skipped := run()
	if strings.Join(got, ",") != "a,b,large" || strings.Join(skipped, ",") != "bad" {
		t.Errorf("published %v, skipped %v", got, skipped)
	}
	got = nil
	run()
	if len(got) != 0 {
		t.Errorf("published again: %v", got)
	}
}

// Events core hasn't taken outlive the day the log keeps, as when the
// plugin was stopped for longer with some still to publish.
func TestUnpublishedKept(t *testing.T) {
	storetest.Run(t, Migrations, func(t *testing.T, e *storetest.Env) {
		now := time.Now()
		l := testLog(t, e, &now)
		add(t, l, now, "a", "b")
		if err := l.markPublished(t.Context(), 1); err != nil {
			t.Fatal(err)
		}
		now = now.Add(3 * 24 * time.Hour)
		if _, err := l.Append(t.Context(), nil, Limits{}); err != nil {
			t.Fatal(err)
		}
		if evs, err := l.unpublished(t.Context(), 10, 1<<20); err != nil || ids(l.held(t)) != "b" || ids(evs) != "b" {
			t.Fatalf("kept %s, to publish %s, %v", ids(l.held(t)), ids(evs), err)
		}
		if err := l.markPublished(t.Context(), 2); err != nil {
			t.Fatal(err)
		}
		if _, err := l.Append(t.Context(), nil, Limits{}); err != nil {
			t.Fatal(err)
		}
		if evs := l.held(t); len(evs) != 0 {
			t.Errorf("published and old, still kept: %s", ids(evs))
		}
	})
}

// Writers on several replicas give each event one number, take one sent to
// two of them once, and a reader that follows misses none.
func TestReplicas(t *testing.T) {
	storetest.Run(t, Migrations, func(t *testing.T, e *storetest.Env) {
		now := time.Now().UTC()
		logs := []*Log{testLog(t, e, &now)}
		if e.Engine == store.Postgres {
			logs = append(logs, testLog(t, e, &now), testLog(t, e, &now))
		} else {
			logs = append(logs, logs[0], logs[0])
		}
		const each = 40
		var wg sync.WaitGroup
		var took atomic.Int32
		for _, l := range logs {
			wg.Go(func() {
				for i := range each {
					ok, err := l.Append(t.Context(), []Event{{ID: "x", Key: fmt.Sprint("same", i), By: "a", Time: now, Data: json.RawMessage(`{}`)}, {ID: "y", Time: now, Data: json.RawMessage(`{}`)}}, Limits{})
					if err != nil {
						t.Error(err)
						return
					}
					if ok[0] {
						took.Add(1)
					}
				}
			})
		}
		written := make(chan struct{})
		go func() { wg.Wait(); close(written) }()
		cursor, last, n := "", uint64(0), 0
		for end := false; ; {
			evs, next, err := logs[0].List(t.Context(), cursor, 7, nil)
			if err != nil {
				t.Fatal(err)
			}
			for _, e := range evs {
				if e.Seq != last+1 {
					t.Fatalf("%d after %d", e.Seq, last)
				}
				last, n = e.Seq, n+1
			}
			if next == cursor && end {
				break
			}
			cursor = next
			select {
			case <-written:
				end = true
			default:
			}
		}
		if took.Load() != each || n != 4*each {
			t.Errorf("%d of the same taken, %d read, want %d and %d", took.Load(), n, each, 4*each)
		}
	})
}

// Text PostgreSQL refuses is kept without it, not failed for ever.
func TestOddText(t *testing.T) {
	storetest.Run(t, Migrations, func(t *testing.T, e *storetest.Env) {
		now := time.Now()
		l := testLog(t, e, &now)
		if _, err := l.Append(t.Context(), []Event{{ID: "a", Key: "k\x00\xff", Subject: "s\x00", Time: now, Data: json.RawMessage("{\"a\":\"\xff\"}")}}, Limits{}); err != nil {
			t.Fatal(err)
		}
		if ok, err := l.HasKey(t.Context(), "k\x00\xff"); !ok || err != nil {
			t.Errorf("its key: %v %v", ok, err)
		}
	})
}
