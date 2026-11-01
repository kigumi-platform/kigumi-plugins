package main

import (
	"testing"
	"time"
)

func newTestLimiter() (*limiter, *time.Time) {
	now := time.Unix(1000, 0)
	l := newLimiter()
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
