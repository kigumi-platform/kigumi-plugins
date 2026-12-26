package shortlived

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/health"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/store"
)

// ErrOtherKey is a replica whose key file is not the one the others have.
var ErrOtherKey = errors.New("other running replicas have another key")

var errNotChecked = fmt.Errorf("%w: the key was not compared with the other replicas' yet", store.ErrUnavailable)

// How long a replica counts as running after it was last heard of, and how
// often each is heard of. Variables for tests.
var (
	keyFor   = 90 * time.Second
	keyEvery = 30 * time.Second
	keyRetry = 2 * time.Second
)

// SharedKey has every replica use the same key from a file, such as the one
// API tokens are signed with: what one replica makes, the others must be
// able to read. A replica whose key the running ones do not know serves
// nothing until that is put right; the running ones go on. They compare
// fingerprints, so the key itself never reaches the database.
//
// To change the key, give every replica the new one beside the old one
// first, as one it accepts, then make the new one the current.
//
// A SQLite file is one replica's, so there is nothing to compare.
type SharedKey struct {
	db   *store.DB
	name string
	id   string // this replica

	mu   sync.Mutex
	keys *replicaKeys // this replica's; nil before Set
	err  error
}

// replicaKeys are the fingerprints of a replica's keys.
type replicaKeys struct {
	Current string   `json:"current"`
	Known   []string `json:"known"` // the current one included
}

// NewSharedKey is the key name, of the plugin's code.
func NewSharedKey(db *store.DB, name string) *SharedKey {
	return &SharedKey{db: db, name: name, id: rand.Text(), err: errNotChecked}
}

func fingerprint(key []byte) string {
	sum := sha256.Sum256(append([]byte("kigumi shared key:"), key...))
	return hex.EncodeToString(sum[:16])
}

// Set tells which key this replica makes things with, and which others it
// still accepts, and compares them with the other replicas'. The answer is
// Err's.
func (k *SharedKey) Set(ctx context.Context, current []byte, accepted ...[]byte) error {
	keys := &replicaKeys{Current: fingerprint(current), Known: []string{fingerprint(current)}}
	for _, a := range accepted {
		keys.Known = append(keys.Known, fingerprint(a))
	}
	k.mu.Lock()
	if k.keys != nil && k.err == nil && !slices.Equal(k.keys.Known, keys.Known) {
		k.err = errNotChecked // what was found is not of these
	}
	k.keys = keys
	k.mu.Unlock()
	return k.check(ctx)
}

// Unset says that this replica uses no key any more, so the others need not
// go with it.
func (k *SharedKey) Unset(ctx context.Context) error {
	k.mu.Lock()
	k.keys, k.err = nil, errNotChecked
	k.mu.Unlock()
	if k.db.Engine() == store.SQLite {
		return nil
	}
	return k.gone(ctx)
}

// Err is nil once this replica's key was found to go with the others'. It
// stays nil while the store is away, unless the key changed since, and when
// another replica comes with a key of its own. ErrOtherKey says what is wrong; anything else is
// ErrUnavailable.
func (k *SharedKey) Err() error {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.err
}

// SetCondition reports it as the condition KeyShared.
func (k *SharedKey) SetCondition(c *health.Conditions) {
	switch err := k.Err(); {
	case err == nil:
		c.Set("KeyShared", true, "Same", "")
	case errors.Is(err, ErrOtherKey):
		c.Set("KeyShared", false, "OtherKey", "This replica's key file isn't the one other running replicas have. Give every replica the same file.")
	default:
		c.Set("KeyShared", false, "NotChecked", "Can't compare the key with other replicas' yet. It's tried again.")
	}
}

// Run says that this replica runs with its key, and compares it until it
// goes with the others', until ctx ends.
func (k *SharedKey) Run(ctx context.Context) {
	if k.db.Engine() == store.SQLite {
		return
	}
	for ctx.Err() == nil {
		wait := keyEvery
		if k.Err() != nil {
			wait = keyRetry
		}
		select {
		case <-ctx.Done():
		case <-time.After(wait):
			_ = k.check(ctx)
		}
	}
	end, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer cancel()
	_ = k.gone(end)
}

func (k *SharedKey) gone(ctx context.Context) error {
	return k.db.Tx(ctx, func(tx *store.Tx) error {
		if err := tx.Lock("short_lived " + k.kind()); err != nil { // after a check under way
			return err
		}
		_, err := tx.Exec(`DELETE FROM short_lived WHERE kind = ? AND key = ?`, k.kind(), hash(k.id))
		return err
	})
}

func (k *SharedKey) kind() string { return "key " + k.name }

// check compares this replica's keys with those of the ones that run, and
// says that it runs when they go together.
func (k *SharedKey) check(ctx context.Context) error {
	k.mu.Lock()
	mine, before := k.keys, k.err
	k.mu.Unlock()
	if mine == nil {
		return before
	}
	err := k.compare(ctx, mine)
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.keys != mine {
		return k.err // Set again meanwhile
	}
	if errors.Is(err, store.ErrUnavailable) && before == nil {
		return nil
	}
	if err != nil && !errors.Is(err, ErrOtherKey) {
		err = fmt.Errorf("%w: %w", errNotChecked, err)
	}
	if errors.Is(err, ErrOtherKey) && !errors.Is(before, ErrOtherKey) {
		slog.ErrorContext(ctx, "this replica's key file isn't the one other running replicas have, so it serves nothing; give every replica the same file", "key", k.name)
	}
	k.err = err
	return err
}

func (k *SharedKey) compare(ctx context.Context, mine *replicaKeys) error {
	if k.db.Engine() == store.SQLite {
		return nil
	}
	text, err := json.Marshal(mine)
	if err != nil {
		return err
	}
	return k.db.Tx(ctx, func(tx *store.Tx) error {
		if err := tx.Lock("short_lived " + k.kind()); err != nil {
			return err
		}
		now, err := tx.Now()
		if err != nil {
			return err
		}
		other := false
		err = tx.Each(`SELECT value FROM short_lived WHERE kind = ? AND key <> ? AND until > ?`, []any{k.kind(), hash(k.id), store.Nanos(now)}, func(scan func(...any) error) error {
			var v string
			if err := scan(&v); err != nil {
				return err
			}
			var theirs replicaKeys
			if err := json.Unmarshal([]byte(v), &theirs); err != nil {
				return err
			}
			other = other || !slices.Contains(mine.Known, theirs.Current) || !slices.Contains(theirs.Known, mine.Current)
			return nil
		})
		if err != nil {
			return err
		}
		if other {
			return ErrOtherKey
		}
		_, err = tx.Exec(`INSERT INTO short_lived (kind, key, value, until) VALUES (?, ?, ?, ?)
			ON CONFLICT (kind, key) DO UPDATE SET value = excluded.value, until = excluded.until`, k.kind(), hash(k.id), string(text), store.Nanos(now.Add(keyFor)))
		if err != nil {
			return err
		}
		_, err = tx.Exec(`DELETE FROM short_lived WHERE kind = ? AND until <= ?`, k.kind(), store.Nanos(now))
		return err
	})
}
