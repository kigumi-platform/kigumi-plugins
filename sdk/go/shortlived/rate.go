package shortlived

import (
	"context"
	"encoding/json"
	"log/slog"
	"slices"
	"sync"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/store"
)

// Rates limit how often something happens, over all replicas: perMinute a
// minute, in bursts of as many. While the store is away each replica counts
// alone, so a limit then lets through as many times more as there are
// replicas, and nothing stops for it.
type Rates struct {
	values *Values

	mu    sync.Mutex
	alone map[string]bucket // while the store is away; nil otherwise
}

// bucket is what one key can still spend. It goes below zero when more was
// taken at once than fits.
type bucket struct {
	Tokens float64   `json:"tokens"`
	At     time.Time `json:"at"`
}

// NewRates limits kind, for about max keys at once.
func NewRates(db *store.DB, kind string, max int) *Rates {
	return &Rates{values: New(db, kind, max)}
}

// SetNow replaces the clock, in tests.
func (r *Rates) SetNow(now func() time.Time) { r.values.Now = now }

// Take spends n of key's, or answers how long until there are n and spends
// none. More than a minute's worth goes when nothing was spent lately, and is
// paid back before the next: waiting would never make room for it. It counts
// also when ctx has ended.
func (r *Rates) Take(ctx context.Context, key string, n, perMinute int) (wait time.Duration) {
	if perMinute <= 0 {
		return 0
	}
	err := r.values.Update(context.WithoutCancel(ctx), key, func(now time.Time, old string, had bool) (string, time.Duration, error) {
		b := bucket{Tokens: float64(perMinute), At: now}
		if had {
			var was bucket
			if json.Unmarshal([]byte(old), &was) == nil {
				b = was
			}
		}
		b, wait = b.take(now, n, perMinute)
		text, err := json.Marshal(b)
		full := time.Duration((float64(perMinute) - b.Tokens) / float64(perMinute) * float64(time.Minute))
		return string(text), full + time.Second, err
	})
	r.mu.Lock()
	defer r.mu.Unlock()
	if err == nil {
		r.alone = nil
		return wait
	}
	if r.alone == nil {
		slog.WarnContext(ctx, "the rate limit can't be shared with other replicas right now; this one counts alone", "limit", r.values.kind, "err", err)
		r.alone = map[string]bucket{}
	}
	now := time.Now()
	if r.values.Now != nil {
		now = r.values.Now()
	}
	b, had := r.alone[key]
	if !had {
		if int64(len(r.alone)) >= r.values.max {
			for k := range r.alone { // which only lets more through
				delete(r.alone, k)
				break
			}
		}
		b = bucket{Tokens: float64(perMinute), At: now}
	}
	b, wait = b.take(now, n, perMinute)
	r.alone[key] = b
	return wait
}

func (b bucket) take(now time.Time, n, perMinute int) (bucket, time.Duration) {
	rate := float64(perMinute) / 60
	b.Tokens = min(float64(perMinute), b.Tokens+max(0, now.Sub(b.At).Seconds())*rate)
	b.At = now
	if want := float64(min(n, perMinute)); b.Tokens < want {
		return b, time.Duration((want - b.Tokens) / rate * float64(time.Second))
	}
	b.Tokens -= float64(n)
	return b, 0
}

// Failures lock a key, such as a user name or an address, after too many
// failures within a while, over all replicas.
type Failures struct {
	values       *Values
	window, lock time.Duration
}

type failures struct {
	At     []time.Time `json:"at,omitempty"`
	Trying []time.Time `json:"trying,omitempty"` // begun, and not known to have failed or not
	Locked time.Time   `json:"locked,omitzero"`
}

// NewFailures counts the failures of kind within window, for about max keys
// at once, and locks for lock.
func NewFailures(db *store.DB, kind string, max int, window, lock time.Duration) *Failures {
	return &Failures{values: New(db, kind, max), window: window, lock: lock}
}

// SetNow replaces the clock, in tests.
func (f *Failures) SetNow(now func() time.Time) { f.values.Now = now }

// Locked reports whether key is locked now.
func (f *Failures) Locked(ctx context.Context, key string) (locked bool, err error) {
	err = f.values.Update(ctx, key, func(now time.Time, old string, had bool) (string, time.Duration, error) {
		var x failures
		_ = json.Unmarshal([]byte(old), &x)
		locked = had && now.Before(x.Locked)
		return "", 0, errKeep
	})
	return locked && err == nil, err
}

// tryFor is how long an attempt that was begun counts when nobody says how
// it went, as when its replica stopped.
const tryFor = time.Minute

// Begin has an attempt for key start, unless key is locked or as many are
// under way as may still fail: guesses made all at once, at any replicas,
// are no more than those made one by one. End each with Failed, Ended or
// Forget.
func (f *Failures) Begin(ctx context.Context, key string, allowed int) (ok bool, err error) {
	err = f.values.Update(ctx, key, func(now time.Time, old string, _ bool) (string, time.Duration, error) {
		x := f.recent(old, now)
		ok = !now.Before(x.Locked) && len(x.At)+len(x.Trying) < allowed
		if !ok {
			return "", 0, errKeep
		}
		x.Trying = append(x.Trying, now)
		return f.text(x)
	})
	return ok && err == nil, err
}

// Ended has an attempt that was begun not count, without forgetting the
// failures before it.
func (f *Failures) Ended(ctx context.Context, key string) error {
	return f.values.Update(ctx, key, func(now time.Time, old string, had bool) (string, time.Duration, error) {
		x := f.recent(old, now)
		if !had || len(x.Trying) == 0 {
			return "", 0, errKeep
		}
		x.Trying = x.Trying[1:]
		return f.text(x)
	})
}

// recent is what old says that still counts now.
func (f *Failures) recent(old string, now time.Time) failures {
	var x failures
	_ = json.Unmarshal([]byte(old), &x)
	x.At = slices.DeleteFunc(x.At, func(t time.Time) bool { return now.Sub(t) >= f.window })
	x.Trying = slices.DeleteFunc(x.Trying, func(t time.Time) bool { return now.Sub(t) >= tryFor })
	return x
}

// text is x to keep, and for how long.
func (f *Failures) text(x failures) (string, time.Duration, error) {
	var keep time.Duration
	switch {
	case len(x.At) > 0:
		keep = max(f.window, tryFor)
	case len(x.Trying) > 0:
		keep = tryFor
	}
	b, err := json.Marshal(x)
	return string(b), keep, err
}

// Failed counts a failure of key, which is locked with the allowed-th.
// locked says that this one locked it.
func (f *Failures) Failed(ctx context.Context, key string, allowed int) (locked bool, err error) {
	err = f.values.Update(ctx, key, func(now time.Time, old string, had bool) (string, time.Duration, error) {
		x := f.recent(old, now)
		locked = false
		if now.Before(x.Locked) {
			return "", 0, errKeep
		}
		if len(x.Trying) > 0 {
			x.Trying = x.Trying[1:]
		}
		x.At = append(x.At, now)
		if len(x.At) >= allowed {
			locked = true
			b, err := json.Marshal(failures{Locked: now.Add(f.lock)})
			return string(b), f.lock, err
		}
		return f.text(x)
	})
	return locked && err == nil, err
}

// Forget has key start afresh, as after a success.
func (f *Failures) Forget(ctx context.Context, key string) error { return f.values.Delete(ctx, key) }
