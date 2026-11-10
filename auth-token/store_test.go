package main

import (
	"errors"
	"os"
	"path/filepath"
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
	return s, &now
}

func rec(id, sub string, created time.Time, life time.Duration) *record {
	return &record{ID: id, Hash: "h-" + id, Hint: "kgm_" + id, Owner: owner{Sub: sub, Groups: []string{}}, Created: created, Expires: created.Add(life)}
}

func TestStorePersists(t *testing.T) {
	s, now := testStore(t)
	if err := s.create(rec("a", "user:default/alice", *now, time.Hour), 5); err != nil {
		t.Fatal(err)
	}
	if _, ok := s.use("h-a"); !ok {
		t.Fatal("token not found")
	}
	if err := s.sweep(); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(s.path)
	if err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("file: %v %v", st.Mode(), err)
	}
	again, err := openStore(filepath.Dir(s.path))
	if err != nil {
		t.Fatal(err)
	}
	r, ok := again.get("a")
	if !ok || !r.LastUsed.Equal(*now) {
		t.Errorf("reloaded %+v %v", r, ok)
	}
}

func TestStoreUse(t *testing.T) {
	s, now := testStore(t)
	s.create(rec("a", "user:default/alice", *now, time.Hour), 5)
	if _, ok := s.use("nope"); ok {
		t.Error("unknown hash found")
	}
	*now = now.Add(30 * time.Second)
	s.use("h-a")
	*now = now.Add(20 * time.Second)
	if r, _ := s.use("h-a"); !r.LastUsed.Equal(now.Add(-20 * time.Second)) {
		t.Errorf("last use %v written down within a minute", r.LastUsed)
	}
	*now = now.Add(time.Hour)
	if _, ok := s.use("h-a"); ok {
		t.Error("expired token used")
	}
}

func TestStoreLimit(t *testing.T) {
	s, now := testStore(t)
	s.create(rec("a", "user:default/alice", *now, time.Hour), 2)
	s.create(rec("b", "user:default/alice", *now, 2*time.Hour), 2)
	if err := s.create(rec("c", "user:default/alice", *now, time.Hour), 2); !errors.Is(err, errTooMany) {
		t.Fatalf("third token: %v", err)
	}
	if err := s.create(rec("d", "user:default/bob", *now, time.Hour), 2); err != nil {
		t.Fatalf("another user's: %v", err)
	}
	*now = now.Add(time.Hour) // a expired: it no longer counts
	if err := s.create(rec("c", "user:default/alice", *now, time.Hour), 2); err != nil {
		t.Fatalf("after one expired: %v", err)
	}
}

func TestStoreSweepAndRefresh(t *testing.T) {
	s, now := testStore(t)
	s.create(rec("a", "user:default/alice", *now, time.Hour), 5)
	s.create(rec("b", "user:default/alice", *now, 90*24*time.Hour), 5)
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
	os.WriteFile(filepath.Join(dir, tokensFileName), []byte(`{"version":1,"tokens":[{"id":"a"}]}`), 0o600)
	if _, err := openStore(dir); err == nil {
		t.Error("token without hash accepted")
	}
}
