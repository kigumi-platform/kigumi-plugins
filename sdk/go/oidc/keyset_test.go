package oidc_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/oidc"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/oidc/oidctest"
)

// The key set is fetched once, again for a kid it has not got (no more
// often than MinRefetch) and after KeysTTL; a failed fetch keeps the keys.
func TestKeySet(t *testing.T) {
	a, b := newRSAKey(t, "a"), newECKey(t, "b")
	var fetches atomic.Int32
	var published atomic.Value
	published.Store(oidctest.JWKS(a))
	down := atomic.Bool{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fetches.Add(1)
		if down.Load() {
			http.Error(w, "down", http.StatusServiceUnavailable)
			return
		}
		w.Write(published.Load().([]byte))
	}))
	t.Cleanup(srv.Close)
	now := time.Unix(1000, 0)
	ks := &oidc.KeySet{Now: func() time.Time { return now }}
	ctx := context.Background()
	verify := func(k oidctest.Key) error {
		j, err := oidc.ParseJWS(sign(t, k, nil, map[string]any{"sub": "x"}))
		if err != nil {
			t.Fatal(err)
		}
		return ks.Verify(ctx, srv.URL, j)
	}
	if err := verify(a); err != nil || fetches.Load() != 1 {
		t.Fatalf("a: %v, %d fetches", err, fetches.Load())
	}
	if err := verify(a); err != nil || fetches.Load() != 1 {
		t.Fatalf("cached: %v, %d fetches", err, fetches.Load())
	}
	// Right after a fetch, an unknown kid fetches nothing.
	if err := verify(b); !errors.Is(err, oidc.ErrNoKey) || fetches.Load() != 1 {
		t.Fatalf("unknown kid at once: %v, %d fetches", err, fetches.Load())
	}
	// b is not published yet: one fetch, then none until MinRefetch.
	now = now.Add(oidc.MinRefetch)
	if err := verify(b); !errors.Is(err, oidc.ErrNoKey) || fetches.Load() != 2 {
		t.Fatalf("unknown kid: %v, %d fetches", err, fetches.Load())
	}
	published.Store(oidctest.JWKS(a, b))
	if err := verify(b); !errors.Is(err, oidc.ErrNoKey) || fetches.Load() != 2 {
		t.Fatalf("within MinRefetch: %v, %d fetches", err, fetches.Load())
	}
	now = now.Add(oidc.MinRefetch)
	if err := verify(b); err != nil || fetches.Load() != 3 {
		t.Fatalf("rotated: %v, %d fetches", err, fetches.Load())
	}
	// Stale and the issuer is down: the keys it had still verify.
	down.Store(true)
	now = now.Add(oidc.KeysTTL)
	if err := verify(a); err != nil || fetches.Load() != 4 {
		t.Fatalf("down: %v, %d fetches", err, fetches.Load())
	}
	// No keys at all and the issuer down: refused.
	fresh := &oidc.KeySet{}
	j, _ := oidc.ParseJWS(sign(t, a, nil, map[string]any{"sub": "x"}))
	if err := fresh.Verify(ctx, srv.URL, j); err == nil {
		t.Fatal("verified with no keys")
	}
}

func TestCheckEndpoint(t *testing.T) {
	for raw, ok := range map[string]bool{
		"https://token.actions.githubusercontent.com": true,
		"http://127.0.0.1:5556/dex":                   true,
		"http://localhost:8080":                       true,
		"http://issuer.example.com":                   false,
		"https://u:p@issuer.example.com":              false,
		"issuer.example.com":                          false,
		"https://issuer.example.com/#x":               false,
	} {
		if err := oidc.CheckEndpoint(raw); (err == nil) != ok {
			t.Errorf("%s: %v", raw, err)
		}
	}
}
