package main

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

func TestVerify(t *testing.T) {
	core := newFakeCore(t)
	key := core.addKey(testKid)
	_, otherKey, _ := ed25519.GenerateKey(rand.Reader)
	v := &verifier{keys: newKeyStore(core.jwksURL(), nil), audience: testPlugin}

	cases := []struct {
		name    string
		spec    tokenSpec
		want    *Identity // nil = invalid identity
		rawFrom string    // replaces the minted token when set
	}{
		{name: "valid with groups", spec: tokenSpec{sub: "user:default/alice", groups: []string{"group:default/dev"}, name: "Alice", key: key},
			want: &Identity{Sub: "user:default/alice", Groups: []string{"group:default/dev"}, Name: "Alice"}},
		{name: "kind lowercased, rest kept", spec: tokenSpec{sub: "User:default/Alice", groups: []string{"Group:Team/Dev"}, key: key},
			want: &Identity{Sub: "user:default/Alice", Groups: []string{"group:Team/Dev"}}},
		{name: "guest", spec: tokenSpec{sub: "user:default/guest", guest: true, key: key},
			want: &Identity{Sub: "user:default/guest", Guest: true}},
		{name: "expired beyond leeway", spec: tokenSpec{sub: "user:default/a", exp: -2 * time.Minute, key: key}},
		{name: "expired within leeway", spec: tokenSpec{sub: "user:default/a", exp: -10 * time.Second, key: key},
			want: &Identity{Sub: "user:default/a"}},
		{name: "exp too far ahead", spec: tokenSpec{sub: "user:default/a", exp: 6 * time.Minute, key: key}},
		{name: "exp at the limit", spec: tokenSpec{sub: "user:default/a", exp: 5*time.Minute + 20*time.Second, key: key},
			want: &Identity{Sub: "user:default/a"}},
		{name: "no exp", spec: tokenSpec{sub: "user:default/a", noExp: true, key: key}},
		{name: "wrong audience", spec: tokenSpec{sub: "user:default/a", aud: "catalog-fs", key: key}},
		{name: "wrong issuer", spec: tokenSpec{sub: "user:default/a", iss: "evil", key: key}},
		{name: "missing sub", spec: tokenSpec{key: key}},
		{name: "wrong signing key", spec: tokenSpec{sub: "user:default/a", key: otherKey}},
		{name: "wrong alg HS256", spec: tokenSpec{sub: "user:default/a", method: jwt.SigningMethodHS256, key: []byte("secret")}},
		{name: "alg none", spec: tokenSpec{sub: "user:default/a", method: jwt.SigningMethodNone, key: jwt.UnsafeAllowNoneSignatureType}},
		{name: "unknown kid", spec: tokenSpec{sub: "user:default/a", kid: "nope", key: key}},
		{name: "garbage", rawFrom: "not.a.jwt"},
		{name: "empty", rawFrom: ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tok := tc.rawFrom
			if tc.rawFrom == "" && tc.name != "empty" {
				tok = mint(t, tc.spec)
			}
			got, err := v.Verify(context.Background(), tok)
			if tc.want == nil {
				if !errors.Is(err, errInvalidIdentity) {
					t.Fatalf("err = %v, want invalid identity", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, *tc.want) {
				t.Errorf("identity = %+v, want %+v", got, *tc.want)
			}
		})
	}
}

func TestKeyStoreRefetch(t *testing.T) {
	core := newFakeCore(t)
	core.addKey("a")
	now := time.Now()
	ks := newKeyStore(core.jwksURL(), nil)
	ks.now = func() time.Time { return now }
	ctx := context.Background()

	if _, err := ks.key(ctx, "a"); err != nil {
		t.Fatal(err)
	}
	if _, err := ks.key(ctx, "a"); err != nil || core.hits.Load() != 1 {
		t.Fatalf("cached key refetched: err %v hits %d", err, core.hits.Load())
	}
	// Unknown kid right after a fetch: no new request.
	if _, err := ks.key(ctx, "b"); !errors.Is(err, errInvalidIdentity) || core.hits.Load() != 1 {
		t.Fatalf("err %v hits %d", err, core.hits.Load())
	}
	// Core rotates in "b"; after the gap the unknown kid triggers one refetch.
	core.addKey("b")
	now = now.Add(31 * time.Second)
	if _, err := ks.key(ctx, "b"); err != nil || core.hits.Load() != 2 {
		t.Fatalf("err %v hits %d", err, core.hits.Load())
	}
	// Still unknown, inside the gap: no request.
	if _, err := ks.key(ctx, "c"); !errors.Is(err, errInvalidIdentity) || core.hits.Load() != 2 {
		t.Fatalf("err %v hits %d", err, core.hits.Load())
	}
}

func TestKeyStoreFetchFailure(t *testing.T) {
	core := newFakeCore(t)
	core.addKey("a")
	core.setDown(true)
	ks := newKeyStore(core.jwksURL(), nil)
	ctx := context.Background()

	now := time.Now()
	ks.now = func() time.Time { return now }

	// Nothing cached: unavailable, and not retried during the backoff.
	for i := 0; i < 2; i++ {
		if _, err := ks.key(ctx, "a"); !errors.Is(err, errKeysUnavailable) {
			t.Fatalf("err = %v", err)
		}
	}
	if core.hits.Load() != 1 {
		t.Errorf("hits = %d, want no retry within the backoff", core.hits.Load())
	}
	now = now.Add(jwksRetryBackoff + time.Millisecond)
	if _, err := ks.key(ctx, "a"); !errors.Is(err, errKeysUnavailable) || core.hits.Load() != 2 {
		t.Fatalf("after backoff: err %v hits %d", err, core.hits.Load())
	}
	now = now.Add(jwksRetryBackoff + time.Millisecond)
	core.setDown(false)
	if _, err := ks.key(ctx, "a"); err != nil {
		t.Fatalf("recovery: %v", err)
	}
	// With keys cached, a failed refetch for an unknown kid is a plain 401 case.
	core.setDown(true)
	ks.lastFetch = time.Time{}
	if _, err := ks.key(ctx, "zzz"); !errors.Is(err, errInvalidIdentity) {
		t.Fatalf("err = %v", err)
	}
	if _, err := ks.key(ctx, "a"); err != nil {
		t.Fatalf("cached key lost: %v", err)
	}
}

func TestLowerKind(t *testing.T) {
	for in, want := range map[string]string{
		"User:default/alice": "user:default/alice",
		"group:Default/Dev":  "group:Default/Dev",
		"GROUP:x/Y":          "group:x/Y",
		"plain":              "plain",
		"":                   "",
	} {
		if got := lowerKind(in); got != want {
			t.Errorf("lowerKind(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestKeyStoreConcurrentFetchesCollapse(t *testing.T) {
	core := newFakeCore(t)
	core.addKey("a")
	var hits atomic.Int32
	release := make(chan struct{})
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		<-release
		core.srv.Config.Handler.ServeHTTP(w, r)
	}))
	defer slow.Close()
	ks := newKeyStore(slow.URL+"/_kigumi/jwks", nil)

	const n = 10
	var wg sync.WaitGroup
	errs := make(chan error, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := ks.key(context.Background(), "a")
			errs <- err
		}()
	}
	// Let every caller reach the store before the fetch completes.
	time.Sleep(100 * time.Millisecond)
	close(release)
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Error(err)
		}
	}
	if hits.Load() != 1 {
		t.Errorf("fetches = %d, want 1", hits.Load())
	}
}

func TestVerifyJWKSDownBackoff(t *testing.T) {
	core := newFakeCore(t)
	key := core.addKey(testKid)
	core.setDown(true)
	r := newRig(t)
	r.s.verifier.keys = newKeyStore(core.jwksURL(), nil)
	tok := mint(t, tokenSpec{sub: "user:default/a", key: key})

	for i := 0; i < 2; i++ {
		rec := call(r.s, "POST", "/_kigumi/cap/permission.v1/authorize", `{"checks":[{"permission":"x.y"}]}`, testToken, identityHeader, tok)
		if rec.Code != 503 || errCode(t, rec) != errIdentityDown {
			t.Fatalf("request %d: %d %s", i, rec.Code, rec.Body)
		}
	}
	if core.hits.Load() != 1 {
		t.Errorf("hits = %d, want 1 (second request inside the 2 s backoff)", core.hits.Load())
	}
}

func TestCachedKeyNotBlockedByRefetch(t *testing.T) {
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	var block atomic.Bool
	started := make(chan struct{}, 1)
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if block.Load() {
			started <- struct{}{}
			<-release
		}
		json.NewEncoder(w).Encode(map[string]any{"keys": []map[string]string{
			{"kty": "OKP", "crv": "Ed25519", "kid": testKid, "x": base64.RawURLEncoding.EncodeToString(pub)},
		}})
	}))
	defer srv.Close()
	now := time.Now()
	ks := newKeyStore(srv.URL, nil)
	ks.now = func() time.Time { return now }
	v := &verifier{keys: ks, audience: testPlugin}
	ctx := context.Background()
	if _, err := v.Verify(ctx, mint(t, tokenSpec{sub: "user:default/a", key: priv})); err != nil {
		t.Fatal(err)
	}

	// An unknown kid after the gap starts a refetch that hangs.
	block.Store(true)
	now = now.Add(time.Minute)
	done := make(chan error, 1)
	go func() {
		_, err := ks.key(ctx, "other")
		done <- err
	}()
	<-started

	verified := make(chan error, 1)
	go func() {
		_, err := v.Verify(ctx, mint(t, tokenSpec{sub: "user:default/a", key: priv}))
		verified <- err
	}()
	select {
	case err := <-verified:
		if err != nil {
			t.Errorf("cached key: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Error("cached-key verification waited on the refetch")
	}
	close(release)
	if err := <-done; !errors.Is(err, errInvalidIdentity) {
		t.Errorf("unknown kid: %v", err)
	}
}
