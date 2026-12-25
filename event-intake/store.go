package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// keepFor is how long the plugin keeps what it took: event ids seen, for
// telling one sent again, and events, for subscribers that missed some.
const keepFor = 24 * time.Hour

// seen remembers events by source and id for keepFor, so the same event
// sent twice, such as by a tool trying again, is one event. It is saved to
// a file as it changes.
//
// More than one replica: seen and the log are the plugin's state on disk,
// behind these small types, so they can move to the shared store the
// multi-instance plan puts in core (Redis-protocol for seen, PostgreSQL for
// the log) without the intake changing.
type seen struct {
	path string
	now  func() time.Time

	mu   sync.Mutex
	keys map[string]time.Time
}

func openSeen(path string, now func() time.Time) (*seen, error) {
	s := &seen{path: path, now: now, keys: map[string]time.Time{}}
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(b, &s.keys); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return s, nil
}

func (s *seen) has(key string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	t, ok := s.keys[key]
	return ok && s.now().Sub(t) <= keepFor
}

// add records keys, dropping those older than keepFor, and saves them.
func (s *seen) add(keys ...string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	for k, t := range s.keys {
		if now.Sub(t) > keepFor {
			delete(s.keys, k)
		}
	}
	for _, k := range keys {
		s.keys[k] = now
	}
	return writeFileAtomic(s.path, s.keys)
}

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
}

// record is an event as the log keeps it, a line each, with its number.
type record struct {
	Seq uint64 `json:"seq"`
	event
}

// eventLog keeps the last keepFor of events, in memory and in a file of
// one per line, synced before an event is answered as taken: an accepted
// event is on disk. published is the number of the newest event core has
// taken, saved beside it, so events taken and not yet published are
// published after a restart.
type eventLog struct {
	path string
	now  func() time.Time

	mu        sync.Mutex
	events    []event
	seq       uint64 // the newest event's
	gone      uint64 // the newest dropped as too old; a cursor before it is gone
	published uint64
}

func openEventLog(path string, now func() time.Time) (*eventLog, error) {
	l := &eventLog{path: path, now: now}
	if b, err := os.ReadFile(path + ".published"); err == nil {
		l.published, _ = strconv.ParseUint(strings.TrimSpace(string(b)), 10, 64)
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return l, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64<<10), 16<<20)
	for sc.Scan() {
		var r record
		if json.Unmarshal(sc.Bytes(), &r) != nil || r.Seq <= l.seq {
			continue // a line cut short when the plugin stopped
		}
		r.event.seq = r.Seq
		l.events = append(l.events, r.event)
		l.seq = r.Seq
	}
	if l.published > l.seq {
		l.published = l.seq // a log restored from an older backup
	}
	l.prune()
	return l, sc.Err()
}

// append numbers evs, writes them and syncs, all or none.
func (l *eventLog) append(evs []event) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	var buf []byte
	for i := range evs {
		evs[i].seq = l.seq + uint64(i) + 1
		b, err := json.Marshal(record{evs[i].seq, evs[i]})
		if err != nil {
			return err
		}
		buf = append(append(buf, b...), '\n')
	}
	f, err := os.OpenFile(l.path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(buf)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	l.seq += uint64(len(evs))
	l.events = append(l.events, evs...)
	if l.prune() {
		if err := l.rewrite(); err != nil {
			return fmt.Errorf("events are kept, but older ones can't be dropped: %w", err)
		}
	}
	return nil
}

// unpublished answers up to n events core hasn't taken yet, oldest first.
func (l *eventLog) unpublished(n int) []event {
	l.mu.Lock()
	defer l.mu.Unlock()
	i := l.index(l.published + 1)
	return slices.Clone(l.events[i:min(i+n, len(l.events))])
}

// markPublished records that core took the events up to number seq.
func (l *eventLog) markPublished(seq uint64) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if seq <= l.published {
		return nil
	}
	l.published = seq
	return os.WriteFile(l.path+".published", []byte(strconv.FormatUint(seq, 10)), 0o600)
}

// backlog is how many events wait to be published.
func (l *eventLog) backlog() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.events) - l.index(l.published+1)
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

// prune drops events older than keepFor that core took; it reports whether
// it did. One core hasn't taken is kept however old, to be published yet.
func (l *eventLog) prune() bool {
	cut := l.now().Add(-keepFor)
	i := 0
	for i < len(l.events) && l.events[i].seq <= l.published && l.events[i].Time.Before(cut) {
		l.gone = l.events[i].seq
		i++
	}
	l.events = l.events[i:]
	return i > 0
}

func (l *eventLog) rewrite() error {
	tmp := l.path + ".tmp"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	w := bufio.NewWriter(f)
	for _, e := range l.events {
		b, _ := json.Marshal(record{e.seq, e})
		w.Write(append(b, '\n'))
	}
	if err := errors.Join(w.Flush(), f.Sync(), f.Close()); err != nil {
		return err
	}
	return os.Rename(tmp, l.path)
}

var (
	errGone      = errors.New("gone")
	errBadCursor = errors.New("bad cursor")
)

// scan calls keep with the events after cursor ("" for the oldest kept),
// in order, until keep has taken limit or there are no more; it answers
// the cursor to read on from: the last event looked at.
func (l *eventLog) scan(cursor string, limit int, keep func([]event) ([]event, error)) ([]event, string, error) {
	l.mu.Lock()
	l.prune()
	var after uint64
	if cursor != "" {
		n, err := strconv.ParseUint(cursor, 10, 64)
		if err != nil {
			l.mu.Unlock()
			return nil, "", errBadCursor
		}
		// A cursor past the newest event is of a log that started over,
		// such as one restored from an older backup: what came after it
		// can't be told, so it is gone too.
		if n < l.gone || n > l.seq {
			l.mu.Unlock()
			return nil, "", errGone
		}
		after = n
	}
	rest := slices.Clone(l.events[l.index(after+1):])
	newest := l.seq
	l.mu.Unlock()

	var out []event
	next := after
	for len(rest) > 0 && len(out) < limit {
		chunk := rest[:min(len(rest), limit-len(out))]
		rest = rest[len(chunk):]
		kept, err := keep(chunk)
		if err != nil {
			return nil, "", err
		}
		out = append(out, kept...)
		next = chunk[len(chunk)-1].seq
	}
	if cursor == "" && len(out) == 0 && len(rest) == 0 {
		next = newest
	}
	return out, strconv.FormatUint(next, 10), nil
}

func writeFileAtomic(path string, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
