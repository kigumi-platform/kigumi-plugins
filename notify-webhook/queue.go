package main

import (
	"bufio"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// Each subscription has a queue of its own, kept in the data directory
// (events/<hash>.jsonl), so events heard are sent after a restart and in
// the order heard: a log of what was added and what was done with, made
// anew once most of it is done.
//
// The rest of the plugin uses only add, head, finish, clear and depth, so
// the store can change behind them: with several replicas (kigumi's
// multi-instance plan), a Redis stream per subscription in core's shared
// store (XADD, XREADGROUP, XACK, XLEN), sent by the one replica holding the
// subscription's lease, so order holds and nothing goes twice.

const (
	queueDir = "events"
	// compactAfter is how many lines done with a queue's log may hold
	// before it is written anew.
	compactAfter = 1000
)

// item is one thing to send: an event as heard, or a resync.
type item struct {
	Seq uint64    `json:"seq"`
	ID  string    `json:"id"` // the webhook-id and the CloudEvent's id
	At  time.Time `json:"at"` // when it was queued
	// Event is the event as core's hub gave it.
	Event json.RawMessage `json:"event,omitempty"`
	// Resync is why the receiver should read again what it keeps, for a
	// resync: gap, overflow, bulk, start or resume.
	Resync string `json:"resync,omitempty"`
}

// logLine is a line of a queue's log.
type logLine struct {
	Ref  string `json:"ref,omitempty"` // the first line: whose queue it is
	Add  *item  `json:"add,omitempty"`
	Done uint64 `json:"done,omitempty"`
}

// queue is a subscription's queue.
type queue struct {
	ref  string
	path string

	mu    sync.Mutex
	items []item // oldest first
	next  uint64
	done  int // lines done with in the log since it was written anew
	f     *os.File
	kick  chan struct{}
}

// queuePath is where ref's queue is kept under dir.
func queuePath(dir, ref string) string {
	sum := sha256.Sum256([]byte(ref))
	return filepath.Join(dir, queueDir, hex.EncodeToString(sum[:12])+".jsonl")
}

// openQueue opens ref's queue, reading what it kept.
func openQueue(dir, ref string) (*queue, error) {
	q := &queue{ref: ref, path: queuePath(dir, ref), next: 1, kick: make(chan struct{}, 1)}
	if err := os.MkdirAll(filepath.Dir(q.path), 0o700); err != nil {
		return nil, err
	}
	if _, err := q.read(); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	if err := q.rewrite(); err != nil {
		return nil, err
	}
	return q, nil
}

// read loads the log at q.path, answering the ref its first line names.
func (q *queue) read() (string, error) {
	f, err := os.Open(q.path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	var ref string
	for sc.Scan() {
		var l logLine
		if json.Unmarshal(sc.Bytes(), &l) != nil {
			continue // a line cut short by a crash: the rest stands
		}
		switch {
		case l.Ref != "":
			ref = l.Ref
		case l.Add != nil:
			q.items = append(q.items, *l.Add)
			q.next = max(q.next, l.Add.Seq+1)
		case l.Done != 0:
			for i, it := range q.items {
				if it.Seq == l.Done {
					q.items = append(q.items[:i], q.items[i+1:]...)
					break
				}
			}
		}
	}
	return ref, sc.Err()
}

// queuedRef is the ref of the queue kept at path, "" when it can't be read.
func queuedRef(path string) string {
	q := &queue{path: path}
	ref, _ := q.read()
	return ref
}

// rewrite writes the log anew from what is queued, atomically.
func (q *queue) rewrite() error {
	tmp := q.path + ".tmp"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	w := bufio.NewWriter(f)
	enc := json.NewEncoder(w)
	enc.Encode(logLine{Ref: q.ref})
	for i := range q.items {
		enc.Encode(logLine{Add: &q.items[i]})
	}
	if err := w.Flush(); err == nil {
		err = f.Sync()
	}
	if err != nil {
		f.Close()
		return err
	}
	if q.f != nil {
		q.f.Close()
	}
	if err := os.Rename(tmp, q.path); err != nil {
		f.Close()
		return err
	}
	q.f, q.done = f, 0
	return nil
}

// write appends lines to the log and syncs it, so what was added survives
// a crash once it returns.
func (q *queue) write(lines ...logLine) error {
	var b []byte
	for _, l := range lines {
		j, _ := json.Marshal(l)
		b = append(append(b, j...), '\n')
	}
	if _, err := q.f.Write(b); err != nil {
		return err
	}
	return q.f.Sync()
}

// add queues an event, or a resync, and wakes the sender. A queue past
// maxItems drops its oldest events and puts a resync first, which tells
// the receiver to read again what it missed. A resync is not queued twice
// in a row.
func (q *queue) add(it item, maxItems int) (dropped int, err error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if it.Resync != "" && len(q.items) > 0 && q.items[len(q.items)-1].Resync != "" {
		return 0, nil
	}
	it.Seq = q.next
	q.next++
	q.items = append(q.items, it)
	if len(q.items) <= maxItems {
		err = q.write(logLine{Add: &it})
	} else {
		head, rest := q.items[:0:0], q.items
		if rest[0].Resync != "" {
			head, rest = rest[:1:1], rest[1:]
		} else {
			head = []item{{Seq: q.next, ID: newID(), At: it.At, Resync: "overflow"}}
			q.next++
		}
		drop := len(head) + len(rest) - maxItems
		for _, c := range rest[:drop] {
			if c.Resync == "" {
				dropped++
			}
		}
		q.items = append(head, rest[drop:]...)
		err = q.rewrite() // the resync goes first, which a log line can't say
	}
	select {
	case q.kick <- struct{}{}:
	default:
	}
	return dropped, err
}

// head is the oldest item, if any.
func (q *queue) head() (item, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if len(q.items) == 0 {
		return item{}, false
	}
	return q.items[0], true
}

// finish takes the item seq off the queue: sent, dead-lettered or not for
// the receiver.
func (q *queue) finish(seq uint64) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	for i, it := range q.items {
		if it.Seq == seq {
			q.items = append(q.items[:i], q.items[i+1:]...)
			break
		}
	}
	if q.done++; q.done > compactAfter && q.done > len(q.items) {
		return q.rewrite()
	}
	return q.write(logLine{Done: seq})
}

// clear drops every item, as when the subscription is suspended.
func (q *queue) clear() error {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.items = nil
	return q.rewrite()
}

// depth is how many items wait, and when the oldest was queued.
func (q *queue) depth() (int, time.Time) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if len(q.items) == 0 {
		return 0, time.Time{}
	}
	return len(q.items), q.items[0].At
}

// close closes the log; remove also deletes it.
func (q *queue) close(remove bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.f != nil {
		q.f.Close()
		q.f = nil
	}
	if remove {
		os.Remove(q.path)
	}
}

// keptQueues lists the queues kept under dir, by ref.
func keptQueues(dir string) map[string]string {
	out := map[string]string{}
	paths, _ := filepath.Glob(filepath.Join(dir, queueDir, "*.jsonl"))
	for _, p := range paths {
		if ref := queuedRef(p); ref != "" && strings.HasPrefix(ref, subscriptionKind+":") && queuePath(dir, ref) == p {
			out[ref] = p
		}
	}
	return out
}

// randRead fills b with random bytes; a variable for tests.
var randRead = rand.Read

// newID is a random id for a resync.
func newID() string {
	var b [16]byte
	if _, err := randRead(b[:]); err != nil {
		panic(fmt.Sprintf("crypto/rand: %v", err))
	}
	return hex.EncodeToString(b[:])
}
