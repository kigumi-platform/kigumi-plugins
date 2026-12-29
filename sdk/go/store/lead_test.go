package store_test

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/store"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/store/storetest"
)

// One replica leads at a time; another does when it stops or its lease is
// taken, never both.
func TestLead(t *testing.T) {
	store.ShortLeases(t)
	storetest.Run(t, ms(v1), func(t *testing.T, e *storetest.Env) {
		if e.Engine == store.SQLite {
			ran := false
			e.Open(t).Lead(t.Context(), "x", func(context.Context) { ran = testutil.ToFloat64(store.LeaseHeld.WithLabelValues("x")) == 1 })
			if !ran {
				t.Error("not run, or not counted")
			}
			return
		}
		var now, most atomic.Int32
		led := make(chan int, 100)
		var wg sync.WaitGroup
		var stops []context.CancelFunc
		var dbs []*store.DB
		for i := range 3 {
			db := e.Open(t)
			ctx, stop := context.WithCancel(t.Context())
			stops, dbs = append(stops, stop), append(dbs, db)
			wg.Go(func() {
				db.Lead(ctx, "x", func(ctx context.Context) {
					if n := now.Add(1); n > most.Load() {
						most.Store(n)
					}
					led <- i
					<-ctx.Done()
					time.Sleep(300 * time.Millisecond) // what it was doing, for longer than the others wait to ask
					now.Add(-1)
				})
			})
		}
		t.Cleanup(wg.Wait) // none still leads when the leases' times are set back
		next := func() int {
			t.Helper()
			select {
			case i := <-led:
				return i
			case <-time.After(10 * time.Second):
				t.Fatal("nobody leads")
				return 0
			}
		}
		first := next()
		// Renewed past its time, it stays. When the server stalls, it rightly
		// stops and another leads: then that one is to stay.
		for stays, tries := false, 1; !stays; tries++ {
			select {
			case i := <-led:
				if tries == 5 {
					t.Fatalf("%d leads after %d: none keeps the lease", i, first)
				}
				first = i
			case <-time.After(2 * time.Second):
				stays = true
			}
		}
		stops[first]() // stopped: handed on
		second := next()
		if second == first {
			t.Error("the stopped one leads again")
		}
		// One that lost it, as after a long pause, stops at once.
		if _, err := dbs[second].Exec(t.Context(), `UPDATE kigumi_leases SET holder = 'crashed'`); err != nil {
			t.Fatal(err)
		}
		next() // once the time of the one that crashed is over
		for _, stop := range stops {
			stop()
		}
		wg.Wait()
		if v := testutil.ToFloat64(store.LeaseHeld.WithLabelValues("x")); v != 0 {
			t.Errorf("store_lease_held is %v with nobody leading", v)
		}
		if most.Load() != 1 {
			t.Errorf("%d led at once", most.Load())
		}
	})
}

// Parts count for themselves, so an SDK package's change does not renumber
// a plugin's.
func TestParts(t *testing.T) {
	part := store.Of("p", []store.Migration{{Version: 1, Name: "init", SQL: `CREATE TABLE p (a BIGINT)`}})
	storetest.Run(t, store.Join(ms(v1), part), func(t *testing.T, e *storetest.Env) {
		db := e.Open(t)
		db.Close()
		e.Opts.Migrations = store.Join(ms(v1), part, store.Of("p", []store.Migration{{Version: 2, Name: "more", SQL: `CREATE TABLE p2 (a BIGINT)`}}))
		db = e.Open(t)
		if _, err := db.Exec(t.Context(), `INSERT INTO p2 (a) VALUES (1)`); err != nil {
			t.Error(err)
		}
	})
}
