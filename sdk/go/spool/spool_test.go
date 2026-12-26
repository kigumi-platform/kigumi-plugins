package spool

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/store"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/store/storetest"
)

type rig struct {
	t   *testing.T
	sp  *Spool
	mu  sync.Mutex
	did []string
}

func (r *rig) put(lane, id, group string) {
	r.t.Helper()
	if err := r.sp.Put(r.t.Context(), &Item{ID: id, Lane: lane, Received: time.Now(), Body: []byte(group)}); err != nil {
		r.t.Fatal(err)
	}
}

func (r *rig) work(ctx context.Context, do func(context.Context, *Item) error) {
	go r.sp.Work(ctx, func(it *Item) string { return string(it.Body) }, func(ctx context.Context, it *Item) error {
		if err := do(ctx, it); err != nil {
			return err
		}
		r.mu.Lock()
		r.did = append(r.did, it.ID)
		r.mu.Unlock()
		return nil
	})
}

func (r *rig) wait(want ...string) {
	r.t.Helper()
	for end := time.Now().Add(10 * time.Second); ; time.Sleep(time.Millisecond) {
		r.mu.Lock()
		got := slices.Clone(r.did)
		r.mu.Unlock()
		if slices.Equal(got, want) {
			return
		}
		if time.Now().After(end) {
			r.t.Fatalf("worked on %v, want %v", got, want)
		}
	}
}

func newRig(t *testing.T, e *storetest.Env) *rig { return &rig{t: t, sp: New(e.Open(t), 100)} }

func (r *rig) has(lane, id string) bool {
	r.t.Helper()
	ok, err := r.sp.Has(r.t.Context(), lane, id)
	if err != nil {
		r.t.Fatal(err)
	}
	return ok
}

func (r *rig) empty() {
	r.t.Helper()
	for end := time.Now().Add(5 * time.Second); r.sp.Depth() > 0; time.Sleep(time.Millisecond) {
		if time.Now().After(end) {
			r.t.Fatalf("%d left", r.sp.Depth())
		}
	}
}

// A host that doesn't answer holds up no other.
func TestLanes(t *testing.T) { storetest.Run(t, Migrations, testLanes) }

func testLanes(t *testing.T, e *storetest.Env) {
	r := newRig(t, e)
	free := make(chan struct{})
	r.put("slow", "s1", "")
	r.put("fast", "f1", "")
	r.work(t.Context(), func(_ context.Context, it *Item) error {
		if it.Lane == "slow" {
			<-free
		}
		return nil
	})
	r.wait("f1")
	r.put("fast", "f2", "")
	r.put("new", "n1", "") // a lane of no item before
	for end := time.Now().Add(5 * time.Second); r.sp.Depth() > 1 && time.Now().Before(end); time.Sleep(time.Millisecond) {
	}
	if !r.has("slow", "s1") || r.has("fast", "f2") || r.has("new", "n1") {
		t.Error("the slow lane held up another")
	}
	close(free)
}

// An item that waits holds up its repository's, in order, and no others.
func TestLater(t *testing.T) { storetest.Run(t, Migrations, testLater) }

func testLater(t *testing.T, e *storetest.Env) {
	r := newRig(t, e)
	r.put("gh", "a1", "a")
	r.put("gh", "a2", "a")
	r.put("gh", "b1", "b")
	tries := 0
	r.work(t.Context(), func(_ context.Context, it *Item) error {
		if it.ID == "a1" {
			if tries++; tries == 1 {
				return &Later{errors.New("not yet")}
			}
		}
		return nil
	})
	r.wait("b1", "a1", "a2")
}

// Items stay until worked on: through an error, a stop in the middle and
// a restart.
func TestRestart(t *testing.T) { storetest.Run(t, Migrations, testRestart) }

func testRestart(t *testing.T, e *storetest.Env) {
	db, err := store.Open(t.Context(), e.Opts)
	if err != nil {
		t.Fatal(err)
	}
	r := &rig{t: t, sp: New(db, 100)}
	r.put("gh", "a", "")
	r.put("gh", "b", "")
	ctx, cancel := context.WithCancel(t.Context())
	began, ended := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(ended)
		r.sp.Work(ctx, func(*Item) string { return "" }, func(ctx context.Context, _ *Item) error {
			close(began)
			<-ctx.Done()
			return errors.New("cut short")
		})
	}()
	<-began
	cancel()
	<-ended
	db.Close()
	r = newRig(t, e)
	if r.sp.Depth() != 2 || !r.has("gh", "a") {
		t.Fatalf("%d wait", r.sp.Depth())
	}
	failed := false
	r.work(t.Context(), func(context.Context, *Item) error {
		if !failed {
			failed = true
			return errors.New("away")
		}
		return nil
	})
	r.wait("a", "b")
	r.empty()
}

func TestPut(t *testing.T) { storetest.Run(t, Migrations, testPut) }

func testPut(t *testing.T, e *storetest.Env) {
	r := newRig(t, e)
	in := Item{Lane: "gh", ID: "x", Source: "direct", Received: time.Now().UTC(), Header: map[string][]string{"A": {"b"}}, Body: []byte{0, 255}, Confirmed: true}
	for range 2 { // sent again, it is one
		if err := r.sp.Put(t.Context(), &in); err != nil {
			t.Fatal(err)
		}
	}
	if n := r.sp.Depth(); n != 1 {
		t.Errorf("%d wait", n)
	}
	got, err := (&lane{sp: r.sp, name: "gh"}).read(t.Context(), "x")
	if err != nil || !reflect.DeepEqual(*got, in) {
		t.Errorf("read %+v, %v", got, err)
	}
	r.sp.SetMax(1)
	if err := r.sp.Put(t.Context(), &Item{Lane: "gh", ID: "z"}); !errors.Is(err, ErrFull) {
		t.Errorf("past the limit: %v", err)
	}
	if !r.sp.Full() {
		t.Error("not full")
	}
	if id := SafeID("a b/../c~d"); id != "a_b____c_d" {
		t.Error(id)
	}
	if id := SafeID(strings.Repeat("x", 5000)); len(id) != 64 {
		t.Errorf("%d long", len(id))
	}
}

// Of two replicas one works, on what either took and in order, and the
// other goes on when it stops.
func TestReplicas(t *testing.T) {
	storetest.Run(t, Migrations, func(t *testing.T, e *storetest.Env) {
		if e.Engine == store.SQLite {
			t.Skip("one plugin has the file")
		}
		a, b := newRig(t, e), newRig(t, e)
		ctx, cancel := context.WithCancel(t.Context())
		none := func(context.Context, *Item) error { return nil }
		a.work(ctx, none)
		a.put("gh", "1", "g")
		a.wait("1")
		b.work(t.Context(), none)
		b.put("gh", "2", "g")
		a.wait("1", "2")
		cancel()
		b.put("gh", "3", "g")
		b.wait("3")
		b.empty()
	})
}
