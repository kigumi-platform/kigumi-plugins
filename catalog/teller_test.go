package main

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/store"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/store/storetest"
)

// aTeller is a replica's teller, with what it told and how often it had the
// sources read.
type aTeller struct {
	*teller
	x     *index
	told  []string
	reads int
}

func (a *aTeller) serve(ents ...*Entity) {
	old := a.x
	a.x = buildIndex(ents, nil)
	a.x.complete = true
	a.swapped(a.x, entityChanges(old, a.x))
}

func (a *aTeller) took() string { s := strings.Join(a.told, " "); a.told = nil; return s }

// TestTeller: a change is told once, by one replica, when all serve it; a
// slow replica holds it back only so long; a new leader tells what may have
// been missed.
func TestTeller(t *testing.T) {
	url := storetest.Schema(t)
	now := time.Now()
	var dbs []*store.DB
	open := func() *aTeller {
		db, err := store.Open(t.Context(), store.Options{URL: url, Migrations: migrations})
		if err != nil || db.Err() != nil {
			t.Fatal(err, db.Err())
		}
		t.Cleanup(func() { db.Close() })
		dbs = append(dbs, db)
		a := &aTeller{}
		a.teller = newTeller(db, func(cs []entityChange) {
			for _, c := range cs {
				a.told = append(a.told, c.Change+":"+c.Kind+"/"+c.Name)
			}
		}, func() { a.reads++ })
		a.now = func() time.Time { return now }
		return a
	}
	a, b := open(), open()
	step := func(as ...*aTeller) {
		t.Helper()
		for _, x := range as {
			if err := x.step(context.Background()); err != nil {
				t.Fatal(err)
			}
		}
	}
	a.serve(comp("one", "x"))
	b.serve(comp("one", "x"))
	a.lead(true)
	step(a, b, a)
	if a.took()+b.took() != "" {
		t.Error("the first start tells of changes")
	}

	// a has a change first: told once b has it, and b reads at once.
	a.serve(comp("one", "y"))
	step(a, b, a)
	if s := a.took(); s != "" || b.reads != 1 || a.reads != 0 {
		t.Errorf("told %q with a replica behind; reads %d, %d", s, a.reads, b.reads)
	}
	b.serve(comp("one", "y"))
	step(b, a, b)
	if s := a.took() + "|" + b.took(); s != "updated:component/one|" {
		t.Errorf("told %q", s)
	}
	step(a, b)

	// b has one first: a reads, and tells once it has it.
	b.serve(comp("one", "y"), comp("two", "y"))
	step(b, a)
	if a.reads != 1 || a.took()+b.took() != "" {
		t.Errorf("the leader is behind: reads %d", a.reads)
	}
	a.serve(comp("one", "y"), comp("two", "y"))
	step(a)
	if s := a.took(); s != "created:component/two" {
		t.Errorf("told %q", s)
	}

	// b stays behind: told after a while, and again once it is not.
	a.serve(comp("two", "y"))
	step(a, b)
	now = now.Add(tellerWait + time.Second)
	step(b, a)
	if s := a.took(); s != "deleted:component/one" {
		t.Errorf("after the wait: %q", s)
	}
	step(b, a)
	if s := a.took(); s != "" {
		t.Errorf("again though b is behind: %q", s)
	}
	b.serve(comp("two", "y"))
	step(b, a)
	if s := a.took(); s != "deleted:component/one" {
		t.Errorf("b has it: %q", s)
	}
	step(a, b)

	// a goes with a change it did not tell: b says that many changed. One
	// that takes over with nothing missed says nothing.
	a.lead(false)
	b.lead(true)
	step(b)
	if s := b.took(); s != "" {
		t.Errorf("took over with nothing missed: %q", s)
	}
	b.lead(false)
	b.serve(comp("two", "z"))
	a.serve(comp("two", "z"))
	step(a)
	b.lead(true)
	step(b)
	if s := b.took(); s != "many:component/" {
		t.Errorf("took over with a change missed: %q", s)
	}

	// The database is away: each tells what it sees, what waited too.
	b.serve(comp("two", "q"))
	for _, db := range dbs {
		db.Close()
	}
	now = now.Add(tellerDBGone + time.Second)
	if b.step(context.Background()) == nil {
		t.Fatal("a closed database works")
	}
	a.serve(comp("two", "q"))
	if s := a.took() + "|" + b.took(); s != "updated:component/two|updated:component/two" {
		t.Errorf("without the database: %q", s)
	}
}

// TestTellerRun: replicas that run hand the telling on when one stops.
func TestTellerRun(t *testing.T) {
	url := storetest.Schema(t)
	told := make(chan string, 10)
	start := func(name string) (*aTeller, func()) {
		db, err := store.Open(t.Context(), store.Options{URL: url, Migrations: migrations})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { db.Close() })
		a := &aTeller{}
		a.teller = newTeller(db, func(cs []entityChange) { told <- name + fmt.Sprint(len(cs)) }, func() {})
		a.serve(comp("one", "x"))
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() { defer close(done); a.run(ctx) }()
		stop := func() { cancel(); <-done }
		t.Cleanup(stop)
		return a, stop
	}
	settled := func(a *aTeller) {
		for end := time.Now().Add(15 * time.Second); ; time.Sleep(20 * time.Millisecond) {
			a.mu.Lock()
			ok := a.settled
			a.mu.Unlock()
			if ok {
				return
			}
			if time.Now().After(end) {
				t.Fatal("no leader")
			}
		}
	}
	a, stopA := start("a")
	settled(a)
	b, _ := start("b")
	a.serve(comp("one", "y"))
	b.serve(comp("one", "y"))
	if s := <-told; s != "a1" {
		t.Errorf("told by %s", s)
	}
	stopA()
	settled(b)
	b.serve(comp("one", "z"))
	select {
	case s := <-told:
		if s != "b1" {
			t.Errorf("told by %s", s)
		}
	case <-time.After(10 * time.Second):
		t.Error("nobody tells")
	}
}

// TestStatusStore: every replica answers what one was told, and the
// statuses of entities gone for a while go.
func TestStatusStore(t *testing.T) {
	storetest.Run(t, migrations, func(t *testing.T, e *storetest.Env) {
		ctx := t.Context()
		a := newStatusStore(e.Open(t))
		b := a
		if e.Engine == store.Postgres {
			b = newStatusStore(e.Open(t))
		}
		x := buildIndex([]*Entity{comp("one", "x")}, nil)
		x.complete = true
		const one, gone = "component:default/one", "component:default/gone"
		print := x.prints()[one]
		at := time.Unix(1000, 0).UTC()
		conds := []statusCondition{{Type: "Ready", Status: "True", Message: "Fine"}}
		for _, c := range []struct {
			st          *statusStore
			ref, plugin string
			want        bool
		}{{a, one, "p", true}, {b, one, "p", false}, {b, one, "q", true}, {a, gone, "p", true}} {
			if ch, err := c.st.set(ctx, c.ref, c.plugin, conds, print, at); err != nil || ch != c.want {
				t.Errorf("%s of %s: changed %v, %v", c.plugin, c.ref, ch, err)
			}
		}
		// The time moves with the status only.
		conds[0].Message = "Still"
		b.set(ctx, one, "p", conds, print, at.Add(time.Minute))
		got, err := a.of(ctx, one, print)
		if err != nil || len(got) != 2 || got[0].Plugin != "p" || got[0].Conditions[0].Message != "Still" || !got[0].Conditions[0].LastTransitionTime.Equal(at) || !got[0].Updated.Equal(at.Add(time.Minute)) || got[0].Stale {
			t.Fatalf("%+v, %v", got, err)
		}
		if got, _ = a.of(ctx, one, [32]byte{1}); !got[0].Stale {
			t.Error("not stale after the entity changed")
		}
		if err := b.clear(ctx, one, "q"); err != nil {
			t.Fatal(err)
		}
		if got, _ = a.of(ctx, one, print); len(got) != 1 {
			t.Errorf("after a clear: %+v", got)
		}

		left := func() (out []string) {
			for _, ref := range []string{one, gone} {
				if l, _ := a.of(ctx, ref, print); len(l) > 0 {
					out = append(out, ref)
				}
			}
			return out
		}
		partial := buildIndex(nil, nil)
		for _, c := range []struct {
			what string
			x    *index
			now  time.Time
			want []string
		}{
			{"a replica that has not read every source", partial, at.Add(time.Hour), []string{one, gone}},
			{"one reported just now", x, at.Add(time.Minute), []string{one, gone}},
			{"looked a moment ago", x, at.Add(2 * time.Minute), []string{one, gone}},
			{"gone for long", x, at.Add(time.Hour), []string{one}},
		} {
			if err := a.prune(ctx, c.x, c.now); err != nil || !slices.Equal(left(), c.want) {
				t.Errorf("%s: %v, %v", c.what, left(), err)
			}
		}
		if a.n != 1 {
			t.Errorf("counts %d", a.n)
		}
	})
}
