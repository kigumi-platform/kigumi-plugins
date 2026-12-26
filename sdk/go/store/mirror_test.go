package store_test

import (
	"fmt"
	"maps"
	"testing"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/store"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/store/storetest"
)

func TestMirror(t *testing.T) {
	ms := []store.Migration{{Version: 1, Name: "init", SQL: `CREATE TABLE state (name TEXT PRIMARY KEY, value TEXT NOT NULL)`}}
	storetest.Run(t, ms, func(t *testing.T, e *storetest.Env) {
		db := e.Open(t)
		ctx := t.Context()
		many := map[string]string{"nul": "a\x00b"}
		for i := range 1200 {
			many[fmt.Sprint("n", i)] = "x"
		}
		m := store.NewMirror(db, "state")
		if got, err := m.Load(ctx); err != nil || len(got) != 0 {
			t.Fatal(got, err)
		}
		for _, all := range []map[string]string{{"a": "1", "b": "2"}, {"b": "3", "c": "4"}, many, {"last": "1"}} {
			if err := m.Save(ctx, all); err != nil {
				t.Fatal(err)
			}
			want := maps.Clone(all)
			for k, v := range want {
				want[k] = store.Text(v)
			}
			if got, err := store.NewMirror(db, "state").Load(ctx); err != nil || !maps.Equal(got, want) {
				t.Errorf("%d kept of %d, %v", len(got), len(want), err)
			}
		}
		// Only what changed is written.
		if _, err := db.Exec(ctx, `UPDATE state SET value = 'other'`); err != nil {
			t.Fatal(err)
		}
		if err := m.Save(ctx, map[string]string{"last": "1", "new": "2"}); err != nil {
			t.Fatal(err)
		}
		if got, _ := m.Load(ctx); got["last"] != "other" || got["new"] != "2" {
			t.Errorf("%v", got)
		}
		// What a failed save could not write, the next one does.
		if _, err := db.Exec(ctx, `ALTER TABLE state RENAME TO away`); err != nil {
			t.Fatal(err)
		}
		if err := m.Save(ctx, map[string]string{"kept": "1"}); err == nil {
			t.Fatal("saved without a table")
		}
		if _, err := db.Exec(ctx, `ALTER TABLE away RENAME TO state`); err != nil {
			t.Fatal(err)
		}
		if err := m.Save(ctx, map[string]string{"kept": "1"}); err != nil {
			t.Fatal(err)
		}
		if got, _ := m.Load(ctx); !maps.Equal(got, map[string]string{"kept": "1"}) {
			t.Errorf("%v", got)
		}
	})
}
