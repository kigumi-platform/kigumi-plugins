package shortlived

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/store"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/store/storetest"
)

var ctx = context.Background()

// both runs f with two replicas, which with SQLite are one.
func both(t *testing.T, f func(t *testing.T, a, b *store.DB)) {
	storetest.Run(t, Migrations, func(t *testing.T, e *storetest.Env) {
		a := e.Open(t)
		b := a
		if e.Engine == store.Postgres {
			b = e.Open(t)
		}
		f(t, a, b)
	})
}

func TestValues(t *testing.T) {
	both(t, func(t *testing.T, da, db *store.DB) {
		now := time.Now()
		clock := func() time.Time { return now }
		a, b := New(da, "x", 3), New(db, "x", 3)
		a.Now, b.Now = clock, clock
		want := func(v *Values, key, value string) {
			t.Helper()
			if got, ok, err := v.Get(ctx, key); got != value || ok != (value != "") || err != nil {
				t.Errorf("%s = %q %v %v, want %q", key, got, ok, err, value)
			}
		}
		if err := a.Put(ctx, "k", "1", time.Minute); err != nil {
			t.Fatal(err)
		}
		want(b, "k", "1")
		want(New(db, "y", 3), "k", "")
		if first, err := b.Add(ctx, "k", "2", time.Minute); first || err != nil {
			t.Error("added twice", err)
		}
		if err := b.Put(ctx, "k", "3", time.Minute); err != nil {
			t.Fatal(err)
		}
		want(a, "k", "3")
		if v, ok, err := b.Take(ctx, "k"); v != "3" || !ok || err != nil {
			t.Error(v, ok, err)
		}
		if _, ok, err := a.Take(ctx, "k"); ok || err != nil {
			t.Error("taken twice", err)
		}
		if first, err := a.Add(ctx, "k", "4", time.Minute); !first || err != nil {
			t.Error(first, err)
		}
		now = now.Add(time.Minute)
		want(a, "k", "")
		if first, err := b.Add(ctx, "k", "5", time.Hour); !first || err != nil {
			t.Error("one that ended still counts", first, err)
		}
		if err := a.Delete(ctx, "k"); err != nil {
			t.Error(err)
		}
		want(b, "k", "")

		boom := errors.New("boom")
		if err := a.Update(ctx, "k", func(time.Time, string, bool) (string, time.Duration, error) { return "", 0, boom }); !errors.Is(err, boom) {
			t.Error(err)
		}

		now = now.Add(time.Hour)
		for _, k := range []string{"1", "2", "3"} {
			if err := a.Put(ctx, k, k, time.Minute); err != nil {
				t.Fatal(err)
			}
		}
		if err := a.Put(ctx, "4", "4", time.Minute); !errors.Is(err, ErrFull) {
			t.Error("one too many:", err)
		}
		if err := a.Put(ctx, "3", "again", time.Minute); err != nil {
			t.Error("full, one that is there can't change:", err)
		}
		now = now.Add(2 * time.Minute)
		if err := b.Put(ctx, "4", "4", time.Minute); err != nil {
			t.Error("those that ended take room:", err)
		}
		var n int
		if err := da.Row(ctx, `SELECT count(*) FROM short_lived WHERE kind = 'x'`, nil, &n); err != nil || n != 1 {
			t.Errorf("%d rows are left: %v", n, err)
		}
		var key string
		if err := da.Row(ctx, `SELECT key FROM short_lived`, nil, &key); err != nil || key == "4" {
			t.Error("the key itself is kept", err)
		}
	})
}

// TestOnce has many ask for one value, and add one, at once.
func TestOnce(t *testing.T) {
	both(t, func(t *testing.T, da, db *store.DB) {
		vs := []*Values{New(da, "x", 100), New(db, "x", 100)}
		if err := vs[0].Put(ctx, "code", "v", time.Minute); err != nil {
			t.Fatal(err)
		}
		var took, added, sum atomic.Int32
		var wg sync.WaitGroup
		for i := range 24 {
			wg.Go(func() {
				v := vs[i%2]
				if _, ok, err := v.Take(ctx, "code"); err != nil {
					t.Error(err)
				} else if ok {
					took.Add(1)
				}
				if first, err := v.Add(ctx, "jti", "", time.Minute); err != nil {
					t.Error(err)
				} else if first {
					added.Add(1)
				}
				if err := v.Update(ctx, "n", func(_ time.Time, old string, _ bool) (string, time.Duration, error) {
					return old + "x", time.Minute, nil
				}); err == nil {
					sum.Add(1)
				}
			})
		}
		wg.Wait()
		if took.Load() != 1 || added.Load() != 1 {
			t.Errorf("taken %d times, added %d times", took.Load(), added.Load())
		}
		if v, _, err := vs[0].Get(ctx, "n"); err != nil || len(v) != int(sum.Load()) || sum.Load() != 24 {
			t.Errorf("%d updates, %d kept: %v", sum.Load(), len(v), err)
		}
	})
}

func TestRates(t *testing.T) {
	both(t, func(t *testing.T, da, db *store.DB) {
		now := time.Now()
		a, b := NewRates(da, "r", 100), NewRates(db, "r", 100)
		a.SetNow(func() time.Time { return now })
		b.SetNow(func() time.Time { return now })
		for i := range 6 {
			if w := []*Rates{a, b}[i%2].Take(ctx, "k", 1, 6); w != 0 {
				t.Fatalf("%d: wait %v", i, w)
			}
		}
		if w := b.Take(ctx, "k", 1, 6); w < 9*time.Second || w > 10*time.Second {
			t.Errorf("over: wait %v, want 10s", w)
		}
		if w := b.Take(ctx, "other", 1, 6); w != 0 {
			t.Error("another key waits", w)
		}
		now = now.Add(10 * time.Second)
		if w := a.Take(ctx, "k", 1, 6); w != 0 {
			t.Error("not refilled", w)
		}
		now = now.Add(time.Minute)
		if w := a.Take(ctx, "k", 12, 6); w != 0 {
			t.Error("more than a minute's worth never goes", w)
		}
		if w := b.Take(ctx, "k", 1, 6); w < 69*time.Second || w > 70*time.Second {
			t.Errorf("not paid back: %v", w)
		}
		if w := b.Take(ctx, "k", 1, 0); w != 0 {
			t.Error("no limit is one", w)
		}

		// The store away: each counts alone.
		da.Close()
		for i := range 6 {
			if w := a.Take(ctx, "k2", 1, 6); w != 0 {
				t.Fatalf("away, %d: wait %v", i, w)
			}
		}
		if w := a.Take(ctx, "k2", 1, 6); w == 0 {
			t.Error("away, nothing is limited")
		}
	})
}

func TestFailures(t *testing.T) {
	both(t, func(t *testing.T, da, db *store.DB) {
		now := time.Now()
		a, b := NewFailures(da, "f", 100, 15*time.Minute, time.Minute), NewFailures(db, "f", 100, 15*time.Minute, time.Minute)
		a.SetNow(func() time.Time { return now })
		b.SetNow(func() time.Time { return now })
		failed := func(f *Failures, want bool) {
			t.Helper()
			if locked, err := f.Failed(ctx, "bob", 3); locked != want || err != nil {
				t.Error(locked, err)
			}
		}
		locked := func(f *Failures, want bool) {
			t.Helper()
			if l, err := f.Locked(ctx, "bob"); l != want || err != nil {
				t.Error(l, err)
			}
		}
		failed(a, false)
		failed(b, false)
		locked(a, false)
		failed(a, true)
		locked(b, true)
		failed(b, false) // locked already
		now = now.Add(time.Minute)
		locked(a, false)
		failed(a, false)
		failed(a, false)
		now = now.Add(15 * time.Minute)
		failed(b, false) // the ones before are too long ago
		if err := b.Forget(ctx, "bob"); err != nil {
			t.Error(err)
		}
		failed(a, false)
		failed(a, false)
		locked(a, false)

		// Of guesses made all at once, no more get a try than one by one.
		var tries atomic.Int32
		var all sync.WaitGroup
		for i := range 20 {
			all.Go(func() {
				ok, err := []*Failures{a, b}[i%2].Begin(ctx, "eve", 3)
				if err != nil {
					t.Error(err)
				}
				if ok {
					tries.Add(1)
				}
			})
		}
		all.Wait()
		if tries.Load() != 3 {
			t.Errorf("%d tries", tries.Load())
		}
		begin := func(want bool) {
			t.Helper()
			if ok, err := b.Begin(ctx, "eve", 3); ok != want || err != nil {
				t.Error(ok, err)
			}
		}
		if err := a.Ended(ctx, "eve"); err != nil {
			t.Error(err)
		}
		begin(true) // the one that ended makes room
		begin(false)
		if l, err := a.Failed(ctx, "eve", 3); l || err != nil {
			t.Error(l, err)
		}
		begin(false)               // 1 failed, 2 under way
		now = now.Add(time.Minute) // those are given up
		begin(true)
		begin(true)
		begin(false)
	})
}

func TestSharedKey(t *testing.T) {
	keyRetryWas, keyForWas := keyRetry, keyFor
	keyRetry = 20 * time.Millisecond
	defer func() { keyRetry, keyFor = keyRetryWas, keyForWas }()
	both(t, func(t *testing.T, da, db *store.DB) {
		old, next, wrong := []byte("old"), []byte("new"), []byte("wrong")
		if da == db {
			k := NewSharedKey(da, "k")
			if !errors.Is(k.Err(), store.ErrUnavailable) {
				t.Error(k.Err())
			}
			if err := errors.Join(k.Set(ctx, old), k.Set(ctx, wrong)); err != nil {
				t.Error("with SQLite there is nobody to compare with:", err)
			}
			return
		}
		a, b := NewSharedKey(da, "k"), NewSharedKey(db, "k")
		set := func(k *SharedKey, ok bool, keys ...[]byte) {
			t.Helper()
			if err := k.Set(ctx, keys[0], keys[1:]...); (err == nil) != ok || !ok && !errors.Is(err, ErrOtherKey) {
				t.Errorf("%s: %v", keys, err)
			}
		}
		set(a, true, old)
		set(b, false, wrong)
		if a.Err() != nil {
			t.Error("one that is wrong stops the others")
		}
		set(NewSharedKey(db, "other"), true, wrong)
		set(b, false, next, old) // a does not know the new one yet
		set(b, true, old, next)
		set(a, true, old, next)
		set(b, true, next, old)
		set(a, true, next, old)
		set(NewSharedKey(db, "k"), false, old)

		// A changed key is not used before it was compared.
		gone, cancel := context.WithCancel(ctx)
		cancel()
		if err := a.Set(gone, []byte("newer")); err == nil || a.Err() == nil {
			t.Error("a new key is used unchecked")
		}
		set(a, true, next, old)

		// One that uses no key any more is no longer asked.
		d := NewSharedKey(db, "unset")
		set(d, true, old)
		if err := d.Unset(ctx); err != nil || d.Err() == nil {
			t.Error(err, d.Err())
		}
		set(NewSharedKey(da, "unset"), true, wrong)

		// Once the others are gone, any key will do.
		run, stop := context.WithCancel(ctx)
		done := make(chan struct{})
		go func() { a.Run(run); b.Run(run); close(done) }()
		c := NewSharedKey(db, "k")
		set(c, false, wrong)
		crun, cstop := context.WithCancel(ctx)
		cdone := make(chan struct{})
		go func() { defer close(cdone); c.Run(crun) }()
		stop()
		<-done
		for end := time.Now().Add(5 * time.Second); c.Err() != nil; time.Sleep(10 * time.Millisecond) {
			if time.Now().After(end) {
				t.Fatal("still waits for replicas that stopped:", c.Err())
			}
		}
		cstop()
		<-cdone
		var n int
		if err := da.Row(ctx, `SELECT count(*) FROM short_lived WHERE kind = 'key k'`, nil, &n); err != nil || n != 0 {
			t.Error("one that stopped is still there", n, err)
		}
		var text strings.Builder
		_ = da.Each(ctx, `SELECT value FROM short_lived`, nil, func(scan func(...any) error) error {
			var v string
			err := scan(&v)
			text.WriteString(v)
			return err
		})
		if strings.Contains(text.String(), "wrong") {
			t.Error("the key is in the database")
		}
	})
}
