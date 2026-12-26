package store_test

import (
	"bytes"
	"context"
	"sync"
	"testing"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/store"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/store/storetest"
)

const keysTable = `CREATE TABLE keys (name TEXT PRIMARY KEY, value TEXT NOT NULL);`

// Replicas that ask for a key at once get one and the same.
func TestKeys(t *testing.T) {
	storetest.Run(t, ms(store.Migration{Version: 1, Name: "init", SQL: keysTable}), func(t *testing.T, e *storetest.Env) {
		ctx := t.Context()
		k := store.NewKeys(e.Open(t), "keys")
		got := make([][]byte, 6)
		var wg sync.WaitGroup
		for i := range got {
			wg.Go(func() {
				var err error
				if got[i], err = k.Get(ctx, "session", 32); err != nil || len(got[i]) != 32 {
					t.Errorf("%d bytes, %v", len(got[i]), err)
				}
			})
		}
		wg.Wait()
		for _, g := range got {
			if !bytes.Equal(g, got[0]) {
				t.Fatal("more than one key")
			}
		}
		if _, err := k.Get(ctx, "session", 16); err == nil {
			t.Error("a key of another length was taken")
		}
		if other, err := k.Get(ctx, "other", 32); err != nil || bytes.Equal(other, got[0]) {
			t.Errorf("another name's key: %v", err)
		}
		if err := k.Replace(ctx, "session", 32); err != nil {
			t.Fatal(err)
		}
		if now, err := k.Get(ctx, "session", 32); err != nil || bytes.Equal(now, got[0]) {
			t.Errorf("not replaced: %v", err)
		}
	})
}

// A command makes the store when there is none, and works beside the
// plugin that has it.
func TestUse(t *testing.T) {
	opts := store.Options{DataDir: t.TempDir(), Migrations: ms(store.Migration{Version: 1, Name: "init", SQL: keysTable})}
	put := func(name string) {
		t.Helper()
		err := store.Use(t.Context(), opts, func(db *store.DB) error {
			_, err := db.Exec(t.Context(), `INSERT INTO keys (name, value) VALUES (?, '')`, name)
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	put("before")
	db, err := store.Open(context.Background(), opts)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	put("beside")
	var n int
	if err := db.Row(t.Context(), `SELECT count(*) FROM keys`, nil, &n); err != nil || n != 2 {
		t.Errorf("%d rows, %v", n, err)
	}
}
