// Package sent remembers which deliveries a notification channel sent, in
// the plugin's store, so that a retry after a lost answer does not send
// again, and so that two replicas never send one delivery at once.
package sent

import (
	"context"
	"embed"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/store"
)

//go:embed migrations/*.sql
var files embed.FS

// Migrations are its table, to join with the plugin's own (store.Join).
var Migrations = store.Of("sent", store.MustLoad(files, "migrations"))

const (
	// Keep is how long a sent delivery is remembered: longer than
	// notify.v1's provider keeps trying one.
	Keep = 7 * 24 * time.Hour
	// Sending is how long one being sent is its sender's: longer than a
	// send takes. After a crash it can be tried again then.
	Sending = 2 * time.Minute
)

// Log is what was sent, and what is being sent now by any replica.
type Log struct{ db *store.DB }

// New makes a Log on db, opened with Migrations.
func New(db *store.DB) *Log { return &Log{db} }

// Begin marks id as being sent. It answers when it was sent before, or
// that it is being sent now; with neither, the caller sends it and calls
// Add, or Failed.
func (l *Log) Begin(ctx context.Context, id string, now time.Time) (at time.Time, busy bool, err error) {
	id = store.Text(id)
	err = l.db.Tx(ctx, func(tx *store.Tx) error {
		at, busy = time.Time{}, false
		n, err := tx.Exec(`INSERT INTO notify_sent (id, at, until) VALUES (?, 0, ?) ON CONFLICT (id) DO UPDATE SET until = excluded.until WHERE notify_sent.at = 0 AND notify_sent.until < ?`,
			id, store.Nanos(now.Add(Sending)), store.Nanos(now))
		if err != nil || n == 1 {
			return err
		}
		var sent int64
		if err := tx.Row(`SELECT at FROM notify_sent WHERE id = ?`, []any{id}, &sent); err != nil {
			return err
		}
		at, busy = store.Time(sent), sent == 0
		return nil
	})
	return at, busy, err
}

// Failed lets id be tried again at once. It runs also when ctx has ended.
func (l *Log) Failed(ctx context.Context, id string) error {
	_, err := l.db.Exec(context.WithoutCancel(ctx), `DELETE FROM notify_sent WHERE id = ? AND at = 0`, store.Text(id))
	return err
}

// Add remembers id as sent at, and forgets what is older than Keep. It runs
// also when ctx has ended.
func (l *Log) Add(ctx context.Context, id string, at time.Time) error {
	ctx = context.WithoutCancel(ctx)
	if _, err := l.db.Exec(ctx, `UPDATE notify_sent SET at = ? WHERE id = ?`, store.Nanos(at), store.Text(id)); err != nil {
		return err
	}
	_, err := l.db.Exec(ctx, `DELETE FROM notify_sent WHERE at > 0 AND at < ?`, store.Nanos(at.Add(-Keep)))
	return err
}
