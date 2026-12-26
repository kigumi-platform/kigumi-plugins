package store

import (
	"context"
	"maps"
	"slices"
	"strings"
	"sync"
)

// Mirror keeps in a table what one replica holds in memory while it leads:
// Load it when the lease is had, and Save it whole after each change. Only
// what changed is written, in one transaction, so a cursor and the work it
// stands for are kept together or not at all. The table is the plugin's:
//
//	CREATE TABLE state (
//		name  TEXT PRIMARY KEY,
//		value TEXT NOT NULL
//	);
type Mirror struct {
	db    *DB
	table string

	mu    sync.Mutex
	saved map[string]string
}

// NewMirror keeps state in table, a name in the plugin's code.
func NewMirror(db *DB, table string) *Mirror { return &Mirror{db: db, table: table} }

// Load reads all that is kept.
func (m *Mirror) Load(ctx context.Context) (map[string]string, error) {
	got := map[string]string{}
	err := m.db.Each(ctx, `SELECT name, value FROM `+m.table, nil, func(scan func(...any) error) error {
		var k, v string
		if err := scan(&k, &v); err != nil {
			return err
		}
		got[k] = v
		return nil
	})
	if err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.saved = maps.Clone(got)
	return got, nil
}

// Save makes the table hold exactly all. After an error nothing changed,
// and the next Save writes what this one could not.
func (m *Mirror) Save(ctx context.Context, all map[string]string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	want := make(map[string]string, len(all))
	put, gone := map[string]string{}, []string{}
	for k, v := range all {
		k, v = Text(k), Text(v)
		want[k] = v
		if old, ok := m.saved[k]; !ok || old != v {
			put[k] = v
		}
	}
	for k := range m.saved {
		if _, ok := want[k]; !ok {
			gone = append(gone, k)
		}
	}
	if len(put) == 0 && len(gone) == 0 {
		return nil
	}
	err := m.db.Tx(ctx, func(tx *Tx) error {
		for ks := range slices.Chunk(gone, 500) {
			args := make([]any, len(ks))
			for i, k := range ks {
				args[i] = k
			}
			if _, err := tx.Exec(`DELETE FROM `+m.table+` WHERE name IN (?`+strings.Repeat(`, ?`, len(ks)-1)+`)`, args...); err != nil {
				return err
			}
		}
		for k, v := range put {
			if _, err := tx.Exec(`INSERT INTO `+m.table+` (name, value) VALUES (?, ?) ON CONFLICT (name) DO UPDATE SET value = excluded.value`, k, v); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	m.saved = want
	return nil
}
