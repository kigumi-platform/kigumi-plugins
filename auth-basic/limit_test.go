package main

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/shortlived"
	records "kigumi.sadman.xyz/kigumi-plugins/sdk/go/store"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/store/storetest"
)

// twoReplicas runs f with limiters of two replicas, which with SQLite are
// one.
func twoReplicas(t *testing.T, f func(t *testing.T, a, b *limiter, now *time.Time)) {
	storetest.Run(t, migrations, func(t *testing.T, e *storetest.Env) {
		now := time.Unix(1000, 0)
		db := e.Open(t)
		a := newLimiter(db, "user", maxFailures, lockDuration)
		if e.Engine == records.Postgres {
			db = e.Open(t)
		}
		b := newLimiter(db, "user", maxFailures, lockDuration)
		for _, l := range []*limiter{a, b} {
			l.failures.SetNow(func() time.Time { return now })
		}
		f(t, a, b, &now)
	})
}

func fail(t *testing.T, l *limiter, key string) {
	t.Helper()
	a, ok, err := l.begin(t.Context(), key)
	if err != nil || !ok {
		t.Fatal(ok, err)
	}
	if err := a.failed(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func locked(t *testing.T, l *limiter, key string) bool {
	t.Helper()
	a, ok, err := l.begin(t.Context(), key)
	if err != nil {
		t.Fatal(err)
	}
	a.end(t.Context())
	return !ok
}

func TestLimiter(t *testing.T) {
	twoReplicas(t, func(t *testing.T, a, b *limiter, now *time.Time) {
		both := []*limiter{a, b}
		for i := range 4 {
			fail(t, both[i%2], "alice")
			if locked(t, a, "alice") {
				t.Fatalf("locked after %d failures", i+1)
			}
		}
		fail(t, a, "alice")
		if !locked(t, a, "alice") || !locked(t, b, "alice") {
			t.Fatal("not locked at both after 5 failures")
		}
		if locked(t, b, "bob") {
			t.Fatal("other user locked")
		}
		*now = now.Add(59 * time.Second)
		if !locked(t, b, "alice") {
			t.Fatal("lock ended early")
		}
		*now = now.Add(2 * time.Second)
		if locked(t, a, "alice") {
			t.Fatal("lock did not end after 1 minute")
		}

		for range 4 {
			fail(t, a, "carol")
		}
		*now = now.Add(16 * time.Minute)
		fail(t, b, "carol") // the old four are outside the window
		if locked(t, b, "carol") {
			t.Fatal("locked on failures spread beyond 15 minutes")
		}

		for range 3 {
			fail(t, a, "carol")
		}
		if a, ok, err := b.begin(t.Context(), "carol"); !ok || err != nil {
			t.Fatal(ok, err)
		} else {
			a.succeeded(t.Context())
		}
		fail(t, a, "carol")
		if locked(t, a, "carol") {
			t.Fatal("count not reset by success")
		}

		b.setMax(2) // applies to the count so far
		fail(t, b, "carol")
		if !locked(t, b, "carol") {
			t.Error("a lower limit doesn't apply at once")
		}
		b.setMax(0)
		if locked(t, b, "carol") {
			t.Error("locked with no limit")
		}
	})
}

// A flood of names locks nobody out, and those counted already still are.
func TestLimiterFull(t *testing.T) {
	a := newLimiter(nil, "user", maxFailures, lockDuration)
	a.failures = shortlived.NewFailures(testDB(t, t.TempDir()), "failed user", 3, failWindow, lockDuration)
	var log bytes.Buffer
	was := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&log, nil)))
	defer slog.SetDefault(was)
	for _, name := range []string{"alice", "x1", "x2", "x3", "x4", "x4", "x4", "x4", "x4"} {
		fail(t, a, name)
	}
	if locked(t, a, "x4") || !strings.Contains(log.String(), "not counting more") {
		t.Errorf("past the limit: %s", log.String())
	}
	for range 4 {
		fail(t, a, "alice")
	}
	if !locked(t, a, "alice") {
		t.Error("one counted before the flood no longer is")
	}
}

// replicaEnvs are two servers on one PostgreSQL schema, with the users alice
// and bob.
func replicaEnvs(t *testing.T, cfg string) []*testEnv {
	t.Helper()
	url := storetest.Schema(t)
	var envs []*testEnv
	for range 2 {
		db, err := records.Open(t.Context(), records.Options{URL: url, Migrations: migrations})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { db.Close() })
		s, err := newServer(testToken, db)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.applyConfig([]byte(cfg)); err != nil {
			t.Fatal(err)
		}
		env := &testEnv{t: t, s: s}
		env.fakeCore()
		envs = append(envs, env)
	}
	hash, err := bcrypt.GenerateFromPassword([]byte("wonderland1"), bcryptCost)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"alice", "bob"} {
		if err := envs[0].s.store.add(t.Context(), User{Username: name, PasswordHash: string(hash), CreatedAt: time.Now()}); err != nil {
			t.Fatal(err)
		}
	}
	return envs
}

// checked is how many password checks at envs had result.
func checked(t *testing.T, envs []*testEnv, result string) (n int) {
	t.Helper()
	for _, env := range envs {
		for line := range strings.Lines(env.do("GET", "/_kigumi/metrics", "", nil).Body.String()) {
			if v, ok := strings.CutPrefix(line, `auth_basic_password_checks_total{result="`+result+`"} `); ok {
				x, err := strconv.Atoi(strings.TrimSpace(v))
				if err != nil {
					t.Fatal(err)
				}
				n += x
			}
		}
	}
	return n
}

// Guesses for one user made all at once, at both replicas, check no more
// passwords than those made one by one. Right passwords that come together
// all sign in, and leave nothing under way.
func TestReplicasAtOnce(t *testing.T) {
	envs := replicaEnvs(t, `{"addressFailures":6}`)
	var wg sync.WaitGroup
	for i := range 24 {
		wg.Go(func() {
			if r := envs[i%2].login("bob", "wonderland1", "L1", map[string]string{"X-Forwarded-For": "192.0.2.1"}); r.Code != http.StatusSeeOther {
				t.Errorf("right password: %d", r.Code)
			}
		})
	}
	wg.Wait()
	for i := range 40 {
		wg.Go(func() {
			if r := envs[i%2].login("alice", "wrong-password", "L1", map[string]string{"X-Forwarded-For": fmt.Sprintf("198.51.100.%d", i+1)}); r.Code != http.StatusUnauthorized {
				t.Errorf("wrong password: %d", r.Code)
			}
		})
	}
	wg.Wait()
	if wrong, refused := checked(t, envs, checkWrongPassword), checked(t, envs, checkLocked); wrong != maxFailures || refused != 40-maxFailures {
		t.Errorf("%d checked, %d refused", wrong, refused)
	}

	// Whatever ends an attempt frees its place, also for the user when the
	// address is locked.
	for i := range 6 {
		envs[i%2].login(fmt.Sprintf("user%d", i), "wrong-password", "L1", map[string]string{"X-Forwarded-For": "192.0.2.1"})
	}
	for range maxFailures + 1 {
		if r := envs[0].login("bob", "wonderland1", "L1", map[string]string{"X-Forwarded-For": "192.0.2.1"}); r.Code != http.StatusUnauthorized {
			t.Errorf("locked address: %d", r.Code)
		}
	}
	gone, cancel := context.WithCancel(t.Context())
	cancel()
	for range maxFailures + 1 {
		if u, err := envs[1].s.checkPassword(gone, "bob", "wonderland1", "192.0.2.9"); u != nil || err == nil {
			t.Error("a dropped request signed in", err)
		}
	}
	var under int
	if err := envs[0].s.db.Row(t.Context(), `SELECT count(*) FROM short_lived WHERE value LIKE '%trying%'`, nil, &under); err != nil || under != 0 {
		t.Errorf("%d attempts never ended: %v", under, err)
	}
}

// TestReplicasLock has failed sign-ins reach two replicas, some at once:
// they lock at both, counted as one lockout, with the answer a wrong
// password gets.
func TestReplicasLock(t *testing.T) {
	envs := replicaEnvs(t, `{"addressFailures":8}`)
	from := func(ip string) map[string]string { return map[string]string{"X-Forwarded-For": ip} }

	// By user, from many addresses.
	var wg sync.WaitGroup
	for i := range 5 {
		wg.Go(func() {
			if r := envs[i%2].login("alice", "wrong-password", "L1", from(fmt.Sprintf("192.0.2.%d", i+1))); r.Code != http.StatusUnauthorized {
				t.Errorf("wrong password: %d", r.Code)
			}
		})
	}
	wg.Wait()
	wrong := envs[0].login("nobody", "wrong-password", "L1", nil).Body.String()
	for i, env := range envs {
		r := env.login("alice", "wonderland1", "L1", nil)
		if r.Code != http.StatusUnauthorized || strings.ReplaceAll(r.Body.String(), "alice", "nobody") != wrong {
			t.Errorf("replica %d, locked: %d %s", i, r.Code, r.Body)
		}
	}
	lockouts := 0
	for _, env := range envs {
		if strings.Contains(env.do("GET", "/_kigumi/metrics", "", nil).Body.String(), `auth_basic_lockouts_total{by="user"} 1`) {
			lockouts++
		}
	}
	if lockouts != 1 {
		t.Errorf("%d replicas counted the lockout", lockouts)
	}

	// By address, across users; a success at the other doesn't clear it.
	refused := 0
	for i := range 8 {
		envs[i%2].login(fmt.Sprintf("user%d", i), "wrong-password", "L1", from("198.51.100.7"))
		if i == 3 {
			if r := envs[1].login("bob", "wonderland1", "L1", from("198.51.100.7")); r.Code != http.StatusSeeOther {
				t.Errorf("before the lock: %d", r.Code)
			}
		}
	}
	for _, env := range envs {
		if r := env.login("bob", "wonderland1", "L1", from("198.51.100.7")); r.Code == http.StatusUnauthorized {
			refused++
		}
		if r := env.login("bob", "wonderland1", "L1", from("198.51.100.8")); r.Code != http.StatusSeeOther {
			t.Errorf("another address: %d", r.Code)
		}
	}
	if refused != 2 {
		t.Errorf("the address is locked at %d replicas", refused)
	}
}

// With the users readable but the failures not, no password is checked.
func TestLockoutNotSkipped(t *testing.T) {
	env := newTestEnv(t)
	if _, err := env.s.db.Exec(t.Context(), `DROP TABLE short_lived`); err != nil {
		t.Fatal(err)
	}
	if u, err := env.s.checkPassword(t.Context(), "alice", "wonderland1", "192.0.2.1"); u != nil || err == nil {
		t.Errorf("signed in unchecked: %v %v", u, err)
	}
	if r := env.login("alice", "wonderland1", "L1", nil); r.Code != http.StatusServiceUnavailable {
		t.Errorf("form: %d", r.Code)
	}
}

func TestAddressKey(t *testing.T) {
	for ip, want := range map[string]string{
		"198.51.100.7":           "198.51.100.7",
		"::ffff:198.51.100.7":    "198.51.100.7",
		"2001:db8:1:2:3:4:5:6":   "2001:db8:1:2::/64",
		"2001:db8:1:2:ffff::1":   "2001:db8:1:2::/64",
		"":                       "",
		"not an address":         "",
		"198.51.100.7, 10.0.0.1": "",
	} {
		if got := addressKey(ip); got != want {
			t.Errorf("addressKey(%q) = %q, want %q", ip, got, want)
		}
	}
}
