package main

import (
	"log/slog"
	"net/netip"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"
)

const (
	failWindow = 15 * time.Minute
	// A user is locked for a minute after 5 failures, which stops guessing
	// one user's password without locking them out for long.
	maxFailures  = 5
	lockDuration = time.Minute
	// An address is locked for the window after defaultAddressFailures
	// failures, of any users: password spraying tries a few passwords
	// across many users, staying under each user's limit.
	defaultAddressFailures = 20
	addressLock            = failWindow
	// maxEntries bounds the memory a flood of names or addresses takes;
	// past it, new ones are not counted until old ones expire.
	maxEntries = 100_000
)

// limiter tracks failed logins by a key, a username or an address, in
// memory only.
type limiter struct {
	now  func() time.Time // injectable in tests
	what string           // what a key is, for logs
	max  int              // failures within failWindow that lock; 0 never
	lock time.Duration
	// locks counts the lockouts, when set (see metrics.go).
	locks prometheus.Counter

	mu      sync.Mutex
	entries map[string]*attempts
}

type attempts struct {
	fails       []time.Time
	lockedUntil time.Time
}

func newLimiter(what string, max int, lock time.Duration) *limiter {
	return &limiter{now: time.Now, what: what, max: max, lock: lock, entries: map[string]*attempts{}}
}

// locked reports whether key is currently locked out.
func (l *limiter) locked(key string) bool {
	if key == "" {
		return false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	e := l.entries[key]
	return e != nil && l.now().Before(e.lockedUntil)
}

// failure records a failed attempt and locks key after max within failWindow.
func (l *limiter) failure(key string) {
	if key == "" {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.max <= 0 {
		return
	}
	now := l.now()
	l.prune(now)
	e := l.entries[key]
	if e == nil {
		if len(l.entries) >= maxEntries {
			slog.Warn("too many failed sign-ins to track; not counting more until some expire", "by", l.what)
			return
		}
		e = &attempts{}
		l.entries[key] = e
	}
	e.fails = append(e.recent(now), now)
	if len(e.fails) >= l.max {
		e.lockedUntil = now.Add(l.lock)
		slog.Warn("too many failed sign-ins; locked", l.what, key, "for", l.lock)
		if l.locks != nil {
			l.locks.Inc()
		}
		e.fails = nil
	}
}

// setMax changes the failures that lock, keeping the count so far.
func (l *limiter) setMax(n int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.max = n
}

func (l *limiter) success(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.entries, key)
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
	for key, e := range l.entries {
		if now.Before(e.lockedUntil) {
			continue
		}
		if e.fails = e.recent(now); len(e.fails) == 0 {
			delete(l.entries, key)
		}
	}
}

// addressKey is what failures from ip count against: the address, or for
// IPv6 its /64, which one subscriber usually holds whole. "" for none.
func addressKey(ip string) string {
	a, err := netip.ParseAddr(ip)
	if err != nil {
		return ""
	}
	a = a.Unmap()
	if a.Is4() {
		return a.String()
	}
	return netip.PrefixFrom(a, 64).Masked().String()
}
