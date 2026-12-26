package main

import (
	"context"
	"errors"
	"log/slog"
	"net/netip"
	"sync/atomic"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/shortlived"
	records "kigumi.sadman.xyz/kigumi-plugins/sdk/go/store"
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
	// maxEntries bounds what a flood of names or addresses has the database
	// keep; past it, new ones are not counted until old ones expire.
	maxEntries = 100_000
	// maxWait is how long a sign-in waits for others of its user or address
	// to end.
	maxWait = 5 * time.Second
)

// errBusy is a sign-in that waited too long for others: nothing was checked.
var errBusy = errors.New("too many sign-ins at once for the user or address")

// limiter counts failed sign-ins by a key, a username or an address, over
// all replicas. Its errors are the database's: whether a key is locked is
// then not known, and nobody signs in.
type limiter struct {
	what     string       // what a key is, for logs
	max      atomic.Int64 // failures within failWindow that lock; 0 never
	lock     time.Duration
	failures *shortlived.Failures
	// locks counts the lockouts this replica made, when set (see metrics.go).
	locks prometheus.Counter
}

func newLimiter(db *records.DB, what string, max int, lock time.Duration) *limiter {
	l := &limiter{what: what, lock: lock, failures: shortlived.NewFailures(db, "failed "+what, maxEntries, failWindow, lock)}
	l.setMax(max)
	return l
}

// attempt is a sign-in under way that counts towards its key's limit until
// it is known how it went. A nil one is not counted.
type attempt struct {
	l    *limiter
	key  string
	max  int // the limit it was begun with
	over bool
}

// begin starts an attempt for key; ok is false while key is locked. As many
// go on at once as may still fail, over all replicas, so that guesses made
// together are no more than those made one by one. The others wait for one
// to end: people and scripts with the right password also come together.
func (l *limiter) begin(ctx context.Context, key string) (a *attempt, ok bool, err error) {
	max := int(l.max.Load())
	if key == "" || max <= 0 {
		return nil, true, nil
	}
	// It runs also when ctx has ended, so what was begun is always known.
	known := context.WithoutCancel(ctx)
	until := time.Now().Add(maxWait)
	for wait := 10 * time.Millisecond; ; wait = min(2*wait, 200*time.Millisecond) {
		ok, err := l.failures.Begin(known, key, max)
		switch {
		case errors.Is(err, shortlived.ErrFull):
			slog.WarnContext(ctx, "too many failed sign-ins to track; not counting more until some expire", "by", l.what)
			return nil, true, nil
		case err != nil:
			return nil, false, err
		case ok:
			return &attempt{l: l, key: key, max: max}, true, nil
		}
		if locked, err := l.failures.Locked(known, key); err != nil || locked {
			return nil, false, err
		}
		if time.Now().After(until) {
			return nil, false, errBusy
		}
		select {
		case <-ctx.Done():
			return nil, false, ctx.Err()
		case <-time.After(wait):
		}
	}
}

// failed counts a as a failure, which locks its key when it is the last
// allowed. It counts also when ctx has ended: hanging up early is no way
// around the limit.
func (a *attempt) failed(ctx context.Context) error {
	if a == nil {
		return nil
	}
	a.over = true // also after an error: it then counts until it expires
	l := a.l
	locked, err := l.failures.Failed(context.WithoutCancel(ctx), a.key, a.max)
	if locked {
		slog.WarnContext(ctx, "too many failed sign-ins; locked", l.what, a.key, "for", l.lock)
		if l.locks != nil {
			l.locks.Inc()
		}
	}
	return err
}

// succeeded has a's key start afresh.
func (a *attempt) succeeded(ctx context.Context) {
	if a == nil {
		return
	}
	a.over = true
	if err := a.l.failures.Forget(context.WithoutCancel(ctx), a.key); err != nil { // they only stay counted
		slog.WarnContext(ctx, "can't clear failed sign-ins", "by", a.l.what, "err", err)
	}
}

// end has a not count, unless it failed or succeeded. The failures before it
// stay.
func (a *attempt) end(ctx context.Context) {
	if a == nil || a.over {
		return
	}
	a.over = true
	if err := a.l.failures.Ended(context.WithoutCancel(ctx), a.key); err != nil { // it expires by itself
		slog.WarnContext(ctx, "can't end a sign-in attempt; it counts for a minute", "by", a.l.what, "err", err)
	}
}

// setMax changes the failures that lock, keeping the count so far.
func (l *limiter) setMax(n int) { l.max.Store(int64(n)) }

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
