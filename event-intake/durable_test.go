package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// testLog opens the event log at path as at *now.
func testLog(t *testing.T, path string, now *time.Time) *eventLog {
	t.Helper()
	l, err := openEventLog(path, func() time.Time { return *now })
	if err != nil {
		t.Fatal(err)
	}
	return l
}

func add(t *testing.T, l *eventLog, now time.Time, ids ...string) {
	t.Helper()
	for _, id := range ids {
		if _, err := l.append([]event{{ID: id, key: id, by: "a", Time: now, Data: json.RawMessage(`{}`)}}, 1<<30); err != nil {
			t.Fatal(err)
		}
	}
}

func all(evs []event) ([]bool, error) {
	ok := make([]bool, len(evs))
	for i := range ok {
		ok[i] = true
	}
	return ok, nil
}

func ids(evs []event) string {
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
		if _, _, err := l.scan("1", 10, all); !errors.Is(err, errGone) {
			t.Errorf("after %s, a cursor before what is gone: %v", after, err)
		}
		if _, next, err := l.scan("3", 10, all); err != nil || next != "3" {
			t.Errorf("after %s, a reader that has all: %s %v", after, next, err)
		}
	}
	if err := l.rewrite(); err != nil {
		t.Fatal(err)
	}
	l = testLog(t, path, &now)
	add(t, l, now, "d")
	if evs, next, err := testLog(t, path, &now).scan("3", 10, all); err != nil || ids(evs) != "d" || next != "4" {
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
			_, err = l.append([]event{{ID: "x", key: fmt.Sprint(by, l.seq), by: by, Time: now, Data: json.RawMessage(`"` + strings.Repeat("x", 9<<10) + `"`)}}, max)
		}
		return err
	}
	if err := send("a", 3); !errors.Is(err, errSenderFull) {
		t.Errorf("a: %v", err)
	}
	for _, by := range []string{"b", "c", "d"} {
		if err := send(by, 2); err != nil {
			t.Errorf("%s: %v", by, err)
		}
	}
	if err := send("e", 1); !errors.Is(err, errFull) {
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
	var evs []event
	for i := range 200 {
		evs = append(evs, event{ID: fmt.Sprint(i), key: fmt.Sprint(i), Time: now, Data: big})
	}
	if _, err := l.append(evs, 1<<30); err != nil {
		t.Fatal(err)
	}
	got, cursor, asked := 0, "", 0
	for {
		page, next, err := l.scan(cursor, 500, func(evs []event) ([]bool, error) { asked++; return all(evs) })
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
	page, next, err := l.scan("", 1, func(evs []event) ([]bool, error) { asked++; return make([]bool, len(evs)), nil })
	if err != nil || len(page) != 0 || next != "200" || asked != 2 {
		t.Errorf("%d events, cursor %s, asked %d times, %v", len(page), next, asked, err)
	}
}

func (g *rig) eventOf(who, id, entity string, content map[string]any) (int, []result) {
	if content == nil {
		content = map[string]any{}
	}
	rec := g.send(who, "application/json", `{"events":[`+g.cdevent("taskrun.finished.0.2.0", id, content, map[string]any{"kigumiEntity": entity})+`]}`)
	return rec.Code, results(g.t, rec)
}

// Core refuses a call for one wrong event in it: only that one is left out.
func TestRefusedAlone(t *testing.T) {
	g := newRig(t)
	g.mu.Lock()
	g.coreDown, g.refuse = true, "bad"
	g.mu.Unlock()
	for _, id := range []string{"1", "2", "bad", "3", "4"} {
		if code, _ := g.eventOf("ci-dev", id, receipts, map[string]any{"taskName": id}); code != http.StatusOK {
			t.Fatal(code)
		}
	}
	g.start(`{}`)
	g.mu.Lock()
	g.coreDown = false
	g.mu.Unlock()
	g.s.wake <- struct{}{}
	var names []string
	for _, e := range g.published(4) {
		names = append(names, e["data"].(map[string]any)["name"].(string))
	}
	if strings.Join(names, "") != "1234" {
		t.Errorf("published %v", names)
	}
}

// Large events go to core in calls it takes; one over what core takes is
// told to its sender.
func TestLargeEvents(t *testing.T) {
	g := newRig(t)
	g.mu.Lock()
	g.coreDown = true
	g.mu.Unlock()
	var evs []string
	for i := range 60 {
		evs = append(evs, g.cdevent("taskrun.finished.0.2.0", fmt.Sprint(i), map[string]any{"log": strings.Repeat("x", 14<<10)}, map[string]any{"kigumiEntity": receipts}))
	}
	for i := 0; i < 3; i++ {
		for j := range evs {
			evs[j] = strings.Replace(evs[j], `"id":"`, fmt.Sprintf(`"id":"%d-`, i), 1)
		}
		if rec := g.send("ci-dev", "application/json", `{"events":[`+strings.Join(evs, ",")+`]}`); rec.Code != http.StatusOK {
			t.Fatalf("%d %s", rec.Code, rec.Body)
		}
	}
	g.start(`{}`)
	g.mu.Lock()
	g.coreDown = false
	g.mu.Unlock()
	g.s.wake <- struct{}{}
	g.published(180)
	// Counted as core counts it: < takes six bytes.
	if _, res := g.eventOf("ci-dev", "large", receipts, map[string]any{"log": strings.Repeat("<", 4<<10)}); res[0].Status != statusInvalid || !strings.Contains(res[0].Message, "16 KiB") {
		t.Errorf("over core's limit: %+v", res[0])
	}
}

// The source and id are the sender's to choose: another team's event with
// the same ones is no duplicate. Sent again after a day, it is a new event.
func TestDuplicateOfWhose(t *testing.T) {
	g := newRig(t)
	if _, res := g.eventOf("ci-ops", "same", billing, nil); res[0].Status != statusAccepted {
		t.Fatalf("%+v", res)
	}
	for _, want := range []string{statusAccepted, statusDuplicate} {
		if _, res := g.eventOf("ci-dev", "same", receipts, nil); res[0].Status != want {
			t.Errorf("%+v, want %s", res, want)
		}
	}
	g.published(2)
	g.start(`{}`)
	if _, res := g.eventOf("ci-dev", "same", receipts, nil); res[0].Status != statusDuplicate {
		t.Errorf("after a restart: %+v", res)
	}
	g.now = g.now.Add(25 * time.Hour)
	if _, res := g.eventOf("ci-dev", "same", receipts, nil); res[0].Status != statusAccepted {
		t.Errorf("a day later: %+v", res)
	}
	evs := g.published(3)
	if evs[0]["id"] == evs[1]["id"] || evs[1]["id"] == evs[2]["id"] {
		t.Errorf("ids %v %v %v", evs[0]["id"], evs[1]["id"], evs[2]["id"])
	}
}

// An event sent at the same moment by several calls is taken once.
func TestDuplicateAtOnce(t *testing.T) {
	g := newRig(t)
	got := make(chan string)
	for range 8 {
		go func() {
			_, res := g.eventOf("ci-dev", "race", receipts, nil)
			got <- res[0].Status
		}()
	}
	n := 0
	for range 8 {
		if <-got == statusAccepted {
			n++
		}
	}
	if n != 1 {
		t.Errorf("taken %d times", n)
	}
}

// A batch larger than a minute's events still goes, and is paid back.
func TestRateLimitBatch(t *testing.T) {
	now := time.Now()
	l := &limiter{now: func() time.Time { return now }, buckets: map[string]*bucket{}}
	if ok, _ := l.take("a", 50, 10); !ok {
		t.Fatal("a batch over eventsPerMinute never goes")
	}
	if ok, wait := l.take("a", 1, 10); ok || wait < 4*time.Minute || wait > 5*time.Minute {
		t.Errorf("after it: %v, wait %s", ok, wait)
	}
	now = now.Add(5 * time.Minute)
	if ok, _ := l.take("a", 1, 10); !ok {
		t.Error("never paid back")
	}
}

func TestEnvironment(t *testing.T) {
	e := cdevent{}
	e.Subject.Content = json.RawMessage(`{"environment":{"id":"production","source":"/argocd/eu"},"repository":{"id":"acme/receipts","source":"https://git.example.com/acme/receipts"}}`)
	if d := e.data("a", ""); d.Environment != "production" || d.Repository != "https://git.example.com/acme/receipts" {
		t.Errorf("environment %q, repository %q", d.Environment, d.Repository)
	}
}

// A stranger can't tell which incoming webhooks exist, nor push the tool's
// requests out of the Received tab.
func TestHookStrangers(t *testing.T) {
	g := hookRig(t, githubHook("github", `{"type": "hmac", "hmac": {"secret": "gh"}}`, `[]`), githubHook("nosecret", `{"type": "hmac", "hmac": {"secret": "missing"}}`, `[]`))
	base := "/_kigumi/cap/cdevents.v1/hooks/default/"
	large := strings.Repeat("x", defaultMaxBodyBytes+1)
	for body, want := range map[string]int{"{}": http.StatusUnauthorized, large: http.StatusRequestEntityTooLarge} {
		for _, name := range []string{"github", "nosecret", "nothing"} {
			if code := g.deliver(base+name, http.Header{"X-Hub-Signature-256": {"sha256=00"}}, body); code != want {
				t.Errorf("%s, %d bytes: %d, want %d", name, len(body), code, want)
			}
		}
	}
	const dev = "group:default/dev"
	for _, rec := range g.s.received.list(ghRef, dev) {
		if rec.Result != resultRefused || rec.Exchange.Body != "" {
			t.Errorf("kept %+v", rec)
		}
	}

	// Another team's incoming webhook of the same name starts with none of
	// what was sent to the one before.
	if len(g.s.received.list(ghRef, dev)) != 2 || len(g.s.received.list(ghRef, "group:default/ops")) != 0 {
		t.Error("records don't follow the owner")
	}
	g.s.received.flush()
	r := newReceived(filepath.Join(g.dir, "received"))
	r.only(map[string]string{ghRef: "group:default/ops"})
	r.flush()
	if left, _ := filepath.Glob(filepath.Join(g.dir, "received", "*.json")); len(left) != 1 || len(r.list(ghRef, dev)) != 0 {
		t.Errorf("left %v", left)
	}
}
