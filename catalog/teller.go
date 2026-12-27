package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/store"
)

// With several replicas, each reads the sources on its own. A consumer told
// of a change reads it from any of them, so it is told once all have the
// change, by one of them, the leader. Each replica keeps a hash of what it
// serves in the database and looks at the others': one that is behind reads
// the sources at once. The leader waits for the slow ones only so long, then
// tells of the change, and once more when they have it too, under the same
// id.
//
// The database also has what was told of each entity, saved once core took
// the events. Whoever leads tells of the difference between that and what
// it serves, so nothing is missed when a leader dies or the database was
// away. One that dies between the two leaves the same events to tell again,
// under the same ids, by which receivers know them.

// Variables for tests.
var (
	tellerEvery = time.Second
	tellerSeen  = 3 * time.Second  // how often a replica says that it runs
	tellerAlive = 9 * time.Second  // how long after that it counts; less than tellerWait, so that a dead one is no slow one
	tellerWait  = 10 * time.Second // the longest a change waits for a replica that is behind
	tellerAgain = 2 * time.Second  // how often one that is behind reads the sources
	tellerLoad  = time.Minute      // how long a new leader waits for every source
	tellerSend  = 4 * time.Second  // how long core has to take the events
)

const (
	tellerLease = "tell-changes"
	tellerRows  = 500 // saved in one statement
)

type teller struct {
	db      *store.DB
	id      string
	send    func(ctx context.Context, changes []entityChange, ids []string) error
	refresh func() // reads the sources now
	now     func() time.Time
	wake    chan struct{}

	mu      sync.Mutex
	x       *index
	hash    string // of x; "" before the first
	leads   bool   // has the lease
	since   time.Time
	settled bool // as the leader, has had every source

	// Of step alone.
	said     time.Time // when this replica last said what it serves
	saidHash string
	others   map[string]string // the other replicas' hashes, as last seen
	behind   time.Time         // since when this one may be behind another
	asked    time.Time         // when it last read the sources for that
	told     *served           // what was told, as of toldSeq
	toldSeq  int64
	early    *served   // told while a replica was behind
	oldest   time.Time // since when a change waits for such a one
	failing  bool      // core takes no events
}

func newTeller(db *store.DB, send func(context.Context, []entityChange, []string) error, refresh func()) *teller {
	return &teller{db: db, id: rand.Text(), send: send, refresh: refresh, now: time.Now, wake: make(chan struct{}, 1), others: map[string]string{}}
}

// printsHash is one for all the entities of prints.
func printsHash(prints map[string][sha256.Size]byte) string {
	h := sha256.New()
	for _, ref := range slices.Sorted(maps.Keys(prints)) {
		p := prints[ref]
		h.Write([]byte(ref))
		h.Write(p[:])
	}
	return hex.EncodeToString(h.Sum(nil))
}

// swapped says that this replica now serves x.
func (t *teller) swapped(x *index) {
	hash := printsHash(x.prints())
	t.mu.Lock()
	t.x, t.hash = x, hash
	t.mu.Unlock()
	select {
	case t.wake <- struct{}{}:
	default:
	}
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
			slog.Debug("cannot tell of the catalog's changes; trying again", "err", err)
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
}

// step says what this replica serves, looks at the others, and tells what
// can be told.
func (t *teller) step(ctx context.Context) error {
	t.mu.Lock()
	x, hash, now := t.x, t.hash, t.now()
	t.mu.Unlock()
	if hash == "" {
		return nil
	}
	say := hash != t.saidHash || now.Sub(t.said) >= tellerSeen
	others, told, seq := map[string]string{}, "", int64(0)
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
		if told, seq, err = lastTold(tx); err != nil {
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
		return err
	}
	if say {
		t.said, t.saidHash = now, hash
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
	if !same && now.Sub(t.behind) < tellerWait && now.Sub(t.asked) >= tellerAgain {
		t.asked = now
		t.refresh()
	}

	t.mu.Lock()
	if t.leads && !t.settled {
		t.settled = x.complete || now.Sub(t.since) > tellerLoad
	}
	tell := t.leads && t.settled && t.x == x // else another swap came: its own step is next
	t.mu.Unlock()
	if !tell {
		return nil
	}
	return t.tell(ctx, x, hash, told, seq, same)
}

// tell tells what changed between what was told, of hash told in telling
// seq, and x; same is whether every replica serves x.
func (t *teller) tell(ctx context.Context, x *index, hash, told string, seq int64, same bool) error {
	if told == hash && t.early == nil {
		t.oldest = time.Time{}
		return nil
	}
	if told == "" { // the first start: consumers list, then watch
		return t.save(ctx, x, hash, seq, nil)
	}
	if t.told == nil || t.toldSeq != seq {
		was, err := t.load(ctx, seq)
		if err != nil {
			return err
		}
		t.told, t.toldSeq, t.early = was, seq, nil
	}
	if !same {
		from := t.told
		if t.early != nil {
			from = t.early
		}
		changes := changesSince(*from, x)
		switch {
		case len(changes) == 0:
			t.oldest = time.Time{}
		case t.oldest.IsZero():
			t.oldest = t.now()
		case t.now().Sub(t.oldest) >= tellerWait:
			if err := t.publish(ctx, x, changes, seq); err != nil {
				return err
			}
			now := x.served()
			t.early, t.oldest = &now, time.Time{}
		}
		return nil
	}
	changes := changesSince(*t.told, x)
	if t.told.names == nil { // not known: consumers list again
		changes = manyOf(x.served().names)
	}
	if t.early != nil {
		for _, c := range changesSince(*t.early, x) {
			if !slices.ContainsFunc(changes, func(o entityChange) bool { return o.Kind == c.Kind && o.ref() == c.ref() }) {
				changes = append(changes, c)
			}
		}
		changes = fewer(changes)
	}
	if err := t.publish(ctx, x, changes, seq); err != nil {
		return err
	}
	return t.save(ctx, x, hash, seq, t.told)
}

// publish has core take changes. One that is told again in telling seq, by
// another leader or for a slow replica, has the same id.
func (t *teller) publish(ctx context.Context, x *index, changes []entityChange, seq int64) error {
	if len(changes) == 0 {
		return nil
	}
	prints, ids := x.prints(), make([]string, len(changes))
	for i, c := range changes {
		p := prints[c.ref()]
		h := sha256.Sum256(fmt.Appendf(nil, "%d\n%s\n%s\n%s\n%x", seq, c.Change, c.Kind, c.ref(), p))
		ids[i] = hex.EncodeToString(h[:16])
	}
	ctx, cancel := context.WithTimeout(ctx, tellerSend)
	defer cancel()
	err := t.send(ctx, changes, ids)
	if err != nil && !t.failing {
		slog.Warn("cannot publish the catalog's changes yet; trying again", "err", err, "changes", len(changes))
	}
	t.failing = err != nil
	return err
}

func lastTold(tx *store.Tx) (hash string, seq int64, err error) {
	err = tx.Row(`SELECT hash, seq FROM told WHERE one = 1`, nil, &hash, &seq)
	if errors.Is(err, store.ErrNoRows) {
		err = nil
	}
	return hash, seq, err
}

var errTold = errors.New("another replica told of changes meanwhile")

// load reads what telling seq told. Its names are nil when that isn't known.
func (t *teller) load(ctx context.Context, seq int64) (*served, error) {
	var was served
	err := t.db.Tx(ctx, func(tx *store.Tx) error {
		was = served{prints: map[string][sha256.Size]byte{}, names: map[string]string{}}
		if err := tx.Each(`SELECT ref, print, kind_name FROM told_entities`, nil, func(scan func(...any) error) error {
			var ref, print, name string
			if err := scan(&ref, &print, &name); err != nil {
				return err
			}
			var p [sha256.Size]byte
			_, _ = hex.Decode(p[:], []byte(print)) // a wrong one shows in the hash
			was.prints[ref] = p
			kind, _, _ := strings.Cut(ref, ":")
			was.names[kind] = name
			return nil
		}); err != nil {
			return err
		}
		hash, now, err := lastTold(tx)
		if err == nil && now != seq {
			err = errTold
		}
		if err == nil && printsHash(was.prints) != hash {
			was = served{}
		}
		return err
	})
	return &was, err
}

// save keeps that x was told, after telling seq, which told was; nil when
// that isn't known.
func (t *teller) save(ctx context.Context, x *index, hash string, seq int64, was *served) error {
	now := x.served()
	err := t.db.Tx(ctx, func(tx *store.Tx) error {
		n, err := tx.Exec(`INSERT INTO told (one, hash, seq) VALUES (1, ?, ?)
			ON CONFLICT (one) DO UPDATE SET hash = excluded.hash, seq = excluded.seq WHERE told.seq = ?`, hash, seq+1, seq)
		if err != nil {
			return err
		}
		if n == 0 {
			return errTold
		}
		if was == nil || was.names == nil {
			if _, err := tx.Exec(`DELETE FROM told_entities`); err != nil {
				return err
			}
			was = &served{}
		}
		var gone, changed []any
		for ref := range was.prints {
			if _, ok := now.prints[ref]; !ok {
				gone = append(gone, ref)
			}
		}
		for ref, p := range now.prints {
			if old, ok := was.prints[ref]; !ok || old != p {
				kind, _, _ := strings.Cut(ref, ":")
				changed = append(changed, ref, hex.EncodeToString(p[:]), now.names[kind])
			}
		}
		for part := range slices.Chunk(gone, tellerRows) {
			if _, err := tx.Exec(`DELETE FROM told_entities WHERE ref IN (?`+strings.Repeat(`, ?`, len(part)-1)+`)`, part...); err != nil {
				return err
			}
		}
		for part := range slices.Chunk(changed, 3*tellerRows) {
			if _, err := tx.Exec(`INSERT INTO told_entities (ref, print, kind_name) VALUES (?, ?, ?)`+strings.Repeat(`, (?, ?, ?)`, len(part)/3-1)+`
				ON CONFLICT (ref) DO UPDATE SET print = excluded.print, kind_name = excluded.kind_name`, part...); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	t.told, t.toldSeq, t.early, t.oldest = &now, seq+1, nil, time.Time{}
	return nil
}
