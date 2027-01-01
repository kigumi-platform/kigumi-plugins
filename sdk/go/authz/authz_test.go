package authz

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// fakeCore answers authorize calls with answer(checks), counting calls.
func fakeCore(t *testing.T, answer func(w http.ResponseWriter, checks []Check)) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.URL.Path != "/_kigumi/cap/permission.v1/authorize" || r.Header.Get("Authorization") != "Bearer tok" || r.Header.Get("X-Kigumi-Identity") != "id" {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		var body struct{ Checks []Check }
		json.NewDecoder(r.Body).Decode(&body)
		answer(w, body.Checks)
	}))
	t.Cleanup(srv.Close)
	return srv, &calls
}

func TestAuthorize(t *testing.T) {
	srv, calls := fakeCore(t, func(w http.ResponseWriter, checks []Check) {
		res := []map[string]bool{}
		for _, c := range checks {
			res = append(res, map[string]bool{"allow": c.Permission == "a.read" && c.Resource != nil && c.Resource.Ref == "x"})
		}
		json.NewEncoder(w).Encode(map[string]any{"results": res})
	})
	c := &Client{Core: srv.URL, Token: "tok"}
	checks := make([]Check, 1500) // two calls
	for i := range checks {
		checks[i] = Check{Permission: "a.write"}
	}
	checks[0] = Check{Permission: "a.read", Resource: &Resource{Type: "t", Ref: "x"}}
	checks[1200] = checks[0]
	allow, enforced, err := c.Authorize(context.Background(), "id", checks)
	if err != nil || !enforced || len(allow) != 1500 || !allow[0] || allow[1] || !allow[1200] || calls.Load() != 2 {
		t.Fatalf("allow=%d enforced=%v err=%v calls=%d", len(allow), enforced, err, calls.Load())
	}
	if ok, err := c.Allowed(context.Background(), "id", Check{Permission: "a.write"}); ok || err != nil {
		t.Errorf("Allowed = %v, %v", ok, err)
	}
}

// A plugin that requires permissions allows nothing without them, and asks
// again each time.
func TestNoProviderRequired(t *testing.T) {
	srv, calls := fakeCore(t, func(w http.ResponseWriter, _ []Check) {
		w.WriteHeader(http.StatusNotFound)
		w.Write([]byte(`{"error":{"code":"capability_not_found","message":"no provider"}}`))
	})
	c := &Client{Core: srv.URL, Token: "tok", Required: true}
	for range 2 {
		if ok, err := c.Allowed(context.Background(), "id", Check{Permission: "a.read"}); ok || !errors.Is(err, ErrUnavailable) {
			t.Fatalf("Allowed = %v, %v", ok, err)
		}
	}
	if calls.Load() != 2 {
		t.Errorf("calls = %d, want 2", calls.Load())
	}
}

func TestNoProvider(t *testing.T) {
	srv, calls := fakeCore(t, func(w http.ResponseWriter, _ []Check) {
		w.WriteHeader(http.StatusNotFound)
		w.Write([]byte(`{"error":{"code":"capability_not_found","message":"no provider"}}`))
	})
	now := time.Unix(0, 0)
	c := &Client{Core: srv.URL, Token: "tok", Now: func() time.Time { return now }}
	for range 2 {
		if ok, err := c.Allowed(context.Background(), "id", Check{Permission: "a.read"}); !ok || err != nil {
			t.Fatalf("Allowed = %v, %v", ok, err)
		}
	}
	if calls.Load() != 1 {
		t.Errorf("calls = %d, want 1 (cached)", calls.Load())
	}
	now = now.Add(noProviderTTL)
	c.Allowed(context.Background(), "id", Check{Permission: "a.read"})
	c.Reset()
	c.Allowed(context.Background(), "id", Check{Permission: "a.read"})
	if calls.Load() != 3 {
		t.Errorf("calls = %d, want 3 (expired, then reset)", calls.Load())
	}
}

func TestFailsClosed(t *testing.T) {
	for name, answer := range map[string]func(http.ResponseWriter, []Check){
		"503":         func(w http.ResponseWriter, _ []Check) { w.WriteHeader(http.StatusServiceUnavailable) },
		"other 404":   func(w http.ResponseWriter, _ []Check) { w.WriteHeader(http.StatusNotFound) },
		"wrong count": func(w http.ResponseWriter, _ []Check) { w.Write([]byte(`{"results":[]}`)) },
		"no allow":    func(w http.ResponseWriter, _ []Check) { w.Write([]byte(`{"results":[{}]}`)) },
		"junk":        func(w http.ResponseWriter, _ []Check) { w.Write([]byte(`junk`)) },
	} {
		srv, _ := fakeCore(t, answer)
		c := &Client{Core: srv.URL, Token: "tok"}
		if ok, err := c.Allowed(context.Background(), "id", Check{Permission: "a.read"}); ok || !errors.Is(err, ErrUnavailable) {
			t.Errorf("%s: Allowed = %v, %v", name, ok, err)
		}
	}
	c := &Client{Token: "tok"}
	if ok, err := c.Allowed(context.Background(), "id", Check{Permission: "a.read"}); ok || !errors.Is(err, ErrUnavailable) {
		t.Errorf("no core: Allowed = %v, %v", ok, err)
	}
}

func TestAllowedBatch(t *testing.T) {
	srv, calls := fakeCore(t, func(w http.ResponseWriter, checks []Check) {
		res := []map[string]bool{}
		for _, c := range checks {
			res = append(res, map[string]bool{"allow": c.Permission == "a.read"})
		}
		json.NewEncoder(w).Encode(map[string]any{"results": res})
	})
	c := &Client{Core: srv.URL, Token: "tok"}
	allow, err := c.AllowedBatch(context.Background(), "id", []Check{{Permission: "a.read"}, {Permission: "a.write"}, {Permission: "a.read"}})
	if err != nil || len(allow) != 3 || !allow[0] || allow[1] || !allow[2] || calls.Load() != 1 {
		t.Fatalf("allow = %v, %v, calls = %d", allow, err, calls.Load())
	}

	// Nobody provides permission.v1: permissions are off, so all are allowed.
	off, _ := fakeCore(t, func(w http.ResponseWriter, _ []Check) {
		w.WriteHeader(http.StatusNotFound)
		w.Write([]byte(`{"error":{"code":"capability_not_found","message":"no provider"}}`))
	})
	c = &Client{Core: off.URL, Token: "tok"}
	if allow, err := c.AllowedBatch(context.Background(), "id", []Check{{Permission: "a.write"}, {Permission: "a.write"}}); err != nil || len(allow) != 2 || !allow[0] || !allow[1] {
		t.Errorf("permissions off: allow = %v, %v", allow, err)
	}

	// A provider that cannot answer is an error, never an allowance.
	down, _ := fakeCore(t, func(w http.ResponseWriter, _ []Check) { w.WriteHeader(http.StatusServiceUnavailable) })
	c = &Client{Core: down.URL, Token: "tok"}
	if allow, err := c.AllowedBatch(context.Background(), "id", []Check{{Permission: "a.read"}}); allow != nil || !errors.Is(err, ErrUnavailable) {
		t.Errorf("unavailable: allow = %v, %v", allow, err)
	}
}

// TestDecide: the deciding rule comes with the answer; permissions off
// allow without one; a provider that cannot answer denies.
func TestDecide(t *testing.T) {
	srv, _ := fakeCore(t, func(w http.ResponseWriter, checks []Check) {
		w.Write([]byte(`{"results":[{"allow":false,"reason":"policy/change-freeze#0"}]}`))
	})
	c := &Client{Core: srv.URL, Token: "tok"}
	if d, err := c.Decide(context.Background(), "id", Check{Permission: "a.start"}); err != nil || d != (Decision{false, "policy/change-freeze#0"}) {
		t.Errorf("Decide = %+v, %v", d, err)
	}
	off, _ := fakeCore(t, func(w http.ResponseWriter, _ []Check) {
		w.WriteHeader(http.StatusNotFound)
		w.Write([]byte(`{"error":{"code":"capability_not_found","message":"no provider"}}`))
	})
	c = &Client{Core: off.URL, Token: "tok"}
	if d, err := c.Decide(context.Background(), "id", Check{Permission: "a.start"}); err != nil || d != (Decision{Allow: true}) {
		t.Errorf("off: Decide = %+v, %v", d, err)
	}
	down, _ := fakeCore(t, func(w http.ResponseWriter, _ []Check) { w.WriteHeader(http.StatusServiceUnavailable) })
	c = &Client{Core: down.URL, Token: "tok"}
	if d, err := c.Decide(context.Background(), "id", Check{Permission: "a.start"}); d.Allow || !errors.Is(err, ErrUnavailable) {
		t.Errorf("down: Decide = %+v, %v", d, err)
	}
}

// Checks that hold whole resources go in calls small enough for a provider,
// in order; one that is larger than that alone still goes.
func TestAuthorizeBySize(t *testing.T) {
	var most atomic.Int64
	srv, calls := fakeCore(t, func(w http.ResponseWriter, checks []Check) {
		res := []map[string]bool{}
		size := 0
		for _, c := range checks {
			b, _ := json.Marshal(c)
			size += len(b)
			res = append(res, map[string]bool{"allow": c.Resource.Ref == "yes"})
		}
		if len(checks) > 1 {
			most.Store(max(most.Load(), int64(size)))
		}
		json.NewEncoder(w).Encode(map[string]any{"results": res})
	})
	c := &Client{Core: srv.URL, Token: "tok"}
	checks := make([]Check, 500) // of 10 KB: 5 MB
	for i := range checks {
		ref := "no"
		if i%7 == 0 {
			ref = "yes"
		}
		checks[i] = Check{Permission: "a.read", Resource: &Resource{Type: "t", Ref: ref, Attributes: strings.Repeat("x", 10<<10)}}
	}
	checks[250].Resource.Attributes = strings.Repeat("x", 3<<20)
	allow, _, err := c.Authorize(context.Background(), "id", checks)
	if err != nil || len(allow) != len(checks) {
		t.Fatalf("%d answers, %v", len(allow), err)
	}
	for i, a := range allow {
		if a != (i%7 == 0) {
			t.Fatalf("check %d has another's answer", i)
		}
	}
	if most.Load() > chunkBytes || calls.Load() != 7 {
		t.Errorf("%d calls, the largest of several checks %d bytes", calls.Load(), most.Load())
	}
}

// Several calls name one revision only when each names the same, and read
// what any of them reads.
func TestAsk(t *testing.T) {
	var says []string
	srv, _ := fakeCore(t, func(w http.ResponseWriter, checks []Check) {
		res := strings.TrimSuffix(strings.Repeat(`{"allow":true,"reason":"r"},`, len(checks)), ",")
		w.Write([]byte(`{"results":[` + res + `]` + says[0] + `}`))
		says = says[1:]
	})
	c := &Client{Core: srv.URL, Token: "tok"}
	checks := make([]Check, 1500)
	for i := range checks {
		checks[i] = Check{Permission: "a.read"}
	}
	for name, tc := range map[string]struct {
		says     []string
		revision string
		reads    []string
	}{
		"the same":      {[]string{`,"revision":"1","reads":["b","a"]`, `,"revision":"1","reads":["c","a"]`}, "1", []string{"a", "b", "c"}},
		"changed":       {[]string{`,"revision":"1","reads":["a"]`, `,"revision":"2","reads":["a"]`}, "", []string{"a"}},
		"one says less": {[]string{`,"revision":"1","reads":["a"]`, ``}, "", nil},
		"nothing read":  {[]string{`,"revision":"1","reads":[]`, `,"revision":"1","reads":[]`}, "1", []string{}},
	} {
		says = tc.says
		a, err := c.Ask(context.Background(), "id", checks)
		if err != nil || !a.Enforced || len(a.Allow) != len(checks) || a.Revision != tc.revision || !slices.Equal(a.Reads, tc.reads) || (a.Reads == nil) != (tc.reads == nil) {
			t.Errorf("%s: revision %q, reads %#v, %v", name, a.Revision, a.Reads, err)
		}
	}
}

// Checks for several calls are asked a few calls at a time, and answered in
// their order. When one call fails all are denied, and no more are sent.
func TestAuthorizeAtOnce(t *testing.T) {
	var now, most, failing atomic.Int64
	srv, calls := fakeCore(t, func(w http.ResponseWriter, checks []Check) {
		most.Store(max(most.Load(), now.Add(1)))
		defer now.Add(-1)
		time.Sleep(20 * time.Millisecond)
		res := []map[string]bool{}
		for _, c := range checks {
			if failing.Load() == 1 && c.Resource.Ref == "3000" {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			n, _ := strconv.Atoi(c.Resource.Ref)
			res = append(res, map[string]bool{"allow": n%7 == 0})
		}
		json.NewEncoder(w).Encode(map[string]any{"results": res})
	})
	c := &Client{Core: srv.URL, Token: "tok"}
	checks := make([]Check, 20*chunkSize)
	for i := range checks {
		checks[i] = Check{Permission: "a.read", Resource: &Resource{Type: "t", Ref: strconv.Itoa(i)}}
	}
	allow, _, err := c.Authorize(context.Background(), "id", checks)
	if err != nil || len(allow) != len(checks) {
		t.Fatalf("%d answers, %v", len(allow), err)
	}
	for i, a := range allow {
		if a != (i%7 == 0) {
			t.Fatalf("check %d has another's answer", i)
		}
	}
	if most.Load() < 2 || most.Load() > atOnce {
		t.Errorf("%d calls at once", most.Load())
	}
	calls.Store(0)
	failing.Store(1)
	allow, enforced, err := c.Authorize(context.Background(), "id", checks)
	if !errors.Is(err, ErrUnavailable) || !enforced || allow != nil || !strings.Contains(err.Error(), "400") {
		t.Errorf("one call failed: %v, %v, %v", allow, enforced, err)
	}
	if calls.Load() > 10 {
		t.Errorf("%d calls sent after one failed", calls.Load())
	}
}
