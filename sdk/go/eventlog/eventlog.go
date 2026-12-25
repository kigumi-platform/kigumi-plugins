// Package eventlog keeps the events a plugin made on disk until core has
// taken them, and for a while after: for a plugin that took them from a
// tool with a promise to deliver them, answers them to subscribers that
// missed some (a contract's listEvents), and must tell one sent again.
//
//	log, err := eventlog.Open(filepath.Join(dataDir, "events.jsonl"), 24*time.Hour, time.Now)
//	taken, err := log.Append([]eventlog.Event{ev}, eventlog.Limits{Bytes: 256 << 20})
//	go log.Publish(ctx, publisher, eventlog.PublishOptions{})
//	page, next, err := log.List(cursor, 100, nil)
package eventlog

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	// overhead is about what an event takes besides its data.
	overhead = 512
	// scanChunk is how many events List checks the caller's
	// permission on at once, scanMost how many it looks at for one page and
	// scanBytes about how large a page is.
	scanChunk = 100
	scanMost  = 5000
	scanBytes = 1 << 20
)

// Event is an event as listEvents answers it and as it is published. What
// JSON leaves out is the log's own, kept with it.
type Event struct {
	ID      string          `json:"id"`
	Type    string          `json:"type"`
	Source  string          `json:"source,omitempty"`
	Subject string          `json:"subject,omitempty"`
	Time    time.Time       `json:"time"`
	Data    json.RawMessage `json:"data"`

	// Key is what the same event sent again is told by; empty, it is
	// never one.
	Key string `json:"-"`
	// Origin is what the event was made from, such as a webhook delivery,
	// for HasOrigin; several events can have one.
	Origin string `json:"-"`
	// By is who sent it, for Limits.Each and metrics.
	By string `json:"-"`
	// Seq is its number, given by Append.
	Seq uint64 `json:"-"`
}

func (e *Event) size() int64 { return int64(len(e.Data) + overhead) }

// record is an event as the log keeps it, a line each.
type record struct {
	Seq    uint64 `json:"seq"`
	Key    string `json:"key,omitempty"`
	Origin string `json:"origin,omitempty"`
	By     string `json:"by,omitempty"`
	Event
}

func recordOf(e Event) record { return record{e.Seq, e.Key, e.Origin, e.By, e} }

// Log keeps the last events, in memory and in a file of one per line,
// synced before Append answers: an event it took is on disk. published is the number of the newest event core has
// taken, saved beside it, so events taken and not yet published are
// published after a restart. The events kept also tell which were sent
// before.
//
// More than one replica: the log is the plugin's state on disk, behind
// this small type, so it can move to the shared store the multi-instance
// plan puts in core without the plugins changing.
type Log struct {
	path string
	keep time.Duration
	now  func() time.Time
	wake chan struct{} // there is something to publish

	mu        sync.Mutex
	events    []Event
	keys      map[string]struct{} // the events' keys
	origins   map[string]int      // the events' origins, with how many have each
	bytes     int64               // about what the events take
	byBytes   map[string]int64    // the same, for each sender
	size      int64               // the file's; what is past it is a write that failed
	seq       uint64              // the newest event's
	gone      uint64              // the newest dropped as too old; a cursor before it is gone
	published uint64
}

// Open opens the log at path, or starts one, keeping each event for keep
// after its Time, and until core has taken it.
func Open(path string, keep time.Duration, now func() time.Time) (*Log, error) {
	l := &Log{path: path, keep: keep, now: now, wake: make(chan struct{}, 1),
		keys: map[string]struct{}{}, origins: map[string]int{}, byBytes: map[string]int64{}}
	if b, err := os.ReadFile(path + ".published"); err == nil {
		if l.published, err = strconv.ParseUint(strings.TrimSpace(string(b)), 10, 64); err != nil {
			// Publishing again is safe: subscribers take an event once.
			slog.Warn("can't read how far events are published; publishing those kept again", "err", err)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	if err := l.read(); err != nil {
		return nil, err
	}
	// Events are dropped from the start, so the first kept tells what is
	// gone. Numbers go on from the last published even when no event is
	// left, or an older log was restored: one is never given twice.
	if len(l.events) > 0 {
		l.gone = l.events[0].Seq - 1
	}
	if l.published > l.seq {
		l.seq, l.gone = l.published, l.published
	}
	l.prune()
	return l, nil
}

// read reads the file, and cuts off a last line that was only half written.
func (l *Log) read() error {
	f, err := os.OpenFile(l.path, os.O_RDWR, 0)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer f.Close()
	r := bufio.NewReaderSize(f, 64<<10)
	for {
		line, err := r.ReadBytes('\n')
		if errors.Is(err, io.EOF) {
			if len(line) > 0 {
				slog.Warn("dropping an event that was only half written; its sender was never told it was taken")
				return f.Truncate(l.size)
			}
			return nil
		}
		if err != nil {
			return err
		}
		l.size += int64(len(line))
		var rec record
		if err := json.Unmarshal(line, &rec); err != nil || rec.Seq <= l.seq {
			slog.Error("skipping a damaged line of the event log", "after", l.seq, "err", err)
			continue
		}
		e := rec.Event
		e.Seq, e.Key, e.Origin, e.By = rec.Seq, rec.Key, rec.Origin, rec.By
		l.add(e)
	}
}

// add adds e to the events in memory.
func (l *Log) add(e Event) {
	l.events = append(l.events, e)
	l.seq = e.Seq
	if e.Key != "" {
		l.keys[e.Key] = struct{}{}
	}
	if e.Origin != "" {
		l.origins[e.Origin]++
	}
	l.bytes += e.size()
	l.byBytes[e.By] += e.size()
}

var (
	// ErrFull is the log at its limit, ErrSenderFull a sender at theirs.
	ErrFull       = errors.New("the events kept take all the room there is")
	ErrSenderFull = errors.New("the sender's events take all the room they may")
)

// Limits are about how many bytes of events are kept; 0 is any number.
type Limits struct {
	Bytes int64 // in all
	Each  int64 // of one sender's, by By
	// DropOldest makes room by dropping the oldest events core took
	// before their time, rather than refusing new ones: readers that far
	// behind are told so (ErrGone). For senders that are trusted.
	DropOldest bool
}

// Append numbers evs, writes them and syncs, all or none, leaving out
// those sent before; it answers which it took.
func (l *Log) Append(evs []Event, max Limits) ([]bool, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.prune()
	taken := make([]bool, len(evs))
	batch := map[string]bool{}
	var add []Event
	var buf []byte
	var total int64
	by := map[string]int64{}
	for i, e := range evs {
		if _, dup := l.keys[e.Key]; dup || e.Key != "" && batch[e.Key] {
			continue
		}
		batch[e.Key], taken[i] = true, true
		e.Seq = l.seq + uint64(len(add)) + 1
		b, err := json.Marshal(recordOf(e))
		if err != nil {
			return nil, err
		}
		buf = append(append(buf, b...), '\n')
		add = append(add, e)
		total += e.size()
		by[e.By] += e.size()
	}
	if len(add) == 0 {
		return taken, nil
	}
	for max.DropOldest && max.Bytes > 0 && l.bytes+total > max.Bytes && len(l.events) > 0 && l.events[0].Seq <= l.published {
		l.drop(1)
	}
	if max.Bytes > 0 && l.bytes+total > max.Bytes {
		return nil, ErrFull
	}
	for who, n := range by {
		if max.Each > 0 && l.byBytes[who]+n > max.Each {
			return nil, ErrSenderFull
		}
	}
	if err := l.write(buf); err != nil {
		return nil, err
	}
	for _, e := range add {
		l.add(e)
	}
	select {
	case l.wake <- struct{}{}:
	default:
	}
	// Dropped events leave the file once they are more than half of it, so
	// it isn't written again for each.
	if l.size > 2*l.bytes+1<<20 {
		if err := l.rewrite(); err != nil {
			slog.Error("can't shorten the event log; trying again with the next event", "err", err)
		}
	}
	return taken, nil
}

// write adds buf to the file after what is known to be whole: what a write
// that failed left is cut off first, or it would spoil the next line.
func (l *Log) write(buf []byte) error {
	f, err := os.OpenFile(l.path, os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	err = f.Truncate(l.size)
	if err == nil {
		_, err = f.WriteAt(buf, l.size)
	}
	if err == nil {
		err = f.Sync()
	}
	if err == nil && l.size == 0 {
		err = syncDir(filepath.Dir(l.path)) // the file may be new
	}
	if err != nil {
		// Not answered as taken, so not to be read after a restart.
		_ = f.Truncate(l.size)
		return errors.Join(err, f.Close())
	}
	l.size += int64(len(buf))
	// Synced, so taken, whatever closing says.
	if err := f.Close(); err != nil {
		slog.Warn("closing the event log failed", "err", err)
	}
	return nil
}

// unpublished answers the oldest events core hasn't taken yet: up to n, of
// about bytes in all, and at least one when there is one.
func (l *Log) unpublished(n int, bytes int64) []Event {
	l.mu.Lock()
	defer l.mu.Unlock()
	from := l.index(l.published + 1)
	to := from
	for to < len(l.events) && to-from < n {
		if bytes -= l.events[to].size(); bytes < 0 && to > from {
			break
		}
		to++
	}
	return slices.Clone(l.events[from:to])
}

// markPublished records that core took the events up to number seq.
func (l *Log) markPublished(seq uint64) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if seq <= l.published {
		return nil
	}
	l.published = seq
	return writeSynced(l.path+".published", []byte(strconv.FormatUint(seq, 10)))
}

// HasKey reports whether an event with that key is kept.
func (l *Log) HasKey(key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	_, ok := l.keys[key]
	return ok
}

// HasOrigin reports whether an event made from origin is kept.
func (l *Log) HasOrigin(origin string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.origins[origin] > 0
}

// Backlog is how many events wait to be published.
func (l *Log) Backlog() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.events) - l.index(l.published+1)
}

// Bytes is about how many bytes the events kept take.
func (l *Log) Bytes() int64 {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.bytes
}

// index is where the first event numbered seq or later is.
func (l *Log) index(seq uint64) int {
	i, _ := slices.BinarySearchFunc(l.events, seq, func(e Event, s uint64) int {
		switch {
		case e.Seq < s:
			return -1
		case e.Seq > s:
			return 1
		}
		return 0
	})
	return i
}

// prune drops events older than keep that core took. One core hasn't
// taken is kept however old, to be published yet.
func (l *Log) prune() {
	cut := l.now().Add(-l.keep)
	i := 0
	for i < len(l.events) && l.events[i].Seq <= l.published && l.events[i].Time.Before(cut) {
		i++
	}
	l.drop(i)
}

// drop drops the n oldest events.
func (l *Log) drop(n int) {
	for i := range l.events[:n] {
		e := &l.events[i]
		l.gone = e.Seq
		delete(l.keys, e.Key)
		if l.origins[e.Origin]--; l.origins[e.Origin] <= 0 {
			delete(l.origins, e.Origin)
		}
		l.bytes -= e.size()
		if l.byBytes[e.By] -= e.size(); l.byBytes[e.By] <= 0 {
			delete(l.byBytes, e.By)
		}
	}
	clear(l.events[:n])
	l.events = l.events[n:]
}

// rewrite writes the file anew with the events kept.
func (l *Log) rewrite() error {
	tmp := l.path + ".tmp"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	w := bufio.NewWriter(f)
	var size int64
	for _, e := range l.events {
		b, err := json.Marshal(recordOf(e))
		if err != nil {
			f.Close()
			return err
		}
		size += int64(len(b)) + 1
		w.Write(append(b, '\n')) // an error stays for Flush
	}
	if err := errors.Join(w.Flush(), f.Sync(), f.Close()); err != nil {
		return err
	}
	if err := os.Rename(tmp, l.path); err != nil {
		return err
	}
	l.size = size
	return syncDir(filepath.Dir(l.path))
}

var (
	// ErrGone is a cursor from before the events kept, ErrBadCursor one
	// List never gave.
	ErrGone      = errors.New("gone")
	ErrBadCursor = errors.New("bad cursor")
)

// List answers up to limit of the events after cursor ("" for the oldest
// kept) that allowed lets through (nil is all), in order, and the cursor to read on
// from: the last event looked at. A page can end early, even empty, when
// it is large or few events are the caller's; there are no more only when
// the cursor stays the same.
func (l *Log) List(cursor string, limit int, allowed func([]Event) ([]bool, error)) ([]Event, string, error) {
	l.mu.Lock()
	l.prune()
	var after uint64
	if cursor != "" {
		n, err := strconv.ParseUint(cursor, 10, 64)
		if err != nil {
			l.mu.Unlock()
			return nil, "", ErrBadCursor
		}
		// A cursor past the newest event is of a log that started over:
		// what came after it can't be told, so it is gone too.
		if n < l.gone || n > l.seq {
			l.mu.Unlock()
			return nil, "", ErrGone
		}
		after = n
	}
	i := l.index(after + 1)
	rest := slices.Clone(l.events[i:min(i+scanMost, len(l.events))])
	if cursor == "" && len(rest) == 0 {
		after = l.seq
	}
	l.mu.Unlock()

	out := []Event{} // none is an empty list, not null
	next, room := after, int64(scanBytes)
	for len(rest) > 0 {
		chunk := rest[:min(len(rest), scanChunk)]
		rest = rest[len(chunk):]
		var ok []bool
		if allowed != nil {
			var err error
			if ok, err = allowed(chunk); err != nil {
				return nil, "", err
			}
		}
		for i, e := range chunk {
			if allowed == nil || ok[i] {
				if room -= e.size(); len(out) == limit || room < 0 && len(out) > 0 {
					return out, strconv.FormatUint(next, 10), nil
				}
				out = append(out, e)
			}
			next = e.Seq
		}
	}
	return out, strconv.FormatUint(next, 10), nil
}

// writeSynced writes b to path through a temporary file, so a crash leaves
// the old or the new.
func writeSynced(path string, b []byte) error {
	tmp := path + ".tmp"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(b)
	if err == nil {
		err = f.Sync()
	}
	if err := errors.Join(err, f.Close()); err != nil {
		return fmt.Errorf("%s: %w", filepath.Base(path), err)
	}
	return os.Rename(tmp, path)
}

// syncDir makes a file made or renamed in dir last.
func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	return errors.Join(d.Sync(), d.Close())
}
