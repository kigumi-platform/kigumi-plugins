package store

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"time"
)

// Keys keeps keys that every replica of a plugin shares, such as the one it
// signs a session's cookie with. A key is made when it is first asked for.
// Whoever reads the database has them, so a key that protects what is in
// the same database belongs in a file instead. The table is the plugin's:
//
//	CREATE TABLE keys (
//		name  TEXT PRIMARY KEY,
//		value TEXT NOT NULL
//	);
type Keys struct {
	db    *DB
	table string
}

// NewKeys keeps keys in table, a name in the plugin's code.
func NewKeys(db *DB, table string) *Keys { return &Keys{db: db, table: table} }

// Get answers the key name, n random bytes.
func (k *Keys) Get(ctx context.Context, name string, n int) ([]byte, error) {
	get := `SELECT value FROM ` + k.table + ` WHERE name = ?`
	var v string
	err := k.db.Row(ctx, get, []any{name}, &v)
	if errors.Is(err, ErrNoRows) {
		// Another replica may make it first: its key is then everyone's.
		if _, err = k.db.Exec(ctx, `INSERT INTO `+k.table+` (name, value) VALUES (?, ?) ON CONFLICT (name) DO NOTHING`, name, newKey(n)); err == nil {
			err = k.db.Row(ctx, get, []any{name}, &v)
		}
	}
	if err != nil {
		return nil, err
	}
	b, err := base64.StdEncoding.DecodeString(v)
	if err != nil || len(b) != n {
		return nil, fmt.Errorf("the key %q in the database is not one of %d bytes", name, n)
	}
	return b, nil
}

// Replace makes a new key name of n bytes: what the one before signed no
// longer counts.
func (k *Keys) Replace(ctx context.Context, name string, n int) error {
	_, err := k.db.Exec(ctx, `INSERT INTO `+k.table+` (name, value) VALUES (?, ?) ON CONFLICT (name) DO UPDATE SET value = excluded.value`, name, newKey(n))
	return err
}

func newKey(n int) string {
	b := make([]byte, n)
	rand.Read(b) // never fails; see crypto/rand
	return base64.StdEncoding.EncodeToString(b)
}

// Use opens the store for do, for a plugin's command that changes its
// records, such as adding a user. A running plugin has the SQLite file for
// itself: the store is then opened beside it. Otherwise it is opened as the
// plugin does, and made when there is none. Keep do short, with no waiting
// for a person in it, so a plugin that starts finds the file free.
func Use(ctx context.Context, opts Options, do func(*DB) error) error {
	until := time.Now().Add(connectTimeout)
	for {
		db, err := Open(ctx, opts)
		if errors.Is(err, ErrInUse) {
			beside := opts
			beside.Tool = true
			db, err = Open(ctx, beside)
			if err == nil && db.Err() != nil && time.Now().Before(until) {
				db.Close() // whoever has it is still making it
				time.Sleep(100 * time.Millisecond)
				continue
			}
		}
		if err != nil {
			return err
		}
		return errors.Join(do(db), db.Close())
	}
}
