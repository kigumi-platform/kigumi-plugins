package main

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

func TestNormalizeUsername(t *testing.T) {
	got, err := normalizeUsername("Alice.B@Example-1")
	if err != nil || got != "alice.b@example-1" {
		t.Fatalf("got %q, %v", got, err)
	}
	for _, bad := range []string{"", "has space", "slash/x", strings.Repeat("a", 65), "ü"} {
		if _, err := normalizeUsername(bad); err == nil {
			t.Errorf("username %q accepted", bad)
		}
	}
	if _, err := normalizeUsername(strings.Repeat("a", 64)); err != nil {
		t.Errorf("64 chars rejected: %v", err)
	}
}

func TestParseGroups(t *testing.T) {
	got, err := parseGroups("dev, ops,dev")
	if err != nil || len(got) != 2 || got[0] != "dev" || got[1] != "ops" {
		t.Fatalf("got %v, %v", got, err)
	}
	if got, err := parseGroups(""); err != nil || len(got) != 0 {
		t.Fatalf("empty: %v, %v", got, err)
	}
	for _, bad := range []string{"UPPER", "a b", "a/b", strings.Repeat("g", 65)} {
		if _, err := parseGroups(bad); err == nil {
			t.Errorf("group %q accepted", bad)
		}
	}
}

func TestEnsureDataDirMode(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "a", "data")
	if err := ensureDataDir(dir); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(dir)
	if err != nil || st.Mode().Perm() != 0o700 {
		t.Fatalf("stat %v mode %v", err, st.Mode())
	}
}

func addUser(t *testing.T, dir, name string, groups ...string) {
	t.Helper()
	err := updateUsers(dir, func(f *userFile) error {
		f.Users = append(f.Users, User{Username: name, PasswordHash: "h-" + name, Groups: groups, CreatedAt: time.Unix(1700000000, 0).UTC()})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestStoreRoundTripAndMode(t *testing.T) {
	dir := t.TempDir()
	addUser(t, dir, "alice", "dev")
	f, err := readUsers(dir)
	if err != nil {
		t.Fatal(err)
	}
	if f.Version != 1 || len(f.Users) != 1 || f.Users[0].Username != "alice" || f.Users[0].Groups[0] != "dev" || f.Users[0].PasswordHash != "h-alice" {
		t.Fatalf("unexpected %+v", f)
	}
	st, err := os.Stat(filepath.Join(dir, "users.json"))
	if err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("users.json mode: %v %v", err, st.Mode())
	}
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if strings.Contains(e.Name(), "tmp") {
			t.Errorf("leftover temp file %s", e.Name())
		}
	}
}

func TestReadUsersMissingIsEmpty(t *testing.T) {
	f, err := readUsers(t.TempDir())
	if err != nil || len(f.Users) != 0 {
		t.Fatalf("%+v %v", f, err)
	}
}

func TestUpdateUsersErrorLeavesFileUntouched(t *testing.T) {
	dir := t.TempDir()
	addUser(t, dir, "alice")
	err := updateUsers(dir, func(f *userFile) error {
		f.Users = nil
		return os.ErrInvalid
	})
	if err == nil {
		t.Fatal("expected error")
	}
	f, _ := readUsers(dir)
	if len(f.Users) != 1 {
		t.Fatalf("file changed: %+v", f)
	}
}

func TestLockPreventsConcurrentWriters(t *testing.T) {
	dir := t.TempDir()
	lock, err := os.OpenFile(filepath.Join(dir, "users.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		addUser(t, dir, "bob")
		close(done)
	}()
	select {
	case <-done:
		t.Fatal("writer did not wait for the lock")
	case <-time.After(150 * time.Millisecond):
	}
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_UN); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("writer never acquired the lock")
	}
}

func TestConcurrentWritersLoseNothing(t *testing.T) {
	dir := t.TempDir()
	var wg sync.WaitGroup
	for _, n := range []string{"a", "b", "c", "d", "e"} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			addUser(t, dir, n)
		}()
	}
	wg.Wait()
	f, _ := readUsers(dir)
	if len(f.Users) != 5 {
		t.Fatalf("got %d users", len(f.Users))
	}
}

func TestStoreReloadsOnChange(t *testing.T) {
	dir := t.TempDir()
	clock := time.Unix(1000, 0)
	s := newStore(dir)
	s.now = func() time.Time { return clock }

	if _, ok := s.lookup("alice"); ok {
		t.Fatal("user found in empty store")
	}
	if s.count() != 0 {
		t.Fatal("expected no users")
	}
	addUser(t, dir, "alice", "dev")

	// Within the check interval the change is not noticed.
	if _, ok := s.lookup("alice"); ok {
		t.Fatal("reloaded before the interval elapsed")
	}
	clock = clock.Add(1100 * time.Millisecond)
	u, ok := s.lookup("alice")
	if !ok || u.Groups[0] != "dev" {
		t.Fatalf("not reloaded: %+v %v", u, ok)
	}

	// Remove the user: size changes, picked up after the interval.
	if err := updateUsers(dir, func(f *userFile) error { f.Users = nil; return nil }); err != nil {
		t.Fatal(err)
	}
	clock = clock.Add(1100 * time.Millisecond)
	if _, ok := s.lookup("alice"); ok {
		t.Fatal("removed user still present")
	}
}

func TestStoreKeepsOldDataOnCorruptFile(t *testing.T) {
	dir := t.TempDir()
	addUser(t, dir, "alice")
	clock := time.Unix(1000, 0)
	s := newStore(dir)
	s.now = func() time.Time { return clock }
	if _, ok := s.lookup("alice"); !ok {
		t.Fatal("alice missing")
	}
	if err := os.WriteFile(filepath.Join(dir, "users.json"), []byte("{not json, longer than before"), 0o600); err != nil {
		t.Fatal(err)
	}
	clock = clock.Add(2 * time.Second)
	if _, ok := s.lookup("alice"); !ok {
		t.Fatal("corrupt file dropped existing users")
	}
}
