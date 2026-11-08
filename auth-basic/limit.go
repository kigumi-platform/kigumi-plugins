package main

import (
	"log/slog"
	"sync"
	"time"
)

const (
	maxFailures  = 5
	failWindow   = 15 * time.Minute
	lockDuration = time.Minute
)

// limiter tracks failed logins per username, in memory only.
type limiter struct {
	now func() time.Time // injectable in tests

	mu      sync.Mutex
	entries map[string]*attempts
}

type attempts struct {
	fails       []time.Time
	lockedUntil time.Time
}

func newLimiter() *limiter {
	return &limiter{now: time.Now, entries: map[string]*attempts{}}
}

// locked reports whether username is currently locked out.
func (l *limiter) locked(username string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	e := l.entries[username]
	return e != nil && l.now().Before(e.lockedUntil)
}

// failure records a failed attempt and locks the user after maxFailures within failWindow.
func (l *limiter) failure(username string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	l.prune(now)
	e := l.entries[username]
	if e == nil {
		e = &attempts{}
		l.entries[username] = e
	}
	e.fails = append(e.recent(now), now)
	if len(e.fails) >= maxFailures {
		e.lockedUntil = now.Add(lockDuration)
		slog.Warn("too many failed sign-ins; user locked", "user", username, "for", lockDuration)
		e.fails = nil
	}
}

func (l *limiter) success(username string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.entries, username)
}

func (e *attempts) recent(now time.Time) []time.Time {
	var out []time.Time
	for _, t := range e.fails {
		if now.Sub(t) < failWindow {
			out = append(out, t)
		}
	}
	return out
}

// prune drops entries with no recent failures and no active lock, bounding memory.
func (l *limiter) prune(now time.Time) {
	for name, e := range l.entries {
		if now.Before(e.lockedUntil) {
			continue
		}
		if e.fails = e.recent(now); len(e.fails) == 0 {
			delete(l.entries, name)
		}
	}
}
