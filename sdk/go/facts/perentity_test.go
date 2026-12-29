package facts

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestPerEntity(t *testing.T) {
	now := time.Date(2026, 6, 1, 8, 0, 0, 0, time.UTC)
	var mu sync.Mutex
	reads := map[string]int{}
	var during func()
	p := &PerEntity{AtOnce: 2, now: func() time.Time { return now }, Read: func(ctx context.Context, ref string) ([]Value, []string, error) {
		mu.Lock()
		defer mu.Unlock()
		reads[ref]++
		if during != nil {
			during()
		}
		switch ref {
		case "component:default/said":
			return nil, nil, Failed("Argo CD is down.")
		case "component:default/broke":
			return nil, nil, errors.New("dial tcp 10.0.0.1")
		case "component:default/nothing":
			return nil, nil, nil
		}
		return []Value{{Name: "a.b", Value: 1.0}}, []string{"instance:default/one"}, nil
	}}
	ask := func(names ...string) string {
		var refs []string
		for _, n := range names {
			refs = append(refs, "component:default/"+n)
		}
		ans, err := p.Answer(t.Context(), Query{Entities: refs, Facts: []string{"a.b"}})
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, it := range ans.Items {
			out = append(out, strings.TrimPrefix(it.Entity, "component:default/")+" "+it.Facts[0].ObservedAt.Format("15:04"))
		}
		for _, f := range ans.Failures {
			out = append(out, strings.TrimPrefix(f.Entity, "component:default/")+": "+f.Message)
		}
		return strings.Join(out, ", ")
	}
	is := func(what, got, want string) {
		t.Helper()
		if got != want {
			t.Errorf("%s: %q, want %q", what, got, want)
		}
	}
	is("first", ask("x", "said", "y", "broke", "nothing"), "x 08:00, y 08:00, said: Argo CD is down., broke: ")
	now = now.Add(10 * time.Minute)
	is("kept, but for failures", ask("x", "said"), "x 08:00, said: Argo CD is down.")
	if reads["component:default/x"] != 1 || reads["component:default/said"] != 2 {
		t.Errorf("reads %v", reads)
	}
	if got := p.Changed("instance:default/one", "instance:default/other"); !slices.Equal(got, []string{"component:default/x", "component:default/y", "instance:default/one", "instance:default/other"}) {
		t.Errorf("changed %v", got)
	}
	is("changed", ask("x"), "x 08:10")
	now = now.Add(31 * time.Minute)
	is("too old", ask("x"), "x 08:41")
	p.Reset()
	now = now.Add(time.Minute)
	is("reset", ask("x"), "x 08:42")

	// What changes while it is read is not kept.
	p.Reset()
	during = func() { p.Changed("instance:default/one") }
	ask("x")
	during = nil
	now = now.Add(time.Minute)
	is("changed meanwhile", ask("x"), "x 08:43")
	if len(p.usedBy) != 2 || len(p.kept) != 1 {
		t.Errorf("%d %d", len(p.usedBy), len(p.kept))
	}

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	p.Reset()
	p.Read = func(ctx context.Context, _ string) ([]Value, []string, error) { return nil, nil, ctx.Err() }
	if ans, err := p.Answer(ctx, Query{Entities: []string{"a:b/c", "a:b/d", "a:b/e", "a:b/f"}}); err != nil || len(ans.Failures) != 4 {
		t.Errorf("without time: %v %v", ans, err)
	}
}

func TestChangedEvents(t *testing.T) {
	var refs []string
	for i := range maxTold {
		refs = append(refs, fmt.Sprintf("component:default/c%d", i))
	}
	if got := ChangedEvents(refs); len(got) != maxTold || got[1].Type != Changed || got[1].Subject != refs[1] {
		t.Errorf("%d", len(got))
	}
	if got := ChangedEvents(append(refs, "component:default/more")); len(got) != 1 || got[0].Subject != "" {
		t.Errorf("%v", got)
	}
}

// A tool that hangs costs one answer its time, not every one after it; Run
// reads what was missed once it is back, and says so.
func TestPerEntityAway(t *testing.T) {
	var hangs, down atomic.Bool
	var reads atomic.Int32
	p := &PerEntity{within: 50 * time.Millisecond, pause: 150 * time.Millisecond, Read: func(ctx context.Context, ref string) ([]Value, []string, error) {
		reads.Add(1)
		if hangs.Load() {
			<-ctx.Done()
			return nil, nil, Away("Dagu isn't responding.")
		}
		if down.Load() {
			return nil, nil, Away("Dagu is down.")
		}
		return []Value{{Name: "a.b", Value: 1.0}}, nil, nil
	}}
	refs := func(from int) (out []string) {
		for i := range 20 {
			out = append(out, fmt.Sprintf("component:default/c%d", from+i))
		}
		return out
	}
	ask := func(from int) *Answer {
		t.Helper()
		began := time.Now()
		ans, err := p.Answer(t.Context(), Query{Entities: refs(from), Facts: []string{"a.b"}})
		if err != nil || time.Since(began) > time.Second {
			t.Fatalf("%v after %s", err, time.Since(began))
		}
		return ans
	}
	if ans := ask(0); len(ans.Items) != 20 {
		t.Fatalf("%d", len(ans.Items))
	}
	hangs.Store(true)
	if ans := ask(20); len(ans.Failures) != 20 || ans.Failures[0].Message != "Dagu isn't responding." {
		t.Errorf("%v", ans.Failures)
	}
	was := reads.Load()
	if ans := ask(40); len(ans.Failures) != 20 || reads.Load() != was {
		t.Errorf("it still waits: %d reads", reads.Load()-was)
	}
	if ans := ask(0); len(ans.Items) != 20 {
		t.Error("what is kept is not answered")
	}
	hangs.Store(false)
	told := make(chan []string, 100)
	ctx, stop := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { defer close(done); p.Run(ctx, func(refs []string) { told <- refs }) }()
	got := map[string]bool{}
	for len(got) < 40 {
		select {
		case refs := <-told:
			for _, r := range refs {
				got[r] = true
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("told of %d", len(got))
		}
	}
	// Down, it answers at once, so nothing is paused.
	down.Store(true)
	if ans := ask(60); ans.Failures[19].Message != "Dagu is down." {
		t.Errorf("%v", ans.Failures)
	}
	down.Store(false)
	if ans := ask(80); len(ans.Items) != 20 {
		t.Error("paused though it answers")
	}
	stop()
	<-done
}
