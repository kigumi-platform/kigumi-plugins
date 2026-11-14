package main

import (
	"testing"
	"time"
)

func newTestLimiter() (*limiter, *time.Time) {
	now := time.Unix(1000, 0)
	l := newLimiter("user", maxFailures, lockDuration)
	l.now = func() time.Time { return now }
	return l, &now
}

func TestLimiterLocksAfterFiveFailures(t *testing.T) {
	l, now := newTestLimiter()
	for i := 0; i < 4; i++ {
		l.failure("alice")
		if l.locked("alice") {
			t.Fatalf("locked after %d failures", i+1)
		}
	}
	l.failure("alice")
	if !l.locked("alice") {
		t.Fatal("not locked after 5 failures")
	}
	if l.locked("bob") {
		t.Fatal("other user locked")
	}
	*now = now.Add(59 * time.Second)
	if !l.locked("alice") {
		t.Fatal("lock ended early")
	}
	*now = now.Add(2 * time.Second)
	if l.locked("alice") {
		t.Fatal("lock did not end after 1 minute")
	}
}

func TestLimiterWindowExpires(t *testing.T) {
	l, now := newTestLimiter()
	for i := 0; i < 4; i++ {
		l.failure("alice")
	}
	*now = now.Add(16 * time.Minute)
	l.failure("alice") // the old four are outside the window
	if l.locked("alice") {
		t.Fatal("locked on failures spread beyond 15 minutes")
	}
}

func TestLimiterSuccessResets(t *testing.T) {
	l, _ := newTestLimiter()
	for i := 0; i < 4; i++ {
		l.failure("alice")
	}
	l.success("alice")
	l.failure("alice")
	if l.locked("alice") {
		t.Fatal("count not reset by success")
	}
}

func TestLimiterForgetsIdleEntries(t *testing.T) {
	l, now := newTestLimiter()
	l.failure("alice")
	*now = now.Add(time.Hour)
	l.failure("bob") // triggers pruning
	if _, ok := l.entries["alice"]; ok {
		t.Fatal("stale entry kept")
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
