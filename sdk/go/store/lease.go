package store

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"log/slog"
	"time"
)

// A lease lets one replica at a time do what must not be done twice, or
// has an order. SQLite needs none: its file is one plugin's. PostgreSQL's
// clock tells when one ends, so replicas' own clocks need not agree.
const leaseTable = `CREATE TABLE IF NOT EXISTS kigumi_leases (
	name   TEXT PRIMARY KEY,
	holder TEXT NOT NULL,
	until  BIGINT NOT NULL
)`

// How long a lease lasts, how often its holder renews it and the others
// ask for it, and when a holder that could not renew it stops: well before
// another can have it. Variables for tests.
var (
	leaseFor   = 30 * time.Second
	leaseEvery = 5 * time.Second
	leaseStop  = 20 * time.Second
)

const pgNow = `CAST(EXTRACT(EPOCH FROM clock_timestamp()) * 1000000000 AS BIGINT)`

// Lead runs do while this replica holds the lease name, again each time it
// gets it back, until ctx ends. do's context ends when the lease is lost;
// do then returns soon, and what it still does must be safe to do twice.
// A replica that stops hands the lease on; after one that crashed, another
// has it within 30 seconds.
func (d *DB) Lead(ctx context.Context, name string, do func(context.Context)) {
	held := leaseHeld.WithLabelValues(name)
	held.Set(0)
	if d.engine == SQLite {
		held.Set(1)
		defer held.Set(0)
		do(ctx)
		return
	}
	b := make([]byte, 8)
	rand.Read(b)
	holder := hex.EncodeToString(b)
	for ctx.Err() == nil {
		asked := time.Now()
		if ok, err := d.lease(ctx, name, holder); err == nil && ok {
			slog.Debug("holds the lease", "lease", name)
			held.Set(1)
			d.hold(ctx, name, holder, asked, do)
			held.Set(0)
		}
		select {
		case <-ctx.Done():
		case <-time.After(leaseEvery):
		}
	}
}

// lease takes or renews the lease, unless another has it.
func (d *DB) lease(ctx context.Context, name, holder string) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, leaseEvery)
	defer cancel()
	n, err := d.Exec(ctx, `INSERT INTO kigumi_leases (name, holder, until) VALUES (?, ?, `+pgNow+` + ?)
		ON CONFLICT (name) DO UPDATE SET holder = excluded.holder, until = excluded.until
		WHERE kigumi_leases.holder = excluded.holder OR kigumi_leases.until < `+pgNow, name, holder, leaseFor.Nanoseconds())
	return n == 1, err
}

// hold runs do and renews the lease, had since renewed, until do returns.
func (d *DB) hold(ctx context.Context, name, holder string, renewed time.Time, do func(context.Context)) {
	run, stop := context.WithCancel(ctx)
	defer stop()
	done := make(chan struct{})
	go func() { defer close(done); do(run) }()
	t := time.NewTicker(leaseEvery)
	defer t.Stop()
	for held := true; held; {
		select {
		case <-done:
			held = false
		case <-ctx.Done():
			held = false
		case <-t.C:
			asked := time.Now()
			ok, err := d.lease(ctx, name, holder)
			switch {
			case err == nil && ok:
				renewed = asked
			case err == nil:
				slog.Warn("another replica took the lease; stopping its work here", "lease", name)
				held = false
			case time.Since(renewed) > leaseStop:
				slog.Warn("can't renew the lease; stopping its work here until it can", "lease", name, "error", err)
				held = false
			}
		}
	}
	stop()
	<-done
	// Handed on only once the work has stopped.
	end, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer cancel()
	_, _ = d.Exec(end, `DELETE FROM kigumi_leases WHERE name = ? AND holder = ?`, name, holder)
}
