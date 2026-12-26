package authz

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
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
