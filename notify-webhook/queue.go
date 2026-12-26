package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/store"
)

// Each subscription has a queue of its own in the store, so events heard
// are sent after a restart, or by another replica, and in the order heard.
// One replica sends (see exporter); any may add.

// item is one thing to send: an event as heard, or a resync.
type item struct {
	Seq int64     `json:"seq"`
	ID  string    `json:"id"` // the webhook-id and the CloudEvent's id
	At  time.Time `json:"at"` // when it was queued
	// Event is the event as core's hub gave it.
	Event json.RawMessage `json:"event,omitempty"`
	// Resync is why the receiver should read again what it keeps, for a
	// resync: gap, overflow, bulk, start or resume.
	Resync string `json:"resync,omitempty"`
}

// queues are the subscriptions' queues.
type queues struct{ db *store.DB }

// lock takes ref's row, made when it is new, and a number of it.
func lock(tx *store.Tx, ref string) (seq int64, err error) {
	if _, err := tx.Exec(`INSERT INTO subscriptions (ref, next, suspended) VALUES (?, 2, -1) ON CONFLICT (ref) DO UPDATE SET next = subscriptions.next + 1`, ref); err != nil {
		return 0, err
	}
	err = tx.Row(`SELECT next - 1 FROM subscriptions WHERE ref = ?`, []any{ref}, &seq)
	return seq, err
}

// add queues an event, or a resync. A queue past maxItems drops its oldest
// events and puts a resync first, which tells the receiver to read again
// what it missed. A resync is not queued twice in a row.
func (q *queues) add(ctx context.Context, ref string, it item, maxItems int) (dropped int, err error) {
	err = q.db.Tx(ctx, func(tx *store.Tx) (err error) {
		dropped, err = put(tx, ref, it, maxItems)
		return err
	})
	return dropped, err
}

// put is add in a transaction.
func put(tx *store.Tx, ref string, it item, maxItems int) (dropped int, err error) {
	seq, err := lock(tx, ref)
	if err != nil {
		return 0, err
	}
	if it.Resync != "" {
		var last string
		err := tx.Row(`SELECT resync FROM queued WHERE subscription = ? ORDER BY seq DESC LIMIT 1`, []any{ref}, &last)
		if err == nil && last != "" {
			return 0, nil
		}
		if err != nil && !errors.Is(err, store.ErrNoRows) {
			return 0, err
		}
	}
	write := func(seq int64, it item) error {
		_, err := tx.Exec(`INSERT INTO queued (subscription, seq, id, at, event, resync) VALUES (?, ?, ?, ?, ?, ?)`,
			ref, seq, it.ID, store.Nanos(it.At), store.Text(string(it.Event)), it.Resync)
		return err
	}
	if err := write(seq, it); err != nil {
		return 0, err
	}
	var n int
	if err := tx.Row(`SELECT COUNT(*) FROM queued WHERE subscription = ?`, []any{ref}, &n); err != nil {
		return 0, err
	}
	over := n - maxItems
	if over <= 0 {
		return 0, nil
	}
	var first int64
	var why string
	if err := tx.Row(`SELECT seq, resync FROM queued WHERE subscription = ? ORDER BY seq LIMIT 1`, []any{ref}, &first, &why); err != nil {
		return 0, err
	}
	// A resync that is first already stays; else one takes the oldest
	// event's place, so one more goes.
	from := first + 1
	if why == "" {
		from, over = first, over+1
	}
	var upTo int64
	if err := tx.Row(`SELECT seq FROM queued WHERE subscription = ? AND seq >= ? ORDER BY seq LIMIT 1 OFFSET ?`, []any{ref, from, over - 1}, &upTo); err != nil {
		return 0, err
	}
	if err := tx.Row(`SELECT COUNT(*) FROM queued WHERE subscription = ? AND seq >= ? AND seq <= ? AND resync = ''`, []any{ref, from, upTo}, &dropped); err != nil {
		return 0, err
	}
	if _, err := tx.Exec(`DELETE FROM queued WHERE subscription = ? AND seq >= ? AND seq <= ?`, ref, from, upTo); err != nil {
		return 0, err
	}
	if why != "" {
		return dropped, nil
	}
	return dropped, write(first, item{ID: newID(), At: it.At, Resync: "overflow"})
}

// head is ref's oldest item, if any.
func (q *queues) head(ctx context.Context, ref string) (it item, ok bool, err error) {
	var at int64
	var event string
	err = q.db.Row(ctx, `SELECT seq, id, at, event, resync FROM queued WHERE subscription = ? ORDER BY seq LIMIT 1`, []any{ref}, &it.Seq, &it.ID, &at, &event, &it.Resync)
	if errors.Is(err, store.ErrNoRows) {
		return item{}, false, nil
	}
	if err != nil {
		return item{}, false, err
	}
	it.At = store.Time(at)
	if event != "" {
		it.Event = json.RawMessage(event)
	}
	return it, true, nil
}

// clear drops every item of ref, as when the subscription is suspended.
func (q *queues) clear(ctx context.Context, ref string) error {
	_, err := q.db.Exec(ctx, `DELETE FROM queued WHERE subscription = ?`, ref)
	return err
}

// depth is how many items wait, ref's or with "" everyone's, and when the
// oldest was queued.
func (q *queues) depth(ctx context.Context, ref string) (int, time.Time, error) {
	var n int
	var at int64
	err := q.db.Row(ctx, `SELECT COUNT(*), COALESCE(MIN(at), 0) FROM queued WHERE ? = '' OR subscription = ?`, []any{ref, ref}, &n, &at)
	return n, store.Time(at), err
}

// waiting are the subscriptions with something to send.
func (q *queues) waiting(ctx context.Context) ([]string, error) {
	var refs []string
	err := q.db.Each(ctx, `SELECT DISTINCT subscription FROM queued`, nil, func(scan func(...any) error) error {
		var ref string
		err := scan(&ref)
		refs = append(refs, ref)
		return err
	})
	return refs, err
}

// known are the subscriptions there were, and whether each was suspended:
// 0, 1, or -1 for one only queued for yet.
func (q *queues) known(ctx context.Context) (map[string]int, error) {
	out := map[string]int{}
	err := q.db.Each(ctx, `SELECT ref, suspended FROM subscriptions`, nil, func(scan func(...any) error) error {
		var ref string
		var s int
		err := scan(&ref, &s)
		out[ref] = s
		return err
	})
	return out, err
}

// seen records whether ref is suspended.
func (q *queues) seen(ctx context.Context, ref string, suspended bool) error {
	s := 0
	if suspended {
		s = 1
	}
	_, err := q.db.Exec(ctx, `INSERT INTO subscriptions (ref, next, suspended) VALUES (?, 1, ?) ON CONFLICT (ref) DO UPDATE SET suspended = excluded.suspended`, ref, s)
	return err
}

// forget drops all that is kept of a removed subscription.
func (q *queues) forget(ctx context.Context, ref string) error {
	return q.db.Tx(ctx, func(tx *store.Tx) error {
		for _, stmt := range []string{`DELETE FROM subscriptions WHERE ref = ?`, `DELETE FROM queued WHERE subscription = ?`, `DELETE FROM deliveries WHERE subscription = ?`} {
			if _, err := tx.Exec(stmt, ref); err != nil {
				return err
			}
		}
		return nil
	})
}

// recall and remember keep a value of the exporter's by name.
func (q *queues) recall(ctx context.Context, name string) (v string, err error) {
	err = q.db.Row(ctx, `SELECT value FROM heard WHERE name = ?`, []any{name}, &v)
	if errors.Is(err, store.ErrNoRows) {
		err = nil
	}
	return v, err
}

func (q *queues) remember(ctx context.Context, name, v string) error {
	_, err := q.db.Exec(ctx, `INSERT INTO heard (name, value) VALUES (?, ?) ON CONFLICT (name) DO UPDATE SET value = excluded.value`, name, v)
	return err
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
