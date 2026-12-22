package main

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// The log keeps each event's sequence number: reopened, as after a
// restart, it goes on from the newest, so a consumer's cursor still means
// what it read. A log written without them is numbered as it is read, and a
// cursor past the newest event, of a log that started over, is gone.
func TestEventLogReopen(t *testing.T) {
	now := func() time.Time { return time.Now() }
	path := filepath.Join(t.TempDir(), "events.jsonl")
	l, err := openEventLog(path, now)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"a", "b"} {
		if _, err := l.append(event{ID: id, Type: "t", Time: now()}); err != nil {
			t.Fatal(err)
		}
	}
	l, err = openEventLog(path, now)
	if err != nil {
		t.Fatal(err)
	}
	if e, _ := l.append(event{ID: "c", Type: "t", Time: now()}); e.seq != 3 {
		t.Fatalf("after a restart the next event is %d, want 3", e.seq)
	}
	evs, next, err := l.list("2", 10)
	if err != nil || len(evs) != 1 || evs[0].ID != "c" || next != "3" {
		t.Fatalf("after cursor 2: %v %s %v", evs, next, err)
	}
	if _, _, err := l.list("9", 10); !errors.Is(err, errGone) {
		t.Errorf("a cursor past the newest event: %v, want gone", err)
	}

	legacy := filepath.Join(t.TempDir(), "events.jsonl")
	line := `{"id":"x","type":"t","time":"` + now().UTC().Format(time.RFC3339Nano) + `","data":{}}` + "\n"
	os.WriteFile(legacy, []byte(line+line), 0o600)
	l, err = openEventLog(legacy, now)
	if err != nil {
		t.Fatal(err)
	}
	if evs, next, _ := l.list("", 10); len(evs) != 2 || evs[1].seq != 2 || next != "2" {
		t.Errorf("a log without sequence numbers: %v %s", evs, next)
	}
}
