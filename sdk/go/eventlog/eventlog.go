// Package eventlog keeps the events a plugin made in its store until core
// has taken them, and for a while after: for a plugin that took them from a
// tool with a promise to deliver them, answers them to subscribers that
// missed some (a contract's listEvents), and must tell one sent again. Any
// replica adds and lists events; one at a time publishes them.
//
//	var migrations = store.Join(own, eventlog.Migrations)
//
//	log := eventlog.New(db, 24*time.Hour, time.Now)
//	taken, err := log.Append(ctx, []eventlog.Event{ev}, eventlog.Limits{Bytes: 256 << 20})
//	go log.Publish(ctx, publisher, eventlog.PublishOptions{})
//	page, next, err := log.List(ctx, cursor, 100, nil)
package eventlog

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/store"
)

//go:embed migrations/*.sql
var files embed.FS

// Migrations make the log's tables, for store.Join.
var Migrations = store.Of("eventlog", store.MustLoad(files, "migrations"))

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

// Log keeps the last events in the plugin's store: an event Append took is
// there for good. It also keeps how far core has them, so events taken and
// not yet published are published after a restart, or by another replica.
type Log struct {
	db   *store.DB
	keep time.Duration
	now  func() time.Time
	wake chan struct{} // there is something to publish here

	backlog, bytes atomic.Int64 // as last read
}

// New is the log in db, keeping each event for keep after its Time, and
// until core has taken it.
func New(db *store.DB, keep time.Duration, now func() time.Time) *Log {
	return &Log{db: db, keep: keep, now: now, wake: make(chan struct{}, 1)}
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

// state is the log's one row.
type state struct{ seq, gone, published, bytes int64 }

const readState = `SELECT seq, gone, published, bytes FROM eventlog_state WHERE one = 1`

func (l *Log) state(ctx context.Context) (st state, err error) {
	err = l.db.Row(ctx, readState, nil, &st.seq, &st.gone, &st.published, &st.bytes)
	return st, err
}

// change runs do on the log's state, which no other writer has meanwhile,
// and saves it.
func (l *Log) change(ctx context.Context, do func(*store.Tx, *state) error) error {
	return l.db.Tx(ctx, func(tx *store.Tx) error {
		// The lock; then the state, as the writer before left it.
		if _, err := tx.Exec(`UPDATE eventlog_state SET seq = seq WHERE one = 1`); err != nil {
			return err
		}
		var st state
		if err := tx.Row(readState, nil, &st.seq, &st.gone, &st.published, &st.bytes); err != nil {
			return err
		}
		if err := do(tx, &st); err != nil {
			return err
		}
		_, err := tx.Exec(`UPDATE eventlog_state SET seq = ?, gone = ?, published = ?, bytes = ? WHERE one = 1`, st.seq, st.gone, st.published, st.bytes)
		return err
	})
}

// Append numbers evs and keeps them, all or none, leaving out those sent
// before; it answers which it took.
func (l *Log) Append(ctx context.Context, evs []Event, max Limits) ([]bool, error) {
	evs = slices.Clone(evs)
	for i := range evs {
		e := &evs[i]
		for _, f := range []*string{&e.ID, &e.Type, &e.Source, &e.Subject, &e.Key, &e.Origin, &e.By} {
			*f = store.Text(*f)
		}
		e.Data = json.RawMessage(store.Text(string(e.Data)))
	}
	var taken []bool
	added := false
	err := l.change(ctx, func(tx *store.Tx, st *state) error {
		taken, added = make([]bool, len(evs)), false // it can run again
		if err := l.prune(tx, st); err != nil {
			return err
		}
		sent, err := sentBefore(tx, evs)
		if err != nil {
			return err
		}
		var total int64
		by := map[string]int64{}
		for i, e := range evs {
			if e.Key != "" && sent[e.Key] {
				continue
			}
			sent[e.Key], taken[i], added = true, true, true
			total += e.size()
			by[e.By] += e.size()
		}
		if !added {
			return nil
		}
		for max.DropOldest && max.Bytes > 0 && st.bytes+total > max.Bytes {
			n, err := l.drop(tx, st, func(seq, _, _ int64) bool { return seq <= st.published && st.bytes+total > max.Bytes })
			if err != nil {
				return err
			}
			if n == 0 {
				break
			}
		}
		if max.Bytes > 0 && st.bytes+total > max.Bytes {
			return ErrFull
		}
		for who, n := range by {
			var has int64
			if err := tx.Row(`SELECT bytes FROM eventlog_senders WHERE sender = ?`, []any{who}, &has); err != nil && !errors.Is(err, store.ErrNoRows) {
				return err
			}
			if max.Each > 0 && has+n > max.Each {
				return ErrSenderFull
			}
			if _, err := tx.Exec(`INSERT INTO eventlog_senders (sender, bytes) VALUES (?, ?) ON CONFLICT (sender) DO UPDATE SET bytes = eventlog_senders.bytes + excluded.bytes`, who, n); err != nil {
				return err
			}
		}
		for i, e := range evs {
			if !taken[i] {
				continue
			}
			st.seq++
			data := string(e.Data)
			if data == "" {
				data = "null"
			}
			if _, err := tx.Exec(`INSERT INTO eventlog_events (seq, id, type, source, subject, time, data, sent_as, origin, sender, size) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
				st.seq, e.ID, e.Type, e.Source, e.Subject, store.Nanos(e.Time), data, e.Key, e.Origin, e.By, e.size()); err != nil {
				return err
			}
		}
		st.bytes += total
		return nil
	})
	if err != nil {
		return nil, err
	}
	if added {
		select {
		case l.wake <- struct{}{}:
		default:
		}
	}
	return taken, nil
}

// sentBefore is which of evs' keys are kept.
func sentBefore(tx *store.Tx, evs []Event) (map[string]bool, error) {
	sent := map[string]bool{}
	var keys []any
	ask := func() error {
		if len(keys) == 0 {
			return nil
		}
		err := tx.Each(`SELECT sent_as FROM eventlog_events WHERE sent_as <> '' AND sent_as IN (?`+strings.Repeat(", ?", len(keys)-1)+`)`, keys, func(scan func(...any) error) error {
			var k string
			err := scan(&k)
			sent[k] = true
			return err
		})
		keys = keys[:0]
		return err
	}
	for _, e := range evs {
		if e.Key == "" {
			continue
		}
		if keys = append(keys, e.Key); len(keys) == 200 {
			if err := ask(); err != nil {
				return nil, err
			}
		}
	}
	return sent, ask()
}

// prune drops events older than keep that core took. One core hasn't
// taken is kept however old, to be published yet.
func (l *Log) prune(tx *store.Tx, st *state) error {
	cut := l.now().Add(-l.keep).UnixNano()
	for {
		n, err := l.drop(tx, st, func(seq, at, _ int64) bool { return seq <= st.published && at < cut })
		if err != nil || n < dropMost {
			return err
		}
	}
}

// dropMost is how many events are dropped at once.
const dropMost = 500

// drop drops the oldest events for as long as each may be, up to dropMost,
// and answers how many. may sees the state without those before.
func (l *Log) drop(tx *store.Tx, st *state, may func(seq, at, size int64) bool) (int, error) {
	n, more := 0, true
	by := map[string]int64{}
	// Most often the oldest stays, so it is looked at alone first.
	for _, most := range []int{1, dropMost - 1} {
		if err := tx.Each(`SELECT seq, time, sender, size FROM eventlog_events WHERE seq > ? ORDER BY seq LIMIT ?`, []any{st.gone, most}, func(scan func(...any) error) error {
			var seq, at, size int64
			var who string
			if err := scan(&seq, &at, &who, &size); err != nil {
				return err
			}
			if more = more && may(seq, at, size); more {
				st.gone, n = seq, n+1
				st.bytes -= size
				by[who] += size
			}
			return nil
		}); err != nil {
			return 0, err
		}
		if !more {
			break
		}
	}
	if n == 0 {
		return 0, nil
	}
	if _, err := tx.Exec(`DELETE FROM eventlog_events WHERE seq <= ?`, st.gone); err != nil {
		return 0, err
	}
	for who, size := range by {
		if _, err := tx.Exec(`UPDATE eventlog_senders SET bytes = bytes - ? WHERE sender = ?`, size, who); err != nil {
			return 0, err
		}
	}
	_, err := tx.Exec(`DELETE FROM eventlog_senders WHERE bytes <= 0`)
	return n, err
}

// read answers up to n events after number seq, in order.
func (l *Log) read(ctx context.Context, seq int64, n int) ([]Event, error) {
	var out []Event
	err := l.db.Each(ctx, `SELECT seq, id, type, source, subject, time, data, sent_as, origin, sender FROM eventlog_events WHERE seq > ? ORDER BY seq LIMIT ?`, []any{seq, n}, func(scan func(...any) error) error {
		var e Event
		var at int64
		var data string
		if err := scan(&e.Seq, &e.ID, &e.Type, &e.Source, &e.Subject, &at, &data, &e.Key, &e.Origin, &e.By); err != nil {
			return err
		}
		e.Time, e.Data = store.Time(at), json.RawMessage(data)
		out = append(out, e)
		return nil
	})
	return out, err
}

// unpublished answers the oldest events core hasn't taken yet: up to n, of
// about bytes in all, and at least one when there is one.
func (l *Log) unpublished(ctx context.Context, n int, bytes int64) ([]Event, error) {
	st, err := l.state(ctx)
	if err != nil || st.seq == st.published {
		return nil, err
	}
	evs, err := l.read(ctx, st.published, n)
	for i := range evs {
		if bytes -= evs[i].size(); bytes < 0 && i > 0 {
			return evs[:i], err
		}
	}
	return evs, err
}

// markPublished records that core took the events up to number seq.
func (l *Log) markPublished(ctx context.Context, seq uint64) error {
	_, err := l.db.Exec(ctx, `UPDATE eventlog_state SET published = ? WHERE one = 1 AND published < ?`, int64(seq), int64(seq))
	return err
}

// HasKey reports whether an event with that key is kept.
func (l *Log) HasKey(ctx context.Context, key string) (bool, error) {
	return l.has(ctx, `SELECT COUNT(*) FROM eventlog_events WHERE sent_as <> '' AND sent_as = ?`, key)
}

// HasOrigin reports whether an event made from origin is kept.
func (l *Log) HasOrigin(ctx context.Context, origin string) (bool, error) {
	return l.has(ctx, `SELECT COUNT(*) FROM eventlog_events WHERE origin <> '' AND origin = ?`, origin)
}

func (l *Log) has(ctx context.Context, q, arg string) (bool, error) {
	var n int
	err := l.db.Row(ctx, q, []any{store.Text(arg)}, &n)
	return n > 0, err
}

// Backlog is how many events wait to be published, and Bytes about how
// many bytes the events kept take, or did when the store last could tell:
// for metrics.
func (l *Log) Backlog() int { l.look(); return int(l.backlog.Load()) }
func (l *Log) Bytes() int64 { l.look(); return l.bytes.Load() }

func (l *Log) look() {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if st, err := l.state(ctx); err == nil {
		l.backlog.Store(st.seq - st.published)
		l.bytes.Store(st.bytes)
	}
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
func (l *Log) List(ctx context.Context, cursor string, limit int, allowed func([]Event) ([]bool, error)) ([]Event, string, error) {
	after := int64(-1)
	if cursor != "" {
		n, err := strconv.ParseInt(cursor, 10, 64)
		if err != nil || n < 0 {
			return nil, "", ErrBadCursor
		}
		after = n
	}
	st, err := l.state(ctx)
	if err != nil {
		return nil, "", err
	}
	if after < 0 {
		after = st.gone
	}
	// A cursor past the newest event is of a log that started over: what
	// came after it can't be told, so it is gone too.
	if after < st.gone || after > st.seq {
		return nil, "", ErrGone
	}
	out := []Event{} // none is an empty list, not null
	next, room := after, int64(scanBytes)
	cut := l.now().Add(-l.keep)
	for looked := 0; looked < scanMost; {
		chunk, err := l.read(ctx, next, scanChunk)
		if err != nil {
			return nil, "", err
		}
		// Events dropped since are not skipped in silence.
		if st, err = l.state(ctx); err != nil {
			return nil, "", err
		}
		if st.gone > next {
			if cursor == "" && looked == 0 {
				next = st.gone
				continue
			}
			return nil, "", ErrGone
		}
		// Those past their time go with the next Append; until then they
		// are not shown, and a reader behind them is told so.
		old := 0
		for old < len(chunk) && int64(chunk[old].Seq) <= st.published && chunk[old].Time.Before(cut) {
			old++
		}
		if old > 0 {
			if cursor != "" && looked == 0 {
				return nil, "", ErrGone
			}
			next, chunk = int64(chunk[old-1].Seq), chunk[old:]
			if len(chunk) == 0 {
				continue
			}
		}
		if len(chunk) == 0 {
			break
		}
		looked += len(chunk)
		var ok []bool
		if allowed != nil {
			if ok, err = allowed(chunk); err != nil {
				return nil, "", err
			}
		}
		for i, e := range chunk {
			if allowed == nil || ok[i] {
				if room -= e.size(); len(out) == limit || room < 0 && len(out) > 0 {
					return out, strconv.FormatInt(next, 10), nil
				}
				out = append(out, e)
			}
			next = int64(e.Seq)
		}
	}
	return out, strconv.FormatInt(next, 10), nil
}
