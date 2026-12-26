package main

import (
	"context"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/store"
)

const (
	// keepSent is how long a sent delivery is remembered: longer than the
	// hub keeps trying one.
	keepSent = 7 * 24 * time.Hour
	// sendingFor is how long one being sent is another replica's to finish:
	// longer than a send takes.
	sendingFor = 2 * time.Minute
)

// sentLog remembers which deliveries were sent, so a try whose answer was
// lost does not send again, and which are being sent now, by any replica.
type sentLog struct{ db *store.DB }

// begin marks id as being sent. It answers when it was sent before, or
// that it is being sent now.
func (l *sentLog) begin(ctx context.Context, id string, now time.Time) (at time.Time, busy bool, err error) {
	id = store.Text(id)
	err = l.db.Tx(ctx, func(tx *store.Tx) error {
		at, busy = time.Time{}, false
		n, err := tx.Exec(`INSERT INTO sent (id, at, until) VALUES (?, 0, ?) ON CONFLICT (id) DO UPDATE SET until = excluded.until WHERE sent.at = 0 AND sent.until < ?`,
			id, store.Nanos(now.Add(sendingFor)), store.Nanos(now))
		if err != nil || n == 1 {
			return err
		}
		var sent int64
		if err := tx.Row(`SELECT at FROM sent WHERE id = ?`, []any{id}, &sent); err != nil {
			return err
		}
		at, busy = store.Time(sent), sent == 0
		return nil
	})
	return at, busy, err
}

// failed lets id be tried again.
func (l *sentLog) failed(ctx context.Context, id string) error {
	_, err := l.db.Exec(ctx, `DELETE FROM sent WHERE id = ? AND at = 0`, store.Text(id))
	return err
}

// add remembers id as sent at, forgetting what is older than keepSent.
func (l *sentLog) add(ctx context.Context, id string, at time.Time) error {
	if _, err := l.db.Exec(ctx, `UPDATE sent SET at = ? WHERE id = ?`, store.Nanos(at), store.Text(id)); err != nil {
		return err
	}
	_, err := l.db.Exec(ctx, `DELETE FROM sent WHERE at > 0 AND at < ?`, store.Nanos(at.Add(-keepSent)))
	return err
}
