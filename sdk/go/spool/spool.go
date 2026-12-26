// Package spool keeps webhooks a plugin took in its store until they are
// worked on, so a plugin that stops loses none.
//
// Each lane, such as a git host, is worked on by itself, oldest first: a
// lane whose host is slow holds up no other. Within a lane, an item that
// has to wait (Later) holds up only those of its group, such as a
// repository, whose order matters. Any replica takes items; one at a time
// works on them, and another goes on when it stops.
//
//	var migrations = store.Join(own, spool.Migrations)
package spool

import (
	"context"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/store"
)

//go:embed migrations/*.sql
var files embed.FS

// Migrations make the spool's table, for store.Join.
var Migrations = store.Of("spool", store.MustLoad(files, "migrations"))

// Item is a webhook taken.
type Item struct {
	ID       string              `json:"id"`
	Lane     string              `json:"lane"`
	Source   string              `json:"source"` // such as direct or forwarded
	Received time.Time           `json:"received"`
	Header   map[string][]string `json:"header"`
	Body     []byte              `json:"body"`
	// Confirmed is an item the sender's own host confirmed.
	Confirmed bool `json:"confirmed,omitempty"`
}

// Spool keeps items in the plugin's store.
type Spool struct {
	db   *store.DB
	max  atomic.Int64
	last atomic.Int64  // the depth last read
	wake chan struct{} // an item was put here
}

// ErrFull is a spool at its limit: the sender is asked to try again.
var ErrFull = errors.New("spool full")

// Later is what work answers for an item that can't be worked on yet for a
// reason of its own: others go on, except those of its group. Any other
// error holds up the lane.
type Later struct{ Err error }

func (l *Later) Error() string { return l.Err.Error() }
func (l *Later) Unwrap() error { return l.Err }

// lookEvery is how often the working replica looks for items another took.
// On SQLite there is no other.
const lookEvery = 2 * time.Second

// New is the spool in db, for about max items at most.
func New(db *store.DB, max int) *Spool {
	sp := &Spool{db: db, wake: make(chan struct{}, 1)}
	sp.SetMax(max)
	return sp
}

// SetMax sets how many items it keeps.
func (sp *Spool) SetMax(n int) { sp.max.Store(int64(n)) }

// Depth is how many items wait, or waited when the store last could tell:
// for a metric.
func (sp *Spool) Depth() int {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	var n int64
	if sp.db.Row(ctx, `SELECT COUNT(*) FROM spool_items`, nil, &n) == nil {
		sp.last.Store(n)
	}
	return int(sp.last.Load())
}

// Full reports whether it takes no more now, for any replica's health.
func (sp *Spool) Full() bool { return int64(sp.Depth()) >= sp.max.Load() }

// Has reports whether the lane's item id waits.
func (sp *Spool) Has(ctx context.Context, lane, id string) (bool, error) {
	var n int
	err := sp.db.Row(ctx, `SELECT COUNT(*) FROM spool_items WHERE lane = ? AND id = ?`, []any{lane, id}, &n)
	return n > 0, err
}

// Put keeps it: once it answers nil, the item is worked on whatever stops.
// One that waits already is kept once.
func (sp *Spool) Put(ctx context.Context, it *Item) error {
	header, err := json.Marshal(it.Header)
	if err != nil {
		return err
	}
	body, confirmed := it.Body, 0
	if body == nil {
		body = []byte{}
	}
	if it.Confirmed {
		confirmed = 1
	}
	err = sp.db.Tx(ctx, func(tx *store.Tx) error {
		var n int64
		if err := tx.Row(`SELECT COUNT(*) FROM spool_items`, nil, &n); err != nil {
			return err
		}
		if n >= sp.max.Load() {
			return ErrFull
		}
		_, err := tx.Exec(`INSERT INTO spool_items (lane, id, source, received, header, body, confirmed) VALUES (?, ?, ?, ?, ?, ?, ?) ON CONFLICT (lane, id) DO NOTHING`,
			it.Lane, it.ID, it.Source, store.Nanos(it.Received), string(header), body, confirmed)
		return err
	})
	if err != nil {
		return err
	}
	select {
	case sp.wake <- struct{}{}:
	default:
	}
	return nil
}

// SafeID makes a sender's id short and plain: letters, digits, - and _.
func SafeID(id string) string {
	if len(id) > 200 {
		sum := sha256.Sum256([]byte(id))
		return hex.EncodeToString(sum[:])
	}
	return strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_' {
			return r
		}
		return '_'
	}, id)
}

// Work has every item worked on, while no other replica does, until ctx
// ends and what was being worked on has stopped. It lets go of each item
// once do answers nil; do may see one again after a crash. group is what an
// item belongs to within its lane.
func (sp *Spool) Work(ctx context.Context, group func(*Item) string, do func(context.Context, *Item) error) {
	sp.db.Lead(ctx, "spool", func(ctx context.Context) { sp.lead(ctx, group, do) })
}

// lead starts each lane's work once it has an item, and wakes it for more.
func (sp *Spool) lead(ctx context.Context, group func(*Item) string, do func(context.Context, *Item) error) {
	var wg sync.WaitGroup
	defer wg.Wait()
	every := lookEvery
	if sp.db.Engine() == store.SQLite {
		every = time.Minute
	}
	wakes := map[string]chan struct{}{}
	for {
		var lanes []string
		err := sp.db.Each(ctx, `SELECT DISTINCT lane FROM spool_items`, nil, func(scan func(...any) error) error {
			var l string
			err := scan(&l)
			lanes = append(lanes, l)
			return err
		})
		wait := every
		if err != nil {
			wait = lookEvery
		}
		for _, name := range lanes {
			if wakes[name] == nil {
				l := &lane{sp: sp, name: name, wake: make(chan struct{}, 1), waits: map[string]*waiting{}, group: group, do: do}
				wakes[name] = l.wake
				wg.Go(func() { l.work(ctx) })
			}
			select {
			case wakes[name] <- struct{}{}:
			default:
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-sp.wake:
		case <-time.After(wait):
		}
	}
}

// lane is a lane being worked on.
type lane struct {
	sp    *Spool
	name  string
	wake  chan struct{}
	waits map[string]*waiting // the items looked at, by id
	group func(*Item) string
	do    func(context.Context, *Item) error
}

// waiting is what is known of an item once it was looked at.
type waiting struct {
	group string
	next  time.Time
	tries int
}

func (l *lane) work(ctx context.Context) {
	backoff := time.Second
	for ctx.Err() == nil {
		wait, err := l.pass(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			slog.Warn("can't work on webhooks yet; trying again", "from", l.name, "err", err, "in", backoff)
			select {
			case <-ctx.Done():
			case <-time.After(backoff):
			}
			backoff = min(backoff*2, time.Minute)
			continue
		}
		backoff = time.Second
		select {
		case <-ctx.Done():
		case <-l.wake:
		case <-time.After(wait):
		}
	}
}

// pass works on the lane's items that can be, oldest first. It answers how
// long until one that waits is due, or the error that holds up the lane.
func (l *lane) pass(ctx context.Context) (time.Duration, error) {
	var ids []string
	if err := l.sp.db.Each(ctx, `SELECT id FROM spool_items WHERE lane = ? ORDER BY received, id`, []any{l.name}, func(scan func(...any) error) error {
		var id string
		err := scan(&id)
		ids = append(ids, id)
		return err
	}); err != nil {
		return 0, err
	}
	wait := time.Minute
	held := map[string]bool{}
	for _, id := range ids {
		if ctx.Err() != nil {
			return 0, ctx.Err()
		}
		w := l.waits[id]
		if w != nil && held[w.group] {
			continue
		}
		if w != nil {
			if left := time.Until(w.next); left > 0 {
				wait, held[w.group] = min(wait, left), true
				continue
			}
		}
		it, err := l.read(ctx, id)
		if errors.Is(err, store.ErrNoRows) {
			delete(l.waits, id)
			continue
		}
		if err != nil {
			return 0, err
		}
		if w == nil {
			w = &waiting{group: l.group(it)}
			if w.group == "" {
				w.group = "\x00" + id // of none, so it holds up none
			}
			l.waits[id] = w
			if held[w.group] {
				continue
			}
		}
		err = l.do(ctx, it)
		var later *Later
		switch {
		case err != nil && ctx.Err() != nil:
			return 0, ctx.Err()
		case errors.As(err, &later):
			pause := min(time.Second<<min(w.tries, 6), time.Minute)
			slog.Info("a webhook waits; trying again", "from", l.name, "delivery", id, "err", err, "in", pause)
			w.tries++
			w.next = time.Now().Add(pause)
			wait, held[w.group] = min(wait, pause), true
			continue
		case err != nil:
			return 0, err
		}
		// Done, so let go of also while stopping. When that fails it is
		// worked on again, which makes nothing twice.
		if _, err := l.sp.db.Exec(context.WithoutCancel(ctx), `DELETE FROM spool_items WHERE lane = ? AND id = ?`, l.name, id); err != nil {
			return 0, err
		}
		delete(l.waits, id)
	}
	return wait, nil
}

func (l *lane) read(ctx context.Context, id string) (*Item, error) {
	it := &Item{Lane: l.name, ID: id}
	var received, confirmed int64
	var header string
	if err := l.sp.db.Row(ctx, `SELECT source, received, header, body, confirmed FROM spool_items WHERE lane = ? AND id = ?`, []any{l.name, id},
		&it.Source, &received, &header, &it.Body, &confirmed); err != nil {
		return nil, err
	}
	it.Received, it.Confirmed = store.Time(received), confirmed != 0
	return it, json.Unmarshal([]byte(header), &it.Header)
}
