package main

import (
	"bufio"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// keepFor is how long the plugin keeps what it took: deliveries seen, for
// telling one sent again, and events, for subscribers that missed some.
const keepFor = 24 * time.Hour

// delivery is a webhook taken and not yet made into an event: kept on
// disk until it is, so a plugin that stops loses none.
type delivery struct {
	ID       string              `json:"id"`
	Host     string              `json:"host"`
	Source   string              `json:"source"` // direct or forwarded
	Received time.Time           `json:"received"`
	Header   map[string][]string `json:"header"`
	Body     []byte              `json:"body"`
	// Confirmed is a forwarded change the host confirmed already.
	Confirmed bool `json:"confirmed,omitempty"`
	file      string
}

// keptHeaders are the headers kept with a delivery, never the signature
// or a token.
var keptHeaders = []string{"X-Github-Event", "X-Github-Delivery", "X-Gitlab-Event", "X-Gitlab-Event-Uuid", "X-Gitea-Event", "X-Gitea-Delivery",
	"X-Event-Key", "X-Request-Uuid", "X-Request-Id", "Content-Type"}

// spool keeps deliveries in a directory, one file each, written whole
// before the host is answered.
type spool struct {
	dir string
	max int

	mu    sync.Mutex
	count int
}

func openSpool(dir string, max int) (*spool, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	sp := &spool{dir: dir, max: max}
	names, err := sp.names()
	sp.count = len(names)
	return sp, err
}

// errSpoolFull is a spool at its limit: the host is asked to try again.
var errSpoolFull = errors.New("spool full")

// put writes d durably: to a temporary file, synced, then renamed.
func (sp *spool) put(d *delivery) error {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	if sp.count >= sp.max {
		return errSpoolFull
	}
	b, err := json.Marshal(d)
	if err != nil {
		return err
	}
	name := fmt.Sprintf("%020d-%s.json", d.Received.UnixNano(), d.ID)
	tmp := filepath.Join(sp.dir, "."+name)
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(b)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp, filepath.Join(sp.dir, name))
	}
	if err != nil {
		os.Remove(tmp)
		return err
	}
	if dir, err := os.Open(sp.dir); err == nil {
		dir.Sync()
		dir.Close()
	}
	sp.count++
	return nil
}

func (sp *spool) names() ([]string, error) {
	entries, err := os.ReadDir(sp.dir)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, e := range entries {
		if n := e.Name(); !strings.HasPrefix(n, ".") && strings.HasSuffix(n, ".json") {
			out = append(out, n)
		}
	}
	sort.Strings(out)
	return out, nil
}

// next is the oldest delivery, nil when there is none. A file that cannot
// be read is set aside, never tried for ever.
func (sp *spool) next() (*delivery, error) {
	names, err := sp.names()
	if err != nil || len(names) == 0 {
		return nil, err
	}
	path := filepath.Join(sp.dir, names[0])
	b, err := os.ReadFile(path)
	var d delivery
	if err == nil {
		err = json.Unmarshal(b, &d)
	}
	if err != nil {
		os.Rename(path, filepath.Join(sp.dir, ".bad-"+names[0]))
		sp.mu.Lock()
		sp.count--
		sp.mu.Unlock()
		return nil, fmt.Errorf("delivery %s cannot be read, set aside: %w", names[0], err)
	}
	d.file = path
	return &d, nil
}

func (sp *spool) done(d *delivery) {
	if os.Remove(d.file) == nil {
		sp.mu.Lock()
		sp.count--
		sp.mu.Unlock()
	}
}

func (sp *spool) depth() int {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	return sp.count
}

// seen remembers deliveries and changes for keepFor, so the same change
// heard twice, sent again by the host or both straight and forwarded, is
// one change. It is saved to a file as it changes.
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

// add records keys, and reports whether any was seen already.
func (s *seen) add(keys ...string) (dup bool, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	for k, t := range s.keys {
		if now.Sub(t) > keepFor {
			delete(s.keys, k)
		}
	}
	for _, k := range keys {
		if _, ok := s.keys[k]; ok && k != "" {
			dup = true
		}
	}
	if dup {
		return true, nil
	}
	for _, k := range keys {
		if k != "" {
			s.keys[k] = now
		}
	}
	return false, writeFileAtomic(s.path, s.keys)
}

// has reports whether key was seen.
func (s *seen) has(key string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	t, ok := s.keys[key]
	return ok && s.now().Sub(t) <= keepFor
}

// event is a published event, as listEvents answers it.
type event struct {
	ID      string    `json:"id"`
	Type    string    `json:"type"`
	Time    time.Time `json:"time"`
	Subject string    `json:"subject,omitempty"`
	Data    change    `json:"data"`
	seq     uint64
}

// eventLog keeps the last keepFor of events, in memory and in a file of
// one per line, for listEvents.
type eventLog struct {
	path string
	now  func() time.Time

	mu     sync.Mutex
	events []event
	seq    uint64 // the newest event's
	gone   uint64 // the newest dropped as too old; a cursor before it is gone
}

func openEventLog(path string, now func() time.Time) (*eventLog, error) {
	l := &eventLog{path: path, now: now}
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
		var line record
		if json.Unmarshal(sc.Bytes(), &line) != nil {
			continue // a line cut short when the plugin stopped
		}
		e := line.event()
		if e.seq <= l.seq {
			// A line of a log written without its sequence number keeps
			// its place after the line before it.
			e.seq = l.seq + 1
		}
		l.events = append(l.events, e)
		l.seq = e.seq
	}
	l.prune()
	return l, sc.Err()
}

// record is an event as the log keeps it, a line each: the event's own
// fields and its sequence number. event's MarshalJSON writes the contract's
// Event, without seq, so a record has fields of its own.
type record struct {
	Seq     uint64    `json:"seq"`
	ID      string    `json:"id"`
	Type    string    `json:"type"`
	Time    time.Time `json:"time"`
	Subject string    `json:"subject,omitempty"`
	Data    change    `json:"data"`
}

func recordOf(e event) record {
	return record{e.seq, e.ID, e.Type, e.Time, e.Subject, e.Data}
}

func (r record) event() event {
	return event{ID: r.ID, Type: r.Type, Time: r.Time, Subject: r.Subject, Data: r.Data, seq: r.Seq}
}

// append adds e and writes it.
func (l *eventLog) append(e event) (event, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.seq++
	e.seq = l.seq
	b, err := json.Marshal(recordOf(e))
	if err != nil {
		return e, err
	}
	f, err := os.OpenFile(l.path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return e, err
	}
	_, err = f.Write(append(b, '\n'))
	if err == nil {
		err = f.Sync()
	}
	f.Close()
	l.events = append(l.events, e)
	if pruned := l.prune(); pruned {
		err = errors.Join(err, l.rewrite())
	}
	return e, err
}

// prune drops events older than keepFor; it reports whether it did.
func (l *eventLog) prune() bool {
	cut := l.now().Add(-keepFor)
	i := 0
	for i < len(l.events) && l.events[i].Time.Before(cut) {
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
		b, _ := json.Marshal(recordOf(e))
		w.Write(append(b, '\n'))
	}
	err = errors.Join(w.Flush(), f.Sync(), f.Close())
	if err != nil {
		return err
	}
	return os.Rename(tmp, l.path)
}

// errGone is a cursor past the kept window.
var errGone = errors.New("gone")

// list answers up to limit events after cursor ("" for the oldest kept),
// with the cursor to read on from.
func (l *eventLog) list(cursor string, limit int) ([]event, string, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.prune()
	var after uint64
	if cursor != "" {
		n, err := strconv.ParseUint(cursor, 10, 64)
		if err != nil {
			return nil, "", fmt.Errorf("bad cursor")
		}
		// A cursor past the newest event is of a log that started over,
		// such as one restored from an older backup: what came after it
		// can't be told, so it is gone too.
		if n < l.gone || n > l.seq {
			return nil, "", errGone
		}
		after = n
	}
	i, _ := slices.BinarySearchFunc(l.events, after+1, func(e event, s uint64) int {
		switch {
		case e.seq < s:
			return -1
		case e.seq > s:
			return 1
		}
		return 0
	})
	out := l.events[i:min(i+limit, len(l.events))]
	next := after
	if len(out) > 0 {
		next = out[len(out)-1].seq
	} else if cursor == "" {
		next = l.seq
	}
	return slices.Clone(out), strconv.FormatUint(next, 10), nil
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

func newID() string {
	b := make([]byte, 12)
	rand.Read(b)
	return hex.EncodeToString(b)
}
