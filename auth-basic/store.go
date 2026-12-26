package main

import (
	"context"
	"embed"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"regexp"
	"strings"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/shortlived"
	records "kigumi.sadman.xyz/kigumi-plugins/sdk/go/store"
)

//go:embed migrations/*.sql
var migrationFiles embed.FS

var migrations = records.Join(records.MustLoad(migrationFiles, "migrations"), shortlived.Migrations)

var (
	usernameRE = regexp.MustCompile(`^[a-z0-9._@-]{1,64}$`)
	groupRE    = regexp.MustCompile(`^[a-z0-9._-]{1,64}$`)
)

// User is someone who signs in with a password.
type User struct {
	Username     string
	PasswordHash string
	Groups       []string
	CreatedAt    time.Time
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

// store keeps the users and the session key. It is read anew each time, so
// what the users command changes holds at once.
type store struct{ db *records.DB }

// users answers those of where, by name.
func (s *store) users(ctx context.Context, where string, args ...any) ([]User, error) {
	out := []User{}
	err := s.db.Each(ctx, `SELECT username, password_hash, in_groups, created FROM users `+where+` ORDER BY username`, args, func(scan func(...any) error) error {
		var (
			u      User
			groups string
			at     int64
		)
		if err := scan(&u.Username, &u.PasswordHash, &groups, &at); err != nil {
			return err
		}
		u.CreatedAt = records.Time(at)
		out = append(out, u)
		return json.Unmarshal([]byte(groups), &out[len(out)-1].Groups)
	})
	return out, err
}

func (s *store) list(ctx context.Context) ([]User, error) { return s.users(ctx, "") }

// lookup answers the user of username, and whether there is one.
func (s *store) lookup(ctx context.Context, username string) (User, bool, error) {
	us, err := s.users(ctx, `WHERE username = ?`, records.Text(strings.ToLower(username)))
	if err != nil || len(us) == 0 {
		return User{}, false, err
	}
	return us[0], true, nil
}

func (s *store) count(ctx context.Context) (n int, err error) {
	err = s.db.Row(ctx, `SELECT count(*) FROM users`, nil, &n)
	return n, err
}

func (s *store) add(ctx context.Context, u User) error {
	groups, err := groupsText(u.Groups)
	if err != nil {
		return err
	}
	_, err = s.db.Exec(ctx, `INSERT INTO users (username, password_hash, in_groups, created) VALUES (?, ?, ?, ?)`, u.Username, u.PasswordHash, groups, records.Nanos(u.CreatedAt))
	if records.IsConflict(err) {
		return errExists(u.Username)
	}
	return err
}

func (s *store) setPassword(ctx context.Context, username, hash string) error {
	return s.change(ctx, username, `UPDATE users SET password_hash = ? WHERE username = ?`, hash, username)
}

func (s *store) setGroups(ctx context.Context, username string, groups []string) error {
	text, err := groupsText(groups)
	if err != nil {
		return err
	}
	return s.change(ctx, username, `UPDATE users SET in_groups = ? WHERE username = ?`, text, username)
}

func (s *store) remove(ctx context.Context, username string) error {
	return s.change(ctx, username, `DELETE FROM users WHERE username = ?`, username)
}

func (s *store) change(ctx context.Context, username, q string, args ...any) error {
	n, err := s.db.Exec(ctx, q, args...)
	if err == nil && n == 0 {
		return errNoUser(username)
	}
	return err
}

func groupsText(groups []string) (string, error) {
	if groups == nil {
		groups = []string{}
	}
	b, err := json.Marshal(groups)
	return string(b), err
}

func errExists(name string) error { return fmt.Errorf("user %q already exists", name) }
func errNoUser(name string) error { return fmt.Errorf("user %q not found", name) }

const keyLen = 32

func (s *store) keys() *records.Keys { return records.NewKeys(s.db, "keys") }

// sessionKey is the key fingerprints are made with.
func (s *store) sessionKey(ctx context.Context) ([]byte, error) {
	return s.keys().Get(ctx, "session", keyLen)
}

// signOut makes a new session key, which ends every session.
func (s *store) signOut(ctx context.Context) error { return s.keys().Replace(ctx, "session", keyLen) }

// writeStoreError answers that the users can't be read now: core then
// refuses the request rather than take the person for nobody.
func writeStoreError(w http.ResponseWriter, r *http.Request, err error) {
	slog.WarnContext(r.Context(), "the users can't be read", "err", err)
	w.Header().Set("Retry-After", "5")
	writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": map[string]string{"code": "store_unavailable", "message": "the users can't be read now; try again shortly"}})
}
