package main

import (
	"context"
	"database/sql"
	"time"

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
const holdMatch = `h.released = 0
	AND (h.actor = '' OR h.actor = e.actor)
	AND (h.resource = '' OR h.resource = e.resource OR h.resource = e.owner)
	AND (h.type = '' OR e.type GLOB h.type)
	AND (h.correlation = '' OR h.correlation = e.correlation)
	AND (h.from_time = 0 OR e.time >= h.from_time)
	AND (h.to_time = 0 OR e.time < h.to_time)`

func nanos(t *time.Time) int64 {
	if t == nil {
		return 0
	}
	return t.UnixNano()
}

// setHolds replaces the copy of the holds with those core sent, the active
// ones, in tx.
func setHolds(ctx context.Context, tx *sql.Tx, holds []specaudit.Hold) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM holds`); err != nil {
		return err
	}
	for _, h := range holds {
		if !h.Active() {
			continue
		}
		if _, err := tx.ExecContext(ctx, `INSERT OR REPLACE INTO holds (id, created, created_by, reason, actor, resource, type, correlation, from_time, to_time, review_by)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, h.ID, h.Created.UnixNano(), h.CreatedBy, h.Reason, h.Actor, h.Resource, h.Type, h.CorrelationID,
			nanos(h.From), nanos(h.To), nanos(h.ReviewBy)); err != nil {
			return err
		}
	}
	return nil
}

// activeHolds counts the holds core last sent.
func (s *store) activeHolds(ctx context.Context) (n int64, err error) {
	err = s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM holds WHERE released = 0`).Scan(&n)
	return n, err
}

// holdsOn are the active holds covering one event.
func (s *store) holdsOn(ctx context.Context, instance string, seq uint64) ([]holdRef, error) {
	rs, err := s.db.QueryContext(ctx, `SELECT h.id, h.reason FROM events e JOIN holds h ON `+holdMatch+`
		WHERE e.instance = ? AND e.seq = ? ORDER BY h.created`, instance, seq)
	if err != nil {
		return nil, err
	}
	defer rs.Close()
	var out []holdRef
	for rs.Next() {
		var h holdRef
		if err := rs.Scan(&h.ID, &h.Reason); err != nil {
			return nil, err
		}
		out = append(out, h)
	}
	return out, rs.Err()
}

// countHolds sets the gauge of active holds.
func (s *server) countHolds(ctx context.Context) {
	if n, err := s.store.activeHolds(ctx); err == nil {
		s.m.holds.WithLabelValues().Set(float64(n))
	}
}
