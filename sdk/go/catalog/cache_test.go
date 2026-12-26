package catalog

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"
)

// A slow catalog holds nobody up who has an answer already, asks are made
// once however many wait, and the newer answer shows once it is in.
func TestCacheSlow(t *testing.T) {
	now := time.Unix(0, 0)
	hold, fetches := make(chan struct{}), atomic.Int32{}
	c := &Cache[int32]{What: "things", TTL: time.Minute, Now: func() time.Time { return now },
		Fetch: func(context.Context) (int32, bool, error) {
			n := fetches.Add(1)
			if n > 1 {
				<-hold
			}
			return n, true, nil
		}}
	if v, ok := c.Load(t.Context()); v != 1 || !ok {
		t.Fatalf("first: %d %v", v, ok)
	}
	now = now.Add(time.Hour)
	start := time.Now()
	for range 5 {
		if v, ok := c.Load(t.Context()); v != 1 || !ok {
			t.Errorf("while slow: %d %v", v, ok)
		}
	}
	if d := time.Since(start); d > 2*staleWait || fetches.Load() != 2 {
		t.Errorf("five loads took %s and %d reads", d, fetches.Load())
	}
	close(hold)
	for i := 0; ; i++ {
		if v, _ := c.Load(t.Context()); v == 2 {
			break
		}
		if i > 200 {
			t.Fatal("the newer answer never showed")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// Without an answer a Load waits as long as its request does; the read goes
// on for the others.
func TestCacheSlowFirst(t *testing.T) {
	hold := make(chan struct{})
	c := &Cache[int]{What: "things", TTL: time.Minute, Fetch: func(ctx context.Context) (int, bool, error) {
		select {
		case <-hold:
			return 7, true, nil
		case <-ctx.Done():
			return 0, false, errors.New("the read ended with the request")
		}
	}}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	if v, ok := c.Load(ctx); v != 0 || ok {
		t.Errorf("a request that left: %d %v", v, ok)
	}
	close(hold)
	if v, ok := c.Load(t.Context()); v != 7 || !ok {
		t.Errorf("then: %d %v", v, ok)
	}
}

// What was being read when the cache was forgotten is not kept.
func TestCacheForgetDuringRead(t *testing.T) {
	hold, fetches := make(chan struct{}), atomic.Int32{}
	c := &Cache[int32]{What: "things", TTL: time.Minute, Fetch: func(context.Context) (int32, bool, error) {
		n := fetches.Add(1)
		if n == 1 {
			<-hold
		}
		return n, true, nil
	}}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	c.Load(ctx)
	for fetches.Load() == 0 { // under way before it is forgotten
		time.Sleep(time.Millisecond)
	}
	c.Forget()
	if v, _ := c.Load(t.Context()); v != 2 {
		t.Errorf("after Forget: %d", v)
	}
	close(hold)
	time.Sleep(20 * time.Millisecond)
	if v, _ := c.Load(t.Context()); v != 2 {
		t.Errorf("the read from before came back: %d", v)
	}
}

// A Load whose own read is dropped by Forget reads again: it never answers
// that there is nothing.
func TestCacheForgetOwnRead(t *testing.T) {
	hold, fetches := make(chan struct{}), atomic.Int32{}
	c := &Cache[int32]{What: "things", TTL: time.Minute, Fetch: func(context.Context) (int32, bool, error) {
		n := fetches.Add(1)
		if n == 1 {
			<-hold
		}
		return n, true, nil
	}}
	got := make(chan int32)
	go func() {
		v, complete := c.Load(t.Context())
		if !complete {
			v = -1
		}
		got <- v
	}()
	for fetches.Load() == 0 {
		time.Sleep(time.Millisecond)
	}
	c.Forget()
	close(hold)
	if v := <-got; v != 2 {
		t.Errorf("got %d, want what the second read answered", v)
	}
}
