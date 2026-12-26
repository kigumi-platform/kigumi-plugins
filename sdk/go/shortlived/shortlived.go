// Package shortlived keeps what all replicas of a plugin have to know for a
// short while in the plugin's store: a sign-in under way, a token that was
// used, how often someone called, who guessed a password too often.
//
//	var migrations = store.Join(own, shortlived.Migrations)
//
//	flows := shortlived.New(db, "flow", 10000)
//	err := flows.Put(ctx, state, verifier, 10*time.Minute)
//	verifier, ok, err := flows.Take(ctx, state) // one replica gets it, once
//
// With PostgreSQL its clock tells when a value ends, so replicas' own clocks
// need not agree. Keys are kept as hashes. Values are not, so a value that
// is a secret by itself does not belong here.
//
// An error means that nothing is known. What must not happen twice, such as
// taking a one-time code, is then refused: answer 503.
package shortlived

import (
	"context"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"errors"
	"log/slog"
	"sync"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/store"
)

//go:embed migrations/*.sql
var files embed.FS

// Migrations make its table, for store.Join.
var Migrations = store.Of("shortlived", store.MustLoad(files, "migrations"))

// ErrFull is a kind with as many values as it may have. It bounds what
// visitors nobody knows can make a plugin keep.
var ErrFull = errors.New("too many are kept already")

const (
	countEvery = time.Second
	sweepEvery = time.Minute
)

// Values are the values of one kind. They are safe for concurrent use.
type Values struct {
	db   *store.DB
	kind string
	max  int64

	// Now replaces the clock, in tests.
	Now func() time.Time

	mu      sync.Mutex
	count   int64 // about how many there are
	counted time.Time
	swept   time.Time
}

// New is the values of kind, a name in the plugin's code, of which about max
// are kept at most.
func New(db *store.DB, kind string, max int) *Values {
	return &Values{db: db, kind: kind, max: int64(max)}
}

func hash(key string) string {
	sum := sha256.Sum256([]byte(key))
	return hex.EncodeToString(sum[:])
}

// now is the time every replica goes by.
func (v *Values) now(tx *store.Tx) (time.Time, error) {
	if v.Now != nil {
		return v.Now(), nil
	}
	return tx.Now()
}

// Put keeps value under key for a while, in place of what was there.
func (v *Values) Put(ctx context.Context, key, value string, keep time.Duration) error {
	return v.Update(ctx, key, func(time.Time, string, bool) (string, time.Duration, error) { return value, keep, nil })
}

// Add is Put unless there is a value already: first is then false. Of
// replicas that add one key at once, one is first.
func (v *Values) Add(ctx context.Context, key, value string, keep time.Duration) (first bool, err error) {
	err = v.Update(ctx, key, func(_ time.Time, _ string, had bool) (string, time.Duration, error) {
		if first = !had; had {
			return "", 0, errKeep
		}
		return value, keep, nil
	})
	return first && err == nil, err
}

// Get answers the value of key; ok is false when there is none any more.
func (v *Values) Get(ctx context.Context, key string) (value string, ok bool, err error) {
	err = v.db.Tx(ctx, func(tx *store.Tx) error {
		now, err := v.now(tx)
		if err != nil {
			return err
		}
		value, ok, err = v.read(tx, key, now)
		return err
	})
	return value, ok && err == nil, err
}

func (v *Values) read(tx *store.Tx, key string, now time.Time) (value string, ok bool, err error) {
	err = tx.Row(`SELECT value FROM short_lived WHERE kind = ? AND key = ? AND until > ?`, []any{v.kind, hash(key), store.Nanos(now)}, &value)
	if errors.Is(err, store.ErrNoRows) {
		return "", false, nil
	}
	return value, err == nil, err
}

// Take answers the value of key and forgets it: whoever else asks for it,
// here or at another replica, gets none.
func (v *Values) Take(ctx context.Context, key string) (value string, ok bool, err error) {
	err = v.Update(ctx, key, func(_ time.Time, old string, had bool) (string, time.Duration, error) {
		value, ok = old, had
		return "", 0, nil
	})
	if err != nil {
		return "", false, err
	}
	return value, ok, nil
}

// Delete forgets key.
func (v *Values) Delete(ctx context.Context, key string) error {
	_, err := v.db.Exec(ctx, `DELETE FROM short_lived WHERE kind = ? AND key = ?`, v.kind, hash(key))
	return err
}

// errKeep has Update leave things as they are.
var errKeep = errors.New("keep it as it is")

// Update has change make a new value of key's old one, with no other replica
// changing it meanwhile. A keep of zero or less forgets key. An error of
// change leaves everything as it was, and is Update's. change can run more
// than once, so it only sets what it answers.
func (v *Values) Update(ctx context.Context, key string, change func(now time.Time, old string, had bool) (value string, keep time.Duration, err error)) error {
	var now time.Time
	added := false
	err := v.db.Tx(ctx, func(tx *store.Tx) error {
		added = false
		if err := tx.Lock("short_lived " + v.kind + " " + hash(key)); err != nil {
			return err
		}
		var err error
		if now, err = v.now(tx); err != nil {
			return err
		}
		old, had, err := v.read(tx, key, now)
		if err != nil {
			return err
		}
		value, keep, err := change(now, old, had)
		switch {
		case err != nil:
			return err
		case keep <= 0:
			_, err := tx.Exec(`DELETE FROM short_lived WHERE kind = ? AND key = ?`, v.kind, hash(key))
			return err
		}
		if !had {
			if err := v.room(tx, now); err != nil {
				return err
			}
			added = true
		}
		_, err = tx.Exec(`INSERT INTO short_lived (kind, key, value, until) VALUES (?, ?, ?, ?)
			ON CONFLICT (kind, key) DO UPDATE SET value = excluded.value, until = excluded.until`, v.kind, hash(key), store.Text(value), store.Nanos(now.Add(keep)))
		return err
	})
	if errors.Is(err, errKeep) {
		err = nil
	}
	if err == nil {
		v.done(ctx, now, added)
	}
	return err
}

// room is ErrFull when no other value can be kept. It counts at most once a
// second, so replicas together can go a little over.
func (v *Values) room(tx *store.Tx, now time.Time) error {
	v.mu.Lock()
	n, fresh := v.count, now.Sub(v.counted).Abs() < countEvery
	v.mu.Unlock()
	if !fresh {
		if err := tx.Row(`SELECT count(*) FROM short_lived WHERE kind = ? AND until > ?`, []any{v.kind, store.Nanos(now)}, &n); err != nil {
			return err
		}
		v.mu.Lock()
		v.count, v.counted = n, now
		v.mu.Unlock()
	}
	if n >= v.max {
		return ErrFull
	}
	return nil
}

// done counts a value that was added and, once a minute, removes those that
// ended.
func (v *Values) done(ctx context.Context, now time.Time, added bool) {
	v.mu.Lock()
	if added {
		v.count++
	}
	sweep := now.Sub(v.swept).Abs() >= sweepEvery
	if sweep {
		v.swept = now
	}
	v.mu.Unlock()
	if !sweep {
		return
	}
	if _, err := v.db.Exec(ctx, `DELETE FROM short_lived WHERE kind = ? AND until <= ?`, v.kind, store.Nanos(now)); err != nil {
		slog.DebugContext(ctx, "cannot remove what ended; it is tried again in a minute", "kind", v.kind, "err", err)
	}
}
