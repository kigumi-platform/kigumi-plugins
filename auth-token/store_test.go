package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	records "kigumi.sadman.xyz/kigumi-plugins/sdk/go/store"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/store/storetest"
)

// testDB is a database of its own in dir.
func testDB(t testing.TB, dir string) *records.DB {
	t.Helper()
	db, err := records.Open(context.Background(), records.Options{DataDir: dir, Migrations: migrations})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

// onBoth runs do with a store in SQLite, and one in PostgreSQL.
func onBoth(t *testing.T, do func(t *testing.T, s *store, now *time.Time)) {
	storetest.Run(t, migrations, func(t *testing.T, e *storetest.Env) {
		s, now := testStore(t, e.Open(t))
		do(t, s, now)
	})
}

func testStore(t *testing.T, db *records.DB) (*store, *time.Time) {
	t.Helper()
	s := newStore(db)
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return now }
	s.setKeys(t.Context(), []hmacKey{testKey("current")})
	return s, &now
}

func testKey(seed string) hmacKey {
	return newHMACKey([]byte(strings.Repeat(seed, 32)))
}

func rec(id, sub string, created time.Time, life time.Duration) *record {
	return &record{ID: id, Hint: "kgm_" + id, Owner: owner{Sub: sub}, Created: created, Expires: created.Add(life)}
}

// add creates token "tok-<id>" for r.
func add(t *testing.T, s *store, r *record, max int) error {
	_, err := s.create(t.Context(), r, "tok-"+r.ID, max, nil)
	return err
}

func TestStorePersists(t *testing.T) {
	storetest.Run(t, migrations, func(t *testing.T, e *storetest.Env) {
		db := e.Open(t)
		s, now := testStore(t, db)
		r := rec("a", "user:default/alice", *now, time.Hour)
		r.Scopes, r.Client = []string{"catalog"}, &tool{Kind: "cli", Host: "laptop"}
		if err := add(t, s, r, 5); err != nil {
			t.Fatal(err)
		}
		if _, err := s.use(t.Context(), "tok-a", client{IP: "192.0.2.1"}); err != nil {
			t.Fatal(err)
		}
		*now = now.Add(time.Minute)
		s.use(t.Context(), "tok-a", client{IP: "192.0.2.2"})
		// A replica sees the first use, and later ones once they are flushed.
		again, _ := testStore(t, db)
		again.now = s.now
		if got, err := again.get(t.Context(), "a"); err != nil || !got.LastUsed.Equal(now.Add(-time.Minute)) || got.LastFrom.IP != "192.0.2.1" {
			t.Errorf("before the flush: %+v %v", got, err)
		}
		if err := s.flush(t.Context()); err != nil || len(s.uses) != 0 {
			t.Fatal(err, s.uses)
		}
		got, err := again.get(t.Context(), "a")
		if err != nil || !got.LastUsed.Equal(*now) || got.LastFrom.IP != "192.0.2.2" || got.Client.Host != "laptop" || got.Scopes[0] != "catalog" || !got.Expires.Equal(r.Expires) {
			t.Errorf("kept %+v %v", got, err)
		}
		var kept string
		if err := db.Row(t.Context(), `SELECT hash || record FROM tokens`, nil, &kept); err != nil || strings.Contains(kept, "tok-a") || !strings.Contains(kept, testKey("current").sum("tok-a")) {
			t.Errorf("holds the token, or not its HMAC: %s %v", kept, err)
		}
	})
}

// Replicas that make someone's tokens at once keep to the limit.
func TestStoreLimitHolds(t *testing.T) {
	onBoth(t, func(t *testing.T, s *store, now *time.Time) {
		var wg sync.WaitGroup
		var made atomic.Int32
		for i := range 8 {
			wg.Go(func() {
				switch err := add(t, s, rec("t"+strconv.Itoa(i), "user:default/alice", *now, time.Hour), 3); {
				case err == nil:
					made.Add(1)
				case !errors.Is(err, errTooMany):
					t.Error(err)
				}
			})
		}
		wg.Wait()
		if made.Load() != 3 {
			t.Errorf("made %d", made.Load())
		}
	})
}

// Going unused ends a token, but not one a replica has just seen used.
func TestStoreUnused(t *testing.T) {
	onBoth(t, func(t *testing.T, s *store, now *time.Time) {
		s.setLimits(10*day, 90*day)
		add(t, s, rec("idle", "user:default/alice", *now, 60*day), 5)
		add(t, s, rec("busy", "user:default/alice", *now, 60*day), 5)
		add(t, s, rec("short", "user:default/alice", *now, day), 5)
		*now = now.Add(9 * day)
		s.use(t.Context(), "tok-busy", client{})
		*now = now.Add(2 * day)
		gone, err := s.sweep(t.Context())
		if err != nil || len(gone) != 1 || gone[0].ID != "idle" || !gone[0].Ended.Equal(gone[0].Created.Add(10*day)) {
			t.Fatalf("%+v %v", gone, err)
		}
		if r, _ := s.get(t.Context(), "short"); !r.Ended.IsZero() {
			t.Errorf("expired, not unused: %+v", r)
		}
		if gone, err := s.sweep(t.Context()); len(gone) != 0 || err != nil {
			t.Errorf("again: %v %v", gone, err)
		}
	})
}

func TestStoreUse(t *testing.T) {
	onBoth(t, func(t *testing.T, s *store, now *time.Time) {
		add(t, s, rec("a", "user:default/alice", *now, time.Hour), 5)
		if _, err := s.use(t.Context(), "tok-nope", client{}); err == nil {
			t.Error("unknown hash found")
		}
		*now = now.Truncate(time.Minute).Add(10 * time.Second)
		s.use(t.Context(), "tok-a", client{})
		minute := now.UTC().Truncate(time.Minute)
		*now = now.Add(20 * time.Second)
		if r, _ := s.use(t.Context(), "tok-a", client{}); !r.LastUsed.Equal(minute) || r.LastUsed.Location() != time.UTC {
			t.Errorf("last use %v, want %v: kept to the minute, in UTC", r.LastUsed, minute)
		}
		*now = now.Add(time.Minute)
		if r, _ := s.use(t.Context(), "tok-a", client{}); !r.LastUsed.Equal(minute.Add(time.Minute)) {
			t.Errorf("last use %v a minute later", r.LastUsed)
		}
		*now = now.Add(time.Hour)
		if _, err := s.use(t.Context(), "tok-a", client{}); err == nil {
			t.Error("expired token used")
		}
	})
}

func TestStoreLimit(t *testing.T) {
	onBoth(t, func(t *testing.T, s *store, now *time.Time) {
		add(t, s, rec("a", "user:default/alice", *now, time.Hour), 2)
		add(t, s, rec("b", "user:default/alice", *now, 2*time.Hour), 2)
		if err := add(t, s, rec("c", "user:default/alice", *now, time.Hour), 2); !errors.Is(err, errTooMany) {
			t.Fatalf("third token: %v", err)
		}
		if err := add(t, s, rec("d", "user:default/bob", *now, time.Hour), 2); err != nil {
			t.Fatalf("another user's: %v", err)
		}
		*now = now.Add(time.Hour) // a expired: it no longer counts
		if err := add(t, s, rec("c", "user:default/alice", *now, time.Hour), 2); err != nil {
			t.Fatalf("after one expired: %v", err)
		}
	})
}

func TestStoreSweepAndRefresh(t *testing.T) {
	onBoth(t, func(t *testing.T, s *store, now *time.Time) {
		add(t, s, rec("a", "user:default/alice", *now, time.Hour), 5)
		add(t, s, rec("b", "user:default/alice", *now, 90*24*time.Hour), 5)
		if err := s.refresh(t.Context(), owner{Sub: "user:default/alice", Name: "Alice"}); err != nil {
			t.Fatal(err)
		}
		if r, _ := s.get(t.Context(), "b"); r.Owner.Name != "Alice" {
			t.Errorf("owner %+v", r.Owner)
		}
		*now = now.Add(s.history) // a expired, kept for now
		s.sweep(t.Context())
		if _, err := s.get(t.Context(), "a"); err != nil {
			t.Error("recently expired token deleted")
		}
		*now = now.Add(2 * time.Hour)
		s.sweep(t.Context())
		if _, err := s.get(t.Context(), "a"); err == nil {
			t.Error("long-expired token kept")
		}
		if _, err := s.get(t.Context(), "b"); err != nil {
			t.Error("token in force deleted")
		}
	})
}

func TestStoreKeys(t *testing.T) {
	onBoth(t, func(t *testing.T, s *store, now *time.Time) {
		add(t, s, rec("a", "user:default/alice", *now, time.Hour), 5)
		old := testKey("current")

		// Another key alone: the token cannot be found.
		s.setKeys(t.Context(), []hmacKey{testKey("other")})
		if _, err := s.use(t.Context(), "tok-a", client{}); err == nil {
			t.Fatal("token found under another key")
		}

		// Rotated: still found, and moved to the new key on use.
		s.setKeys(t.Context(), []hmacKey{testKey("new"), old})
		if _, err := s.use(t.Context(), "tok-a", client{}); err != nil {
			t.Fatal("token under the previous key not found")
		}
		if r, _ := s.get(t.Context(), "a"); r.Key != testKey("new").id || r.Hash != testKey("new").sum("tok-a") {
			t.Errorf("not moved to the new key: %+v", r)
		}
		s.setKeys(t.Context(), []hmacKey{testKey("new")})
		if _, err := s.use(t.Context(), "tok-a", client{}); err != nil {
			t.Error("moved token not found under the new key alone")
		}

		// Under a key that comes after this one, as another replica already uses.
		add(t, s, rec("b", "user:default/alice", *now, time.Hour), 5)
		s.setKeys(t.Context(), []hmacKey{old, testKey("new")})
		if _, err := s.use(t.Context(), "tok-b", client{}); err != nil {
			t.Error("token under a newer key not found:", err)
		}

		// No key yet: nothing is made or found, nor said to be no token.
		s = newStore(s.db)
		if err := add(t, s, rec("c", "user:default/alice", *now, time.Hour), 5); !errors.Is(err, records.ErrUnavailable) {
			t.Errorf("made without a key: %v", err)
		}
		if _, err := s.use(t.Context(), "tok-a", client{}); !errors.Is(err, records.ErrUnavailable) {
			t.Errorf("found without a key: %v", err)
		}
	})
}

func TestKeyFiles(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "a"), []byte(strings.Repeat("a", 64)+"\n"), 0o600)
	os.WriteFile(filepath.Join(dir, "b"), []byte(strings.Repeat("b", 64)), 0o600)
	keys, err := loadKeys(dir, &config{KeyFile: filepath.Join(dir, "a"), PreviousKeyFiles: []string{filepath.Join(dir, "b"), filepath.Join(dir, "a")}})
	if err != nil || len(keys) != 2 || keys[0].id != newHMACKey([]byte(strings.Repeat("a", 64))).id {
		t.Errorf("keys %v %v", keys, err)
	}
	if _, err := loadKeys(dir, &config{KeyFile: filepath.Join(dir, "missing")}); err == nil {
		t.Error("missing keyFile accepted")
	}
	if _, err := loadKeys("", &config{}); err == nil {
		t.Error("no key and no data directory accepted")
	}
	keys, err = loadKeys(dir, &config{})
	if err != nil || len(keys) != 1 {
		t.Fatalf("default key: %v %v", keys, err)
	}
	if _, err := os.Stat(filepath.Join(dir, defaultKeyFile)); err != nil {
		t.Error("no key made in the data directory")
	}
}

// With the database away no token is taken for no one's: core hears 503.
func TestStoreDown(t *testing.T) {
	g := newRig(t)
	tok, id := g.create(alice, `{}`)
	db, err := records.Open(t.Context(), records.Options{URL: "postgres://127.0.0.1:1/none", Migrations: migrations})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	g.s.db, g.s.store.db = db, db
	for _, c := range []struct {
		method, path, body string
		as                 *who
	}{
		{"POST", "/_kigumi/cap/auth.v1/authenticate", `{"headers":{"Authorization":["Bearer ` + tok + `"]}}`, nil},
		{"GET", "/api/tokens/tokens", "", &alice},
		{"POST", "/api/tokens/tokens", `{}`, &alice},
		{"PATCH", "/api/tokens/tokens/" + id, `{"name":"x"}`, &alice},
		{"DELETE", "/api/tokens/tokens/" + id, "", &alice},
		{"DELETE", "/api/tokens/tokens?user=" + alice.sub, "", &alice},
		{"POST", "/api/tokens/tokens/lookup", `{"token":"` + tok + `"}`, &alice},
		{"POST", "/api/tokens/revoke", `{"tokens":["` + tok + `"]}`, nil},
	} {
		if rec := g.do(c.method, c.path, c.body, c.as, nil); rec.Code != 503 || !strings.Contains(rec.Body.String(), "store_unavailable") {
			t.Errorf("%s %s: %d %s", c.method, c.path, rec.Code, rec.Body)
		}
	}
	if rec := g.do("POST", "/_kigumi/cap/auth.v1/authenticate", `{"headers":{"Authorization":["Basic abc"]}}`, nil, nil); rec.Code != 200 {
		t.Errorf("not a token of its: %d", rec.Code)
	}
}

func TestTokenKeysCondition(t *testing.T) {
	g := newRig(t)
	g.create(alice, `{}`)
	g.s.checkKeys(t.Context())
	if c, _ := g.s.health.Get(tokenKeys); c.Status != "True" {
		t.Errorf("%+v", c)
	}
	g.s.store.setKeys(t.Context(), []hmacKey{testKey("other")})
	g.s.checkKeys(t.Context())
	if c, _ := g.s.health.Get(tokenKeys); c.Status != "False" {
		t.Errorf("%+v", c)
	}
}
