package spool

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

type rig struct {
	t   *testing.T
	sp  *Spool
	mu  sync.Mutex
	did []string
}

func (r *rig) put(lane, id, group string) {
	r.t.Helper()
	if err := r.sp.Put(&Item{ID: id, Lane: lane, Received: time.Now(), Body: []byte(group)}); err != nil {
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
	}, nil)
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

func newRig(t *testing.T, dir string) *rig {
	sp, err := Open(dir, 100)
	if err != nil {
		t.Fatal(err)
	}
	return &rig{t: t, sp: sp}
}

// A host that doesn't answer holds up no other.
func TestLanes(t *testing.T) {
	r := newRig(t, t.TempDir())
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
	if !r.sp.Has("slow", "s1") || r.sp.Has("fast", "f2") || r.sp.Has("new", "n1") {
		t.Error("the slow lane held up another")
	}
	close(free)
}

// An item that waits holds up its repository's, in order, and no others.
func TestLater(t *testing.T) {
	r := newRig(t, t.TempDir())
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
// a restart. What was half written or is damaged holds up nothing.
func TestRestart(t *testing.T) {
	dir := t.TempDir()
	r := newRig(t, dir)
	r.put("gh", "a", "")
	time.Sleep(time.Millisecond)
	r.put("gh", "b", "")
	ctx, cancel := context.WithCancel(t.Context())
	began := make(chan struct{})
	r.work(ctx, func(ctx context.Context, _ *Item) error {
		close(began)
		<-ctx.Done()
		return errors.New("cut short")
	})
	<-began
	cancel()
	for name, body := range map[string]string{".tmp-1~gh~x.json": "{", "00~gh~bad.json": "{"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	r = newRig(t, dir)
	if r.sp.Depth() != 3 || !r.sp.Has("gh", "a") {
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
	for end := time.Now().Add(5 * time.Second); r.sp.Depth() > 0 && time.Now().Before(end); time.Sleep(time.Millisecond) {
	}
	left, _ := os.ReadDir(dir)
	if len(left) != 1 || !strings.HasPrefix(left[0].Name(), ".bad-") {
		t.Errorf("left %v", left)
	}
}

func TestPut(t *testing.T) {
	r := newRig(t, t.TempDir())
	if err := r.sp.Put(&Item{Lane: "../x", ID: "a"}); err == nil {
		t.Error("a lane outside the directory")
	}
	r.sp.SetMax(1)
	r.put("gh", SafeID("a b/../c~d"), "")
	if err := r.sp.Put(&Item{Lane: "gh", ID: "z"}); !errors.Is(err, ErrFull) {
		t.Errorf("past the limit: %v", err)
	}
}
