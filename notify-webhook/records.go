package main

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/store"
)

// What became of each subscription's latest events, for its Deliveries
// tab: the last maxRecords, and every dead letter for keepRecords, kept
// with its event so it can be tried again.

const (
	maxRecords   = 200
	maxExchanges = 50
	keepRecords  = 7 * 24 * time.Hour
)

// record is one event or resync done with.
type record struct {
	ID       string    `json:"id"`
	Type     string    `json:"type,omitempty"`
	Subject  string    `json:"subject,omitempty"`
	Resync   string    `json:"resync,omitempty"`
	Queued   time.Time `json:"queued"`
	At       time.Time `json:"at"`
	Attempts int       `json:"attempts"`
	Result   string    `json:"result"`
	// Status and Message are the endpoint's answer to the last try.
	Status  int    `json:"status,omitempty"`
	Message string `json:"message,omitempty"`
	// Dead is a dead letter, still to try again.
	Dead bool `json:"-"`
	// Exchange is the last try's request and answer, kept for the newest
	// maxExchanges records and dead letters.
	Exchange *exchange `json:"-"`
}

// records keeps every subscription's records.
type records struct {
	db  *store.DB
	now func() time.Time
}

func text(v any) (string, error) {
	b, err := json.Marshal(v)
	return store.Text(string(b)), err
}

// finish records what became of ref's queued item after attempts tries and
// takes it off the queue, both or neither. A subscription removed since is
// left alone.
func (r *records) finish(ctx context.Context, ref string, it item, o outcome, attempts int, at time.Time) error {
	rec := record{ID: it.ID, Resync: it.Resync, Queued: it.At, At: at, Attempts: attempts, Result: o.done, Status: o.res.status, Message: clip(o.res.message, 300)}
	if it.Event != nil {
		var ev struct{ Type, Subject string }
		_ = json.Unmarshal(it.Event, &ev)
		rec.Type, rec.Subject = ev.Type, ev.Subject
	}
	kept, x, dead := "", "", ""
	var err error
	if kept, err = text(rec); err != nil {
		return err
	}
	if o.res.exchange != nil {
		if x, err = text(o.res.exchange); err != nil {
			return err
		}
	}
	if o.done == resultDeadLettered {
		if dead, err = text(it); err != nil {
			return err
		}
	}
	return r.db.Tx(ctx, func(tx *store.Tx) error {
		n, err := tx.Exec(`UPDATE subscriptions SET next = next + 1 WHERE ref = ?`, ref)
		if err != nil || n == 0 {
			return err
		}
		if _, err := tx.Exec(`DELETE FROM queued WHERE subscription = ? AND seq = ?`, ref, it.Seq); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO deliveries (subscription, seq, id, at, record, exchange, item) SELECT ref, next - 1, ?, ?, ?, ?, ? FROM subscriptions WHERE ref = ?`,
			it.ID, store.Nanos(at), kept, x, dead, ref); err != nil {
			return err
		}
		// past is the newest record not among the latest n.
		const past = `(SELECT seq FROM deliveries WHERE subscription = ? ORDER BY seq DESC LIMIT 1 OFFSET ?)`
		if _, err := tx.Exec(`DELETE FROM deliveries WHERE subscription = ? AND (at < ? OR item = '' AND seq <= `+past+`)`, ref, store.Nanos(r.now().Add(-keepRecords)), ref, maxRecords); err != nil {
			return err
		}
		_, err = tx.Exec(`UPDATE deliveries SET exchange = '' WHERE subscription = ? AND exchange <> '' AND item = '' AND seq <= `+past, ref, ref, maxExchanges)
		return err
	})
}

const readRecord = `SELECT record, exchange, CASE WHEN item <> '' THEN 1 ELSE 0 END FROM deliveries WHERE subscription = ? AND at >= ?`

func scanRecord(scan func(...any) error) (rec record, err error) {
	var b, x string
	var dead int
	if err := scan(&b, &x, &dead); err != nil {
		return rec, err
	}
	if err := json.Unmarshal([]byte(b), &rec); err != nil {
		return rec, err
	}
	rec.Dead = dead == 1
	if x != "" {
		rec.Exchange = &exchange{}
		err = json.Unmarshal([]byte(x), rec.Exchange)
	}
	return rec, err
}

// list answers limit of ref's records after offset, newest first, how many
// there are, and how many are dead letters still to try again.
func (r *records) list(ctx context.Context, ref string, limit, offset int) (recs []record, total, dead int, err error) {
	cut := store.Nanos(r.now().Add(-keepRecords))
	if err := r.db.Row(ctx, `SELECT COUNT(*), COALESCE(SUM(CASE WHEN item <> '' THEN 1 ELSE 0 END), 0) FROM deliveries WHERE subscription = ? AND at >= ?`, []any{ref, cut}, &total, &dead); err != nil {
		return nil, 0, 0, err
	}
	err = r.db.Each(ctx, readRecord+` ORDER BY seq DESC LIMIT ? OFFSET ?`, []any{ref, cut, limit, offset}, func(scan func(...any) error) error {
		rec, err := scanRecord(scan)
		recs = append(recs, rec)
		return err
	})
	return recs, total, dead, err
}

// get answers ref's record id, the latest of one tried again.
func (r *records) get(ctx context.Context, ref, id string) (rec record, found bool, err error) {
	err = r.db.Each(ctx, readRecord+` AND id = ? ORDER BY seq DESC LIMIT 1`, []any{ref, store.Nanos(r.now().Add(-keepRecords)), id}, func(scan func(...any) error) (err error) {
		rec, err = scanRecord(scan)
		found = err == nil
		return err
	})
	return rec, found, err
}

var errNoDeadLetter = errors.New("no dead letter with that id")

// retry queues ref's dead letter id again, as of now, both or neither. It
// answers how many events a full queue dropped for it.
func (r *records) retry(ctx context.Context, ref, id string, now time.Time, maxItems int) (dropped int, err error) {
	err = r.db.Tx(ctx, func(tx *store.Tx) error {
		// Two people at once: the second waits here, then finds none.
		if _, err := tx.Exec(`UPDATE subscriptions SET next = next WHERE ref = ?`, ref); err != nil {
			return err
		}
		var seq int64
		var b, dead string
		err := tx.Row(`SELECT seq, record, item FROM deliveries WHERE subscription = ? AND id = ? AND item <> '' ORDER BY seq DESC LIMIT 1`, []any{ref, id}, &seq, &b, &dead)
		if errors.Is(err, store.ErrNoRows) {
			return errNoDeadLetter
		}
		if err != nil {
			return err
		}
		var rec record
		var it item
		if err := errors.Join(json.Unmarshal([]byte(b), &rec), json.Unmarshal([]byte(dead), &it)); err != nil {
			return err
		}
		rec.Result = resultRetried
		if b, err = text(rec); err != nil {
			return err
		}
		if _, err = tx.Exec(`UPDATE deliveries SET record = ?, item = '' WHERE subscription = ? AND seq = ?`, b, ref, seq); err != nil {
			return err
		}
		it.At = now // a fresh events.maxAge
		dropped, err = put(tx, ref, it, maxItems)
		return err
	})
	return dropped, err
}

// deadLetters counts every subscription's dead letters, for the metric.
func (r *records) deadLetters(ctx context.Context) (n int, err error) {
	err = r.db.Row(ctx, `SELECT COUNT(*) FROM deliveries WHERE item <> '' AND at >= ?`, []any{store.Nanos(r.now().Add(-keepRecords))}, &n)
	return n, err
}
