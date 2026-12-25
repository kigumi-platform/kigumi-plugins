package eventlog

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/events"
)

// testLog opens the event log at path as at *now.
func testLog(t *testing.T, path string, now *time.Time) *Log {
	t.Helper()
	l, err := Open(path, 24*time.Hour, func() time.Time { return *now })
	if err != nil {
		t.Fatal(err)
	}
	return l
}

func add(t *testing.T, l *Log, now time.Time, ids ...string) {
	t.Helper()
	for _, id := range ids {
		if _, err := l.Append([]Event{{ID: id, Key: id, By: "a", Time: now, Data: json.RawMessage(`{}`)}}, Limits{}); err != nil {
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

// A line only half written, as when the machine stopped, costs neither the
// events before it nor the next one taken.
func TestHalfWrittenLine(t *testing.T) {
	path, now := filepath.Join(t.TempDir(), "events.jsonl"), time.Now().UTC()
	add(t, testLog(t, path, &now), now, "a")
	whole, _ := os.ReadFile(path)
	if err := os.WriteFile(path, append(whole, []byte(`{"seq":2,"key":"half`)...), 0o600); err != nil {
		t.Fatal(err)
	}
	l := testLog(t, path, &now)
	add(t, l, now, "b")
	// The same while running, after a write that failed part way.
	f, _ := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	f.WriteString(`{"seq":3`)
	f.Close()
	add(t, l, now, "c")
	if got := ids(testLog(t, path, &now).events); got != "a,b,c" {
		t.Errorf("kept %s", got)
	}
}

// What is dropped stays gone after a restart, and numbers aren't given
// twice, so a reader's old cursor is told so rather than skipping events.
func TestGoneAfterRestart(t *testing.T) {
	path, now := filepath.Join(t.TempDir(), "events.jsonl"), time.Now().UTC()
	l := testLog(t, path, &now)
	add(t, l, now, "a", "b")
	now = now.Add(20 * time.Hour)
	add(t, l, now, "c")
	if err := l.markPublished(3); err != nil {
		t.Fatal(err)
	}
	for _, after := range []time.Duration{10 * time.Hour, 48 * time.Hour} { // c is kept, then nothing is
		now = now.Add(after)
		l = testLog(t, path, &now)
		if _, _, err := l.List("1", 10, all); !errors.Is(err, ErrGone) {
			t.Errorf("after %s, a cursor before what is gone: %v", after, err)
		}
		if _, next, err := l.List("3", 10, all); err != nil || next != "3" {
			t.Errorf("after %s, a reader that has all: %s %v", after, next, err)
		}
	}
	if err := l.rewrite(); err != nil {
		t.Fatal(err)
	}
	l = testLog(t, path, &now)
	add(t, l, now, "d")
	if evs, next, err := testLog(t, path, &now).List("3", 10, all); err != nil || ids(evs) != "d" || next != "4" {
		t.Errorf("after an empty log: %s %s %v", ids(evs), next, err)
	}
}

// A sender's events, and all together, have a limit; one's doesn't take
// another's room.
func TestRoom(t *testing.T) {
	path, now := filepath.Join(t.TempDir(), "events.jsonl"), time.Now().UTC()
	l := testLog(t, path, &now)
	const max = 80 << 10
	send := func(by string, n int) error {
		var err error
		for i := 0; i < n && err == nil; i++ {
			_, err = l.Append([]Event{{ID: "x", Key: fmt.Sprint(by, l.seq), By: by, Time: now, Data: json.RawMessage(`"` + strings.Repeat("x", 9<<10) + `"`)}}, Limits{Bytes: max, Each: max / 4})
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
	// A day later there is room again, and the file shrinks.
	if err := l.markPublished(l.seq); err != nil {
		t.Fatal(err)
	}
	now = now.Add(25 * time.Hour)
	if err := send("a", 1); err != nil || l.bytes > 20<<10 || len(l.keys) != 1 {
		t.Errorf("a day later: %v, %d bytes, %d keys", err, l.bytes, len(l.keys))
	}
	big := `{"seq":1}` + "\n"
	l.size = 4 << 20 // as if much of the file were dropped events
	if err := os.WriteFile(path, []byte(strings.Repeat(big, (4<<20)/len(big)+1)), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := send("a", 1); err != nil {
		t.Fatal(err)
	}
	if st, _ := os.Stat(path); st.Size() > 40<<10 || st.Size() != l.size {
		t.Errorf("the file has %d bytes, %d known", st.Size(), l.size)
	}
}

// A page ends at about its size, and looks at so many events, whoever's.
func TestPages(t *testing.T) {
	path, now := filepath.Join(t.TempDir(), "events.jsonl"), time.Now().UTC()
	l := testLog(t, path, &now)
	big := json.RawMessage(`"` + strings.Repeat("x", 15<<10) + `"`)
	var evs []Event
	for i := range 200 {
		evs = append(evs, Event{ID: fmt.Sprint(i), Key: fmt.Sprint(i), Time: now, Data: big})
	}
	if _, err := l.Append(evs, Limits{}); err != nil {
		t.Fatal(err)
	}
	got, cursor, asked := 0, "", 0
	for {
		page, next, err := l.List(cursor, 500, func(evs []Event) ([]bool, error) { asked++; return all(evs) })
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
	page, next, err := l.List("", 1, func(evs []Event) ([]bool, error) { asked++; return make([]bool, len(evs)), nil })
	if err != nil || len(page) != 0 || next != "200" || asked != 2 {
		t.Errorf("%d events, cursor %s, asked %d times, %v", len(page), next, asked, err)
	}
}

// Room for trusted senders is made by dropping the oldest events early,
// never one core hasn't taken.
func TestDropOldest(t *testing.T) {
	path, now := filepath.Join(t.TempDir(), "events.jsonl"), time.Now().UTC()
	l := testLog(t, path, &now)
	max := Limits{Bytes: 3 * (overhead + 2), DropOldest: true}
	send := func(id string) error {
		_, err := l.Append([]Event{{ID: id, Key: id, Origin: "o", Time: now, Data: json.RawMessage(`{}`)}}, max)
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
	l.markPublished(2)
	if err := send("d"); err != nil || l.HasKey("a") || !l.HasKey("b") || !l.HasOrigin("o") {
		t.Errorf("%v, keys %v", err, l.keys)
	}
	if _, _, err := l.List("0", 10, nil); !errors.Is(err, ErrGone) {
		t.Errorf("a reader that far behind: %v", err)
	}
}

// What core hasn't taken is published after a restart, in order, large
// data shortened and one wrong event left out.
func TestPublish(t *testing.T) {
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
	path, now := filepath.Join(t.TempDir(), "events.jsonl"), time.Now().UTC()
	run := func() (skipped []string) {
		l := testLog(t, path, &now)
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
	l := testLog(t, path, &now)
	add(t, l, now, "a", "bad", "b")
	if _, err := l.Append([]Event{{ID: "large", Time: now, Data: json.RawMessage(`"` + strings.Repeat("x", MaxData) + `"`)}}, Limits{}); err != nil {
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
	path, now := filepath.Join(t.TempDir(), "events.jsonl"), time.Now()
	clock := func() time.Time { return now }
	open := func() *Log {
		t.Helper()
		l, err := Open(path, 24*time.Hour, clock)
		if err != nil {
			t.Fatal(err)
		}
		return l
	}
	l := open()
	if _, err := l.Append([]Event{{ID: "a", Key: "a", Time: now}, {ID: "b", Key: "b", Time: now}}, Limits{}); err != nil {
		t.Fatal(err)
	}
	if err := l.markPublished(1); err != nil {
		t.Fatal(err)
	}
	now = now.Add(3 * 24 * time.Hour)
	l = open()
	if evs := l.unpublished(10, 1<<20); len(l.events) != 1 || len(evs) != 1 || evs[0].ID != "b" {
		t.Fatalf("kept %+v, to publish %+v", l.events, evs)
	}
	if err := l.markPublished(2); err != nil {
		t.Fatal(err)
	}
	if l = open(); len(l.events) != 0 {
		t.Errorf("published and old, still kept: %+v", l.events)
	}
}
