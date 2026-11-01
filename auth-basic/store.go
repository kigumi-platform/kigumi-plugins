package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	usersFileName = "users.json"
	lockFileName  = "users.lock"
	usersVersion  = 1
	reloadEvery   = time.Second
)

var (
	usernameRE = regexp.MustCompile(`^[a-z0-9._@-]{1,64}$`)
	groupRE    = regexp.MustCompile(`^[a-z0-9._-]{1,64}$`)
)

// User is one entry in users.json.
type User struct {
	Username     string    `json:"username"`
	PasswordHash string    `json:"passwordHash"`
	Groups       []string  `json:"groups"`
	CreatedAt    time.Time `json:"createdAt"`
}

type userFile struct {
	Version int    `json:"version"`
	Users   []User `json:"users"`
}

// normalizeUsername lowercases name and validates it.
func normalizeUsername(name string) (string, error) {
	n := strings.ToLower(name)
	if !usernameRE.MatchString(n) {
		return "", fmt.Errorf("invalid username %q: use 1-64 characters from a-z 0-9 . _ @ -", name)
	}
	return n, nil
}

// parseGroups parses a comma-separated group list. The empty string means no groups.
func parseGroups(s string) ([]string, error) {
	groups := []string{}
	seen := map[string]bool{}
	for _, g := range strings.Split(s, ",") {
		g = strings.TrimSpace(g)
		if g == "" {
			continue
		}
		if !groupRE.MatchString(g) {
			return nil, fmt.Errorf("invalid group %q: use 1-64 characters from a-z 0-9 . _ -", g)
		}
		if !seen[g] {
			seen[g] = true
			groups = append(groups, g)
		}
	}
	return groups, nil
}

// ensureDataDir creates the data directory (mode 0700) if it is missing.
func ensureDataDir(dir string) error {
	return os.MkdirAll(dir, 0o700)
}

// readUsers reads users.json. A missing file is an empty user list.
func readUsers(dir string) (*userFile, error) {
	b, err := os.ReadFile(filepath.Join(dir, usersFileName))
	if errors.Is(err, fs.ErrNotExist) {
		return &userFile{Version: usersVersion}, nil
	}
	if err != nil {
		return nil, err
	}
	var f userFile
	if err := json.Unmarshal(b, &f); err != nil {
		return nil, fmt.Errorf("parse %s: %w", usersFileName, err)
	}
	if f.Version != usersVersion {
		return nil, fmt.Errorf("%s: unsupported version %d", usersFileName, f.Version)
	}
	return &f, nil
}

// updateUsers applies fn to users.json under an exclusive lock and writes the
// result atomically (temp file, fsync, rename). If fn fails nothing is written.
func updateUsers(dir string, fn func(*userFile) error) error {
	if err := ensureDataDir(dir); err != nil {
		return err
	}
	lock, err := os.OpenFile(filepath.Join(dir, lockFileName), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		return fmt.Errorf("lock %s: %w", lockFileName, err)
	}
	defer syscall.Flock(int(lock.Fd()), syscall.LOCK_UN)

	f, err := readUsers(dir)
	if err != nil {
		return err
	}
	if err := fn(f); err != nil {
		return err
	}
	f.Version = usersVersion
	if f.Users == nil {
		f.Users = []User{}
	}
	b, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(filepath.Join(dir, usersFileName), b, 0o600)
}

func writeFileAtomic(path string, data []byte, mode os.FileMode) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".tmp-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	ok := false
	defer func() {
		if !ok {
			tmp.Close()
			os.Remove(name)
		}
	}()
	if err := tmp.Chmod(mode); err != nil {
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		return err
	}
	if err := tmp.Sync(); err != nil {
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(name, path); err != nil {
		return err
	}
	ok = true
	if d, err := os.Open(filepath.Dir(path)); err == nil {
		d.Sync()
		d.Close()
	}
	return nil
}

// store is the server's read-only, auto-reloading view of users.json.
type store struct {
	dir      string
	now      func() time.Time // injectable in tests
	interval time.Duration

	mu        sync.Mutex
	users     map[string]User
	modTime   time.Time
	size      int64
	loaded    bool // a stat result (possibly "missing") has been recorded
	lastCheck time.Time
}

func newStore(dir string) *store {
	return &store{dir: dir, now: time.Now, interval: reloadEvery, users: map[string]User{}}
}

// refresh reloads users.json if its mtime or size changed. Called with s.mu held.
// It checks at most once per interval. A corrupt file keeps the previous users.
func (s *store) refresh() {
	now := s.now()
	if s.loaded && now.Sub(s.lastCheck) < s.interval {
		return
	}
	s.lastCheck = now
	st, err := os.Stat(filepath.Join(s.dir, usersFileName))
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			if !s.loaded || !s.modTime.IsZero() {
				s.users = map[string]User{}
				s.modTime, s.size = time.Time{}, 0
			}
		} else {
			slog.Error("stat users file", "err", err)
		}
		s.loaded = true
		return
	}
	if s.loaded && st.ModTime().Equal(s.modTime) && st.Size() == s.size {
		return
	}
	f, err := readUsers(s.dir)
	s.loaded = true
	s.modTime, s.size = st.ModTime(), st.Size()
	if err != nil {
		slog.Error("reload users, keeping previous list", "err", err)
		return
	}
	m := make(map[string]User, len(f.Users))
	for _, u := range f.Users {
		m[u.Username] = u
	}
	s.users = m
}

func (s *store) lookup(username string) (User, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.refresh()
	u, ok := s.users[strings.ToLower(username)]
	return u, ok
}

func (s *store) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.refresh()
	return len(s.users)
}
