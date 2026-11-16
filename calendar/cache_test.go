package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/identity"
)

const opsAnswer = `{"layers":[{"id":"maint","title":"Maintenance"}],"events":[],"complete":true}`

// clock replaces the plugin's clock with one the test moves.
func (g *rig) clock() *time.Time {
	now := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	g.s.now = func() time.Time { return now }
	return &now
}

func TestCacheKeeps(t *testing.T) {
	g := newRig(t, "")
	now := g.clock()
	g.withSchedules()
	src := &fakeSource{name: "ops", answer: opsAnswer}
	g.core.sources = []*fakeSource{src}
	g.events(alice, jan)
	g.events(alice, jan)
	if n := g.core.asked(src); n != 1 || len(g.core.catalogAs) != 1 {
		t.Errorf("asked the source %d times, the catalog %d; want once each", n, len(g.core.catalogAs))
	}
	// Each person's answers are their own, and each range's and entity's.
	g.events(who{sub: "user:default/bob"}, jan)
	g.events(alice, jan+"&entity=group:default/platform")
	g.events(alice, "from=2027-01-01T00:00:00Z&to=2027-01-02T00:00:00Z")
	if n := g.core.asked(src); n != 4 {
		t.Errorf("asked %d times, want once for each of four", n)
	}
	// Until the time is up.
	*now = now.Add(defaultCacheTTL - time.Second)
	g.events(alice, jan)
	if n := g.core.asked(src); n != 4 {
		t.Errorf("asked %d times before the time is up", n)
	}
	*now = now.Add(time.Second)
	g.events(alice, jan)
	if n := g.core.asked(src); n != 5 || len(g.core.catalogAs) != 5 {
		t.Errorf("asked the source %d times, the catalog %d, after the time is up; want 5", n, len(g.core.catalogAs))
	}
}

func TestCacheSourceSays(t *testing.T) {
	g := newRig(t, "")
	now := g.clock()
	short := &fakeSource{name: "short", answer: opsAnswer, cacheControl: "private, max-age=10"}
	never := &fakeSource{name: "never", answer: opsAnswer, cacheControl: "no-store"}
	down := &fakeSource{name: "down", code: http.StatusServiceUnavailable}
	g.core.sources = []*fakeSource{short, never, down}
	g.events(alice, jan)
	g.events(alice, jan)
	if a, b, c := g.core.asked(short), g.core.asked(never), g.core.asked(down); a != 1 || b != 2 || c != 1 {
		t.Errorf("asked short %d, never %d, down %d; want 1, 2, 1", a, b, c)
	}
	// A failure is kept a few seconds; max-age=10 ten.
	*now = now.Add(errorTTL)
	g.events(alice, jan)
	if a, c := g.core.asked(short), g.core.asked(down); a != 1 || c != 2 {
		t.Errorf("after %v: short %d, down %d; want 1, 2", errorTTL, a, c)
	}
	*now = now.Add(10*time.Second - errorTTL)
	g.events(alice, jan)
	if a := g.core.asked(short); a != 2 {
		t.Errorf("after 10s: short %d, want 2", a)
	}
}

func TestCacheOff(t *testing.T) {
	g := newRig(t, `{"cacheTTL":"0s"}`)
	src := &fakeSource{name: "ops", answer: opsAnswer}
	g.core.sources = []*fakeSource{src}
	g.events(alice, jan)
	g.events(alice, jan)
	if n := g.core.asked(src); n != 2 {
		t.Errorf("asked %d times with cacheTTL 0s, want 2", n)
	}
}

// Choices and settings apply to kept answers at once.
func TestCacheChoices(t *testing.T) {
	g := newRig(t, "")
	g.core.sources = []*fakeSource{{name: "ops", answer: opsAnswer}}
	if a := g.events(alice, jan); !a.Layers[0].On {
		t.Fatal("layer off")
	}
	g.do("PUT", "/api/calendar/prefs", `{"layers":{"ops/maint":false}}`, &alice, nil)
	if a := g.events(alice, jan); a.Layers[0].On {
		t.Error("choice not applied to a kept answer")
	}
	g.do("PUT", "/_kigumi/config", `{"layers":{"ops/maint":{"disabled":true}}}`, nil, nil)
	if a := g.events(alice, jan); len(a.Layers) != 0 {
		t.Error("setting not applied to a kept answer")
	}
	if g.core.asked(g.core.sources[0]) != 1 {
		t.Error("asked again")
	}
}

// Requests that ask the same at once share one call.
func TestCacheShared(t *testing.T) {
	g := newRig(t, "")
	gate := make(chan struct{})
	src := &fakeSource{name: "ops", answer: opsAnswer, gate: gate}
	g.core.sources = []*fakeSource{src}
	var wg sync.WaitGroup
	codes := make([]int, 3)
	for i := range codes {
		wg.Go(func() { codes[i] = g.do("GET", "/api/calendar/events?"+jan, "", &alice, nil).Code })
	}
	deadline := time.Now().Add(5 * time.Second)
	for g.waiting(src) < 1 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	time.Sleep(50 * time.Millisecond) // the others reach the cache
	close(gate)
	wg.Wait()
	if n := g.core.asked(src); n != 1 || codes[0] != 200 || codes[1] != 200 || codes[2] != 200 {
		t.Errorf("asked %d times, answered %v; want once, all 200", n, codes)
	}
}

// A request that goes away does not fail the others waiting on its call.
func TestCacheRequesterGone(t *testing.T) {
	g := newRig(t, "")
	gate := make(chan struct{})
	src := &fakeSource{name: "ops", answer: opsAnswer, gate: gate}
	g.core.sources = []*fakeSource{src}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		req := httptest.NewRequest("GET", "/api/calendar/events?"+jan, nil).WithContext(ctx)
		req.Header.Set("Authorization", "Bearer "+testToken)
		req.Header.Set(identity.Header, g.identity(alice))
		g.s.ServeHTTP(httptest.NewRecorder(), req)
	}()
	deadline := time.Now().Add(5 * time.Second)
	for g.waiting(src) < 1 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	time.Sleep(50 * time.Millisecond)
	close(gate)
	<-done
	if a := g.events(alice, jan); len(a.Unavailable) != 0 || len(a.Layers) != 1 {
		t.Errorf("after the first request went away: unavailable %v, layers %v", a.Unavailable, layerIDs(a))
	}
}

// waiting answers how many calls to src the cache is waiting on.
func (g *rig) waiting(src *fakeSource) int {
	g.s.cache.mu.Lock()
	defer g.s.cache.mu.Unlock()
	n := 0
	for k, e := range g.s.cache.m {
		select {
		case <-e.done:
		default:
			if strings.HasPrefix(k, src.name+"\x00") {
				n++
			}
		}
	}
	return n
}

func TestCacheFull(t *testing.T) {
	now := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	c := newAnswerCache(func() time.Time { return now })
	c.max = 2
	calls := 0
	fetch := func() (*answer, time.Duration, error) { calls++; return &answer{}, -1, nil }
	for _, k := range []string{"a", "b", "c", "c"} {
		c.get(k, time.Minute, fetch)
	}
	if calls != 4 || len(c.m) != 2 {
		t.Errorf("full: %d calls, %d kept; want c asked each time, 2 kept", calls, len(c.m))
	}
	now = now.Add(time.Minute) // a and b are stale: swept for c
	c.get("c", time.Minute, fetch)
	c.get("c", time.Minute, fetch)
	if calls != 5 || len(c.m) != 1 {
		t.Errorf("after sweep: %d calls, %d kept; want 5, 1", calls, len(c.m))
	}
	// Errors are answered, and kept no longer than errorTTL.
	boom := errors.New("boom")
	if _, err := c.get("e", time.Minute, func() (*answer, time.Duration, error) { return nil, -1, boom }); err != boom {
		t.Errorf("err = %v", err)
	}
	if e := c.m["e"]; e == nil || !e.expires.Equal(now.Add(errorTTL)) {
		t.Errorf("error kept until %v", e)
	}
	// A source saying 0 is kept not at all.
	c.max = 10
	c.get("z", time.Minute, func() (*answer, time.Duration, error) { return &answer{}, 0, nil })
	if _, kept := c.m["z"]; kept {
		t.Error("max-age=0 kept")
	}
}

func TestMaxAge(t *testing.T) {
	for in, want := range map[string]time.Duration{
		"":                        -1,
		"max-age=60":              time.Minute,
		"private, max-age=5":      5 * time.Second,
		`max-age="7"`:             7 * time.Second,
		"Max-Age=3":               3 * time.Second,
		"no-store":                0,
		"max-age=60, no-cache":    0,
		"max-age=-1":              -1,
		"max-age=0":               0,
		"max-age=x":               -1,
		"public, must-revalidate": -1,
	} {
		h := http.Header{}
		if in != "" {
			h.Set("Cache-Control", in)
		}
		if got := maxAge(h); got != want {
			t.Errorf("maxAge(%q) = %v, want %v", in, got, want)
		}
	}
}

func TestViewerKey(t *testing.T) {
	k := func(sub string, groups ...string) string {
		return viewerKey(viewer{Identity: identity.Identity{Sub: sub, Groups: groups}})
	}
	if k("user:default/a", "g1", "g2") != k("user:default/a", "g2", "g1") {
		t.Error("group order changes the key")
	}
	for _, other := range []string{k("user:default/b", "g1", "g2"), k("user:default/a", "g1"), viewerKey(viewer{Identity: identity.Identity{Sub: "user:default/a", Groups: []string{"g1", "g2"}, Guest: true}}), viewerKey(viewer{Identity: identity.Identity{Sub: "user:default/a", Groups: []string{"g1", "g2"}, IdP: "x"}})} {
		if other == k("user:default/a", "g1", "g2") {
			t.Error("different viewers share a key")
		}
	}
	groups := []string{"g2", "g1"}
	viewerKey(viewer{Identity: identity.Identity{Sub: "s", Groups: groups}})
	if groups[0] != "g2" {
		t.Error("viewerKey sorted the identity's groups")
	}
}
