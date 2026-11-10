package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func testStore(t *testing.T) (*store, *time.Time) {
	t.Helper()
	s, err := openStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return now }
	s.setKeys([]hmacKey{testKey("current")})
	return s, &now
}

func testKey(seed string) hmacKey {
	return newHMACKey([]byte(strings.Repeat(seed, 32)))
}

func rec(id, sub string, created time.Time, life time.Duration) *record {
	return &record{ID: id, Hint: "kgm_" + id, Owner: owner{Sub: sub, Groups: []string{}}, Created: created, Expires: created.Add(life)}
}

// add creates token "tok-<id>" for r.
func add(s *store, r *record, max int) error { return s.create(r, "tok-"+r.ID, max) }

func TestStorePersists(t *testing.T) {
	s, now := testStore(t)
	if err := add(s, rec("a", "user:default/alice", *now, time.Hour), 5); err != nil {
		t.Fatal(err)
	}
	if _, ok := s.use("tok-a"); !ok {
		t.Fatal("token not found")
	}
	if err := s.sweep(); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(s.path)
	if err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("file: %v %v", st.Mode(), err)
	}
	b, _ := os.ReadFile(s.path)
	if strings.Contains(string(b), "tok-a") || !strings.Contains(string(b), testKey("current").sum("tok-a")) {
		t.Errorf("file holds the token, or not its HMAC: %s", b)
	}
	again, err := openStore(filepath.Dir(s.path))
	if err != nil {
		t.Fatal(err)
	}
	again.now = s.now
	again.setKeys([]hmacKey{testKey("current")})
	r, ok := again.get("a")
	if !ok || !r.LastUsed.Equal(*now) {
		t.Errorf("reloaded %+v %v", r, ok)
	}
	if _, ok := again.use("tok-a"); !ok {
		t.Error("token not found after reload")
	}
}

func TestStoreUse(t *testing.T) {
	s, now := testStore(t)
	add(s, rec("a", "user:default/alice", *now, time.Hour), 5)
	if _, ok := s.use("tok-nope"); ok {
		t.Error("unknown hash found")
	}
	*now = now.Add(30 * time.Second)
	s.use("tok-a")
	*now = now.Add(20 * time.Second)
	if r, _ := s.use("tok-a"); !r.LastUsed.Equal(now.Add(-20 * time.Second)) {
		t.Errorf("last use %v written down within a minute", r.LastUsed)
	}
	*now = now.Add(time.Hour)
	if _, ok := s.use("tok-a"); ok {
		t.Error("expired token used")
	}
}

func TestStoreLimit(t *testing.T) {
	s, now := testStore(t)
	add(s, rec("a", "user:default/alice", *now, time.Hour), 2)
	add(s, rec("b", "user:default/alice", *now, 2*time.Hour), 2)
	if err := add(s, rec("c", "user:default/alice", *now, time.Hour), 2); !errors.Is(err, errTooMany) {
		t.Fatalf("third token: %v", err)
	}
	if err := add(s, rec("d", "user:default/bob", *now, time.Hour), 2); err != nil {
		t.Fatalf("another user's: %v", err)
	}
	*now = now.Add(time.Hour) // a expired: it no longer counts
	if err := add(s, rec("c", "user:default/alice", *now, time.Hour), 2); err != nil {
		t.Fatalf("after one expired: %v", err)
	}
}

func TestStoreSweepAndRefresh(t *testing.T) {
	s, now := testStore(t)
	add(s, rec("a", "user:default/alice", *now, time.Hour), 5)
	add(s, rec("b", "user:default/alice", *now, 90*24*time.Hour), 5)
	if err := s.refresh(owner{Sub: "user:default/alice", Name: "Alice", Groups: []string{"group:default/ops"}}); err != nil {
		t.Fatal(err)
	}
	if r, _ := s.get("b"); r.Owner.Name != "Alice" || r.Owner.Groups[0] != "group:default/ops" {
		t.Errorf("owner %+v", r.Owner)
	}
	*now = now.Add(keepExpired) // a expired, kept for now
	s.sweep()
	if _, ok := s.get("a"); !ok {
		t.Error("recently expired token deleted")
	}
	*now = now.Add(2 * time.Hour)
	s.sweep()
	if _, ok := s.get("a"); ok {
		t.Error("long-expired token kept")
	}
	if _, ok := s.get("b"); !ok {
		t.Error("token in force deleted")
	}
}

func TestStoreRejectsBadFile(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, tokensFileName), []byte(`{"version":2,"tokens":[]}`), 0o600)
	if _, err := openStore(dir); err == nil {
		t.Error("version 2 accepted")
	}
	os.WriteFile(filepath.Join(dir, tokensFileName), []byte(`{"version":1,"tokens":[{"id":"a","key":"k"}]}`), 0o600)
	if _, err := openStore(dir); err == nil {
		t.Error("token without hash accepted")
	}
}

func TestStoreKeys(t *testing.T) {
	s, now := testStore(t)
	add(s, rec("a", "user:default/alice", *now, time.Hour), 5)
	old := testKey("current")

	// Another key alone: the token cannot be found.
	s.setKeys([]hmacKey{testKey("other")})
	if _, ok := s.use("tok-a"); ok {
		t.Fatal("token found under another key")
	}

	// Rotated: still found, and moved to the new key on use.
	s.setKeys([]hmacKey{testKey("new"), old})
	if _, ok := s.use("tok-a"); !ok {
		t.Fatal("token under the previous key not found")
	}
	if r, _ := s.get("a"); r.Key != testKey("new").id || r.Hash != testKey("new").sum("tok-a") {
		t.Errorf("not moved to the new key: %+v", r)
	}
	s.setKeys([]hmacKey{testKey("new")})
	if _, ok := s.use("tok-a"); !ok {
		t.Error("moved token not found under the new key alone")
	}

	// A token from before keys moves to the current key on use.
	old2 := rec("p", "user:default/alice", *now, time.Hour)
	old2.Hash = plainHash("tok-p")
	s.byID["p"], s.byHash[old2.Hash] = old2, old2
	if _, ok := s.use("tok-p"); !ok {
		t.Fatal("plain-hashed token not found")
	}
	if r, _ := s.get("p"); r.Key != testKey("new").id || r.Hash != testKey("new").sum("tok-p") {
		t.Errorf("plain-hashed token not moved: %+v", r)
	}

	// No key: nothing is made or found.
	s.setKeys(nil)
	if err := add(s, rec("b", "user:default/alice", *now, time.Hour), 5); !errors.Is(err, errNoKey) {
		t.Errorf("made without a key: %v", err)
	}
	if _, ok := s.use("tok-a"); ok {
		t.Error("found without a key")
	}
}

func TestKeyFiles(t *testing.T) {
	dir := t.TempDir()
	k1, err := ensureKey(filepath.Join(dir, "k"))
	if err != nil {
		t.Fatal(err)
	}
	st, _ := os.Stat(filepath.Join(dir, "k"))
	if st.Mode().Perm() != 0o600 {
		t.Errorf("mode %v", st.Mode().Perm())
	}
	k2, _ := ensureKey(filepath.Join(dir, "k"))
	if k1.id != k2.id {
		t.Error("ensureKey made a second key")
	}
	os.WriteFile(filepath.Join(dir, "short"), []byte("  too short  \n"), 0o600)
	if _, err := readKey(filepath.Join(dir, "short")); err == nil {
		t.Error("short key accepted")
	}
	if _, err := readKey(filepath.Join(dir, "missing")); err == nil {
		t.Error("missing key accepted")
	}

	os.WriteFile(filepath.Join(dir, "a"), []byte(strings.Repeat("a", 64)+"\n"), 0o600)
	os.WriteFile(filepath.Join(dir, "b"), []byte(strings.Repeat("b", 64)), 0o600)
	keys, err := loadKeys(dir, &config{KeyFile: filepath.Join(dir, "a"), PreviousKeyFiles: []string{filepath.Join(dir, "b"), filepath.Join(dir, "a")}})
	if err != nil || len(keys) != 2 || keys[0].id != newHMACKey([]byte(strings.Repeat("a", 64))).id {
		t.Errorf("keys %v %v", keys, err)
	}
	if _, err := loadKeys(dir, &config{KeyFile: filepath.Join(dir, "missing")}); err == nil {
		t.Error("missing keyFile accepted")
	}
	keys, err = loadKeys(dir, &config{})
	if err != nil || len(keys) != 1 {
		t.Fatalf("default key: %v %v", keys, err)
	}
	if _, err := os.Stat(filepath.Join(dir, defaultKeyFile)); err != nil {
		t.Error("no key made in the data directory")
	}
}
