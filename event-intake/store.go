package main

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
	// keepFor is how long the plugin keeps what it took, for telling one
	// sent again and for subscribers that missed some: the day an event's
	// timestamp may lie back, and the little it may lie ahead, so none can
	// be sent again once it is forgotten.
	keepFor = maxAge + maxAhead
	// overhead is about what an event takes besides its data.
	overhead = 512
	// scanChunk is how many events listEvents checks the caller's
	// permission on at once, scanMost how many it looks at for one page and
	// scanBytes about how large a page is.
	scanChunk = 100
	scanMost  = 5000
	scanBytes = 1 << 20
)

// event is an event the plugin took, as listEvents answers it and as it
// is published.
type event struct {
	ID      string          `json:"id"`
	Type    string          `json:"type"`
	Source  string          `json:"source"`
	Subject string          `json:"subject"`
	Time    time.Time       `json:"time"`
	Data    json.RawMessage `json:"data"`
	seq     uint64
	key     string // what a duplicate is told by
	by      string // who sent it
}

func (e *event) size() int64 { return int64(len(e.Data) + overhead) }

// record is an event as the log keeps it, a line each, with its number.
type record struct {
	Seq uint64 `json:"seq"`
	Key string `json:"key"`
	By  string `json:"by"`
	event
}

// eventLog keeps the last keepFor of events, in memory and in a file of
// one per line, synced before an event is answered as taken: an accepted
// event is on disk. published is the number of the newest event core has
// taken, saved beside it, so events taken and not yet published are
// published after a restart. The events kept also tell which were sent
// before.
//
// More than one replica: the log is the plugin's state on disk, behind
// this small type, so it can move to the shared store the multi-instance
// plan puts in core without the intake changing.
type eventLog struct {
	path string
	now  func() time.Time

	mu        sync.Mutex
	events    []event
	keys      map[string]struct{} // the events' keys
	bytes     int64               // about what the events take
	byBytes   map[string]int64    // the same, for each sender
	size      int64               // the file's; what is past it is a write that failed
	seq       uint64              // the newest event's
	gone      uint64              // the newest dropped as too old; a cursor before it is gone
	published uint64
}

func openEventLog(path string, now func() time.Time) (*eventLog, error) {
	l := &eventLog{path: path, now: now, keys: map[string]struct{}{}, byBytes: map[string]int64{}}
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
		l.gone = l.events[0].seq - 1
	}
	if l.published > l.seq {
		l.seq, l.gone = l.published, l.published
	}
	l.prune()
	return l, nil
}

// read reads the file, and cuts off a last line that was only half written.
func (l *eventLog) read() error {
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
		rec.event.seq, rec.event.key, rec.event.by = rec.Seq, rec.Key, rec.By
		l.keep(rec.event)
	}
}

// keep adds e to the events in memory.
func (l *eventLog) keep(e event) {
	l.events = append(l.events, e)
	l.seq = e.seq
	l.keys[e.key] = struct{}{}
	l.bytes += e.size()
	l.byBytes[e.by] += e.size()
}

var (
	// errFull is the log at its limit, errSenderFull a sender at theirs.
	errFull       = errors.New("the events kept take all the room there is")
	errSenderFull = errors.New("the sender's events take all the room they may")
)

// append numbers evs, writes them and syncs, all or none, leaving out
// those sent before; it answers which it took. max is about how many bytes
// of events are kept in all, a quarter of them each sender's.
func (l *eventLog) append(evs []event, max int64) ([]bool, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.prune()
	taken := make([]bool, len(evs))
	batch := map[string]bool{}
	var add []event
	var buf []byte
	var total int64
	by := map[string]int64{}
	for i, e := range evs {
		if _, dup := l.keys[e.key]; dup || batch[e.key] {
			continue
		}
		batch[e.key], taken[i] = true, true
		e.seq = l.seq + uint64(len(add)) + 1
		b, err := json.Marshal(record{e.seq, e.key, e.by, e})
		if err != nil {
			return nil, err
		}
		buf = append(append(buf, b...), '\n')
		add = append(add, e)
		total += e.size()
		by[e.by] += e.size()
	}
	if len(add) == 0 {
		return taken, nil
	}
	if l.bytes+total > max {
		return nil, errFull
	}
	for who, n := range by {
		if l.byBytes[who]+n > max/4 {
			return nil, errSenderFull
		}
	}
	if err := l.write(buf); err != nil {
		return nil, err
	}
	for _, e := range add {
		l.keep(e)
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
func (l *eventLog) write(buf []byte) error {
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
func (l *eventLog) unpublished(n int, bytes int64) []event {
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
func (l *eventLog) markPublished(seq uint64) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if seq <= l.published {
		return nil
	}
	l.published = seq
	return writeSynced(l.path+".published", []byte(strconv.FormatUint(seq, 10)))
}

// backlog is how many events wait to be published.
func (l *eventLog) backlog() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.events) - l.index(l.published+1)
}

// kept is about how many bytes the events kept take.
func (l *eventLog) kept() int64 {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.bytes
}

// index is where the first event numbered seq or later is.
func (l *eventLog) index(seq uint64) int {
	i, _ := slices.BinarySearchFunc(l.events, seq, func(e event, s uint64) int {
		switch {
		case e.seq < s:
			return -1
		case e.seq > s:
			return 1
		}
		return 0
	})
	return i
}

// prune drops events older than keepFor that core took. One core hasn't
// taken is kept however old, to be published yet.
func (l *eventLog) prune() {
	cut := l.now().Add(-keepFor)
	i := 0
	for ; i < len(l.events) && l.events[i].seq <= l.published && l.events[i].Time.Before(cut); i++ {
		e := &l.events[i]
		l.gone = e.seq
		delete(l.keys, e.key)
		l.bytes -= e.size()
		if l.byBytes[e.by] -= e.size(); l.byBytes[e.by] <= 0 {
			delete(l.byBytes, e.by)
		}
	}
	clear(l.events[:i])
	l.events = l.events[i:]
}

// rewrite writes the file anew with the events kept.
func (l *eventLog) rewrite() error {
	tmp := l.path + ".tmp"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	w := bufio.NewWriter(f)
	var size int64
	for _, e := range l.events {
		b, err := json.Marshal(record{e.seq, e.key, e.by, e})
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
	errGone      = errors.New("gone")
	errBadCursor = errors.New("bad cursor")
)

// scan answers up to limit of the events after cursor ("" for the oldest
// kept) that allowed lets through, in order, and the cursor to read on
// from: the last event looked at. A page can end early, even empty, when
// it is large or few events are the caller's; there are no more only when
// the cursor stays the same.
func (l *eventLog) scan(cursor string, limit int, allowed func([]event) ([]bool, error)) ([]event, string, error) {
	l.mu.Lock()
	l.prune()
	var after uint64
	if cursor != "" {
		n, err := strconv.ParseUint(cursor, 10, 64)
		if err != nil {
			l.mu.Unlock()
			return nil, "", errBadCursor
		}
		// A cursor past the newest event is of a log that started over:
		// what came after it can't be told, so it is gone too.
		if n < l.gone || n > l.seq {
			l.mu.Unlock()
			return nil, "", errGone
		}
		after = n
	}
	i := l.index(after + 1)
	rest := slices.Clone(l.events[i:min(i+scanMost, len(l.events))])
	if cursor == "" && len(rest) == 0 {
		after = l.seq
	}
	l.mu.Unlock()

	var out []event
	next, room := after, int64(scanBytes)
	for len(rest) > 0 {
		chunk := rest[:min(len(rest), scanChunk)]
		rest = rest[len(chunk):]
		ok, err := allowed(chunk)
		if err != nil {
			return nil, "", err
		}
		for i, e := range chunk {
			if ok[i] {
				if room -= e.size(); len(out) == limit || room < 0 && len(out) > 0 {
					return out, strconv.FormatUint(next, 10), nil
				}
				out = append(out, e)
			}
			next = e.seq
		}
	}
	return out, strconv.FormatUint(next, 10), nil
}

func writeFileAtomic(path string, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return writeSynced(path, b)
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
