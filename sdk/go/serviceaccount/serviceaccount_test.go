package serviceaccount

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// core answers the bound account's identity, counting the asks.
func core(t *testing.T, code int, asks *atomic.Int32) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := asks.Add(1)
		if r.Method != http.MethodPost || r.URL.Path != path || r.Header.Get("Authorization") != "Bearer tok" {
			t.Errorf("asked %s %s %q", r.Method, r.URL.Path, r.Header.Get("Authorization"))
		}
		w.WriteHeader(code)
		fmt.Fprintf(w, `{"identity":"jwt-%d","expiresAt":%q,"account":{"sub":"serviceaccount:default/bot","owner":"group:default/dev","groups":[]}}`,
			n, time.Now().Add(5*time.Minute).UTC().Format(time.RFC3339))
	}))
	t.Cleanup(srv.Close)
	return srv
}

// The identity is asked for once, by all callers together, and again a
// minute before it ends.
func TestIdentity(t *testing.T) {
	var asks atomic.Int32
	s := New(core(t, 200, &asks).URL, "tok", nil)
	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() {
			if tok, sub, err := s.Identity(context.Background()); err != nil || tok != "jwt-1" || sub != "serviceaccount:default/bot" {
				t.Errorf("%q %q %v", tok, sub, err)
			}
		})
	}
	wg.Wait()
	if asks.Load() != 1 {
		t.Errorf("asked %d times", asks.Load())
	}
	s.now = func() time.Time { return time.Now().Add(4*time.Minute + 30*time.Second) }
	if tok, _, err := s.Identity(context.Background()); err != nil || tok != "jwt-2" {
		t.Errorf("not renewed: %q %v", tok, err)
	}
}

func TestIdentityErrors(t *testing.T) {
	for code, want := range map[int]error{403: ErrNotBound, 404: ErrNoAccount, 503: ErrUnavailable} {
		var asks atomic.Int32
		if _, _, err := New(core(t, code, &asks).URL, "tok", nil).Identity(context.Background()); !errors.Is(err, want) {
			t.Errorf("%d: %v", code, err)
		}
	}
}
