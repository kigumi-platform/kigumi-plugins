package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
	"time"

	records "kigumi.sadman.xyz/kigumi-plugins/sdk/go/store"
	specaudit "kigumi.sadman.xyz/kigumi/spec/audit"
)

// Legal holds are core's: placed and released through core's API (the
// page's Legal holds calls it), each an event of the trail. Core sends the
// active ones with each batch, and the store keeps a copy of them, so that
// it keeps the events they cover past its retention as core's log does,
// and can say which holds keep an event.

// holdRef is a hold as an event's details name it.
type holdRef struct {
	ID     string `json:"id"`
	Reason string `json:"reason"`
}

// holdMatch is SQL true when hold h covers event e; Hold.Covers says the
// same in Go.
const holdMatch = `(h.actor = '' OR h.actor = e.actor)
	AND (h.resource = '' OR h.resource = e.resource OR h.resource = e.owner)
	AND (h.type = '' OR e.type LIKE h.type ESCAPE '\')
	AND (h.correlation = '' OR h.correlation = e.correlation)
	AND (h.from_time = 0 OR e.time >= h.from_time)
	AND (h.to_time = 0 OR e.time < h.to_time)`

func nanos(t *time.Time) int64 {
	if t == nil {
		return 0
	}
	return t.UnixNano()
}

// typeLike is the LIKE pattern of a type, or a prefix of types ending in *,
// as rules and holds name them. Types are in lower case, so SQLite, whose
// LIKE takes no notice of case, finds the same.
func typeLike(t string) string {
	if p, ok := strings.CutSuffix(t, "*"); ok {
		return escapeLike(p) + "%"
	}
	return escapeLike(t)
}

// holdsAhead is how far core's clock may be ahead of this one.
const holdsAhead = 5 * time.Minute

// setHolds replaces the copy of the holds with those core sent, the active
// ones as of at, unless they are the same or it has later ones: another
// replica's batch may have come first.
func setHolds(tx *records.Tx, holds []specaudit.Hold, at time.Time) error {
	active := map[string]specaudit.Hold{}
	for _, h := range holds {
		if h.Active() {
			active[h.ID] = h
		}
	}
	b, err := json.Marshal(active)
	if err != nil {
		return err
	}
	sum := sha256.Sum256(b)
	now, was := hex.EncodeToString(sum[:]), ""
	var wasAt int64
	if err := tx.Row(`SELECT holds, holds_at FROM state WHERE one = 1`, nil, &was, &wasAt); err != nil {
		return err
	}
	if !at.IsZero() {
		// A time that has not come is of a clock that was wrong.
		if at.UnixNano() < wasAt && wasAt < time.Now().Add(holdsAhead).UnixNano() {
			return nil
		}
		if _, err := tx.Exec(`UPDATE state SET holds_at = ? WHERE one = 1`, at.UnixNano()); err != nil {
			return err
		}
	}
	if was == now {
		return nil
	}
	if _, err := tx.Exec(`DELETE FROM holds`); err != nil {
		return err
	}
	for _, h := range active {
		if _, err := tx.Exec(`INSERT INTO holds (id, created, reason, actor, resource, type, correlation, from_time, to_time)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`, h.ID, h.Created.UnixNano(), records.Text(h.Reason), records.Text(h.Actor), records.Text(h.Resource),
			records.Text(typeLike(h.Type)), records.Text(h.CorrelationID), nanos(h.From), nanos(h.To)); err != nil {
			return err
		}
	}
	_, err = tx.Exec(`UPDATE state SET holds = ? WHERE one = 1`, now)
	return err
}

// activeHolds counts the holds core last sent.
func (s *store) activeHolds(ctx context.Context) (n int64, err error) {
	err = s.db.Row(ctx, `SELECT COUNT(*) FROM holds`, nil, &n)
	return n, err
}

// holdsOn are the active holds covering one event.
func (s *store) holdsOn(ctx context.Context, instance string, seq uint64) ([]holdRef, error) {
	var out []holdRef
	err := s.db.Each(ctx, `SELECT h.id, h.reason FROM events e JOIN holds h ON `+holdMatch+`
		WHERE e.instance = ? AND e.seq = ? ORDER BY h.created, h.id`, []any{instance, seq}, func(scan func(...any) error) error {
		var h holdRef
		err := scan(&h.ID, &h.Reason)
		out = append(out, h)
		return err
	})
	return out, err
}

// countHolds sets the gauge of active holds.
func (s *server) countHolds(ctx context.Context) {
	if n, err := s.store.activeHolds(ctx); err == nil {
		s.m.holds.WithLabelValues().Set(float64(n))
	}
}
