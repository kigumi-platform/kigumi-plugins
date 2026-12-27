package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"log/slog"
	"slices"
	"sync"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/store"
)

// With several replicas, each reads the sources on its own. A consumer told
// of a change reads it from any of them, so it is told once all have the
// change, by one of them, the leader. Each replica keeps a hash of what it
// serves in the database and looks at the others': one that is behind reads
// the sources at once. The leader waits for the slow ones only so long, then
// tells of the change, and once more when they have it too.
//
// The hash told last is kept as well. A replica that becomes the leader and
// serves something else says for each kind that many changed, as changes may
// have been missed. While the database is away each replica tells of the
// changes it sees: twice is better than never.

// Variables for tests.
var (
	tellerEvery  = time.Second
	tellerSeen   = 3 * time.Second  // how often a replica says that it runs
	tellerAlive  = 12 * time.Second // how long after that it counts
	tellerWait   = 10 * time.Second // the longest a change waits for a replica that is behind
	tellerAgain  = 2 * time.Second  // how often one that is behind reads the sources
	tellerLoad   = time.Minute      // how long a new leader waits for every source
	tellerDBGone = 15 * time.Second
)

const tellerLease = "tell-changes"

type teller struct {
	db      *store.DB
	id      string
	publish func([]entityChange)
	refresh func() // reads the sources now
	now     func() time.Time
	wake    chan struct{}

	mu       sync.Mutex
	x        *index
	hash     string // of x; "" before the first
	leads    bool   // has the lease
	since    time.Time
	settled  bool // as the leader, knows what was told last
	pending  []entityChange
	oldest   time.Time      // when the first of pending came
	late     []entityChange // told while a replica was behind
	synced   time.Time      // when the database was last there
	said     time.Time      // when this replica last said what it serves
	saidHash string
	others   map[string]string // the other replicas' hashes, as last seen
	behind   time.Time         // since when this one may be behind another
	asked    time.Time         // when it last read the sources for that
}

func newTeller(db *store.DB, publish func([]entityChange), refresh func()) *teller {
	return &teller{db: db, id: rand.Text(), publish: publish, refresh: refresh, now: time.Now, wake: make(chan struct{}, 1), synced: time.Now(), others: map[string]string{}}
}

// hash is one for all the entities x serves.
func (x *index) hash() string {
	prints := x.prints()
	refs := make([]string, 0, len(prints))
	for ref := range prints {
		refs = append(refs, ref)
	}
	slices.Sort(refs)
	h := sha256.New()
	for _, ref := range refs {
		p := prints[ref]
		h.Write([]byte(ref))
		h.Write(p[:])
	}
	return hex.EncodeToString(h.Sum(nil))
}

// swapped says that this replica now serves x, which changed so.
func (t *teller) swapped(x *index, changes []entityChange) {
	hash := x.hash()
	t.mu.Lock()
	t.x, t.hash = x, hash
	direct := t.now().Sub(t.synced) > tellerDBGone
	if !direct && t.settled {
		t.add(changes)
	}
	t.mu.Unlock()
	if direct && len(changes) > 0 {
		t.publish(changes)
	}
	select {
	case t.wake <- struct{}{}:
	default:
	}
}

// add has changes told; t.mu is held.
func (t *teller) add(changes []entityChange) {
	if len(changes) == 0 {
		return
	}
	if len(t.pending) == 0 {
		t.oldest = t.now()
	}
	t.pending = fewer(append(t.pending, changes...))
}

// fewer is changes, or past maxChangeEvents one "many" for each kind.
func fewer(changes []entityChange) []entityChange {
	if len(changes) <= maxChangeEvents {
		return changes
	}
	names := map[string]string{}
	for _, c := range changes {
		names[c.Kind] = c.KindName
	}
	return manyOf(names)
}

// run keeps t until ctx ends.
func (t *teller) run(ctx context.Context) {
	var wg sync.WaitGroup
	wg.Go(func() {
		t.db.Lead(ctx, tellerLease, func(ctx context.Context) {
			t.lead(true)
			<-ctx.Done()
			t.lead(false)
		})
	})
	tick := time.NewTicker(tellerEvery)
	defer tick.Stop()
	for ctx.Err() == nil {
		if err := t.step(ctx); err != nil && ctx.Err() == nil {
			slog.Debug("cannot look at the catalog's other replicas", "err", err)
		}
		select {
		case <-ctx.Done():
		case <-tick.C:
		case <-t.wake:
		}
	}
	wg.Wait()
	end, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer cancel()
	_, _ = t.db.Exec(end, `DELETE FROM indexes WHERE replica = ?`, t.id) // nobody waits for it
}

func (t *teller) lead(leads bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.leads, t.settled, t.since = leads, false, t.now()
	t.pending, t.late = nil, nil // the next leader finds that they were not told
}

// step says what this replica serves, looks at the others, and tells what
// can be told.
func (t *teller) step(ctx context.Context) error {
	t.mu.Lock()
	hash, now := t.hash, t.now()
	say := hash != "" && (hash != t.saidHash || now.Sub(t.said) >= tellerSeen)
	t.mu.Unlock()
	if hash == "" {
		return nil
	}
	others, told := map[string]string{}, ""
	err := t.db.Tx(ctx, func(tx *store.Tx) error {
		clear(others)
		at, err := tx.Now()
		if err != nil {
			return err
		}
		if say {
			if _, err := tx.Exec(`INSERT INTO indexes (replica, hash, seen) VALUES (?, ?, ?)
				ON CONFLICT (replica) DO UPDATE SET hash = excluded.hash, seen = excluded.seen`, t.id, hash, store.Nanos(at)); err != nil {
				return err
			}
			if _, err := tx.Exec(`DELETE FROM indexes WHERE seen < ?`, store.Nanos(at.Add(-time.Hour))); err != nil {
				return err
			}
		}
		if err := tx.Row(`SELECT hash FROM told WHERE one = 1`, nil, &told); err != nil && !errors.Is(err, store.ErrNoRows) {
			return err
		}
		return tx.Each(`SELECT replica, hash FROM indexes WHERE replica <> ? AND seen > ?`, []any{t.id, store.Nanos(at.Add(-tellerAlive))}, func(scan func(...any) error) error {
			var id, h string
			err := scan(&id, &h)
			others[id] = h
			return err
		})
	})
	if err != nil {
		t.flush()
		return err
	}

	t.mu.Lock()
	t.synced = now
	if say {
		t.said, t.saidHash = now, hash
	}
	if hash != t.hash {
		t.mu.Unlock()
		return nil // another swap came: its own step is next
	}
	same := true
	for id, h := range others {
		if h == hash {
			continue
		}
		same = false
		if t.others[id] != h {
			t.behind = now
		}
	}
	t.others = others
	refresh := !same && now.Sub(t.behind) < tellerWait && now.Sub(t.asked) >= tellerAgain
	if refresh {
		t.asked = now
	}
	if t.leads && !t.settled && (t.x.complete || now.Sub(t.since) > tellerLoad) {
		t.settled = true
		if told != "" && told != hash {
			names := map[string]string{}
			for _, e := range t.x.entities {
				names[e.KindRef()] = e.Kind
			}
			t.add(manyOf(names))
		}
	}
	var out []entityChange
	if t.settled {
		switch {
		case same:
			out = fewer(append(t.late, t.pending...))
			t.late, t.pending = nil, nil
		case len(t.pending) > 0 && now.Sub(t.oldest) >= tellerWait:
			out = t.pending
			t.late, t.pending = fewer(append(t.late, t.pending...)), nil
		}
	}
	tell := t.settled && len(t.pending) == 0 && told != hash
	t.mu.Unlock()

	if refresh {
		t.refresh()
	}
	if len(out) > 0 {
		t.publish(out)
	}
	if tell {
		_, err = t.db.Exec(ctx, `INSERT INTO told (one, hash) VALUES (1, ?) ON CONFLICT (one) DO UPDATE SET hash = excluded.hash`, hash)
	}
	return err
}

// flush tells what waits once the database is away for long.
func (t *teller) flush() {
	t.mu.Lock()
	var out []entityChange
	if t.now().Sub(t.synced) > tellerDBGone {
		out, t.pending, t.late = t.pending, nil, nil
	}
	t.mu.Unlock()
	if len(out) > 0 {
		t.publish(out)
	}
}
