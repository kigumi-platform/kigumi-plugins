package identity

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

const (
	testPlugin = "some-plugin"
	testKid    = "k1"
)

// fakeCore serves a JWKS like core's /_kigumi/jwks.
type fakeCore struct {
	srv  *httptest.Server
	hits atomic.Int32

	mu   sync.Mutex
	keys map[string]ed25519.PublicKey
	down bool
}

func newFakeCore(t *testing.T) *fakeCore {
	t.Helper()
	f := &fakeCore{keys: map[string]ed25519.PublicKey{}}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.hits.Add(1)
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.down || r.URL.Path != jwksPath {
			http.Error(w, "down", http.StatusInternalServerError)
			return
		}
		var ks []map[string]string
		for kid, pub := range f.keys {
			ks = append(ks, map[string]string{"kty": "OKP", "crv": "Ed25519", "kid": kid, "x": base64.RawURLEncoding.EncodeToString(pub), "use": "sig", "alg": "EdDSA"})
		}
		// Junk entries must be ignored.
		ks = append(ks, map[string]string{"kty": "RSA", "kid": "rsa", "n": "AQAB"}, map[string]string{"kty": "OKP", "crv": "Ed25519", "kid": "short", "x": "AAAA"})
		json.NewEncoder(w).Encode(map[string]any{"keys": ks})
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeCore) jwksURL() string { return f.srv.URL + jwksPath }

// addKey generates a key pair and publishes the public half under kid.
func (f *fakeCore) addKey(kid string) ed25519.PrivateKey {
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	f.mu.Lock()
	f.keys[kid] = pub
	f.mu.Unlock()
	return priv
}

func (f *fakeCore) setDown(d bool) { f.mu.Lock(); f.down = d; f.mu.Unlock() }

// tokenSpec describes a token to mint; zero values mean a valid default.
type tokenSpec struct {
	sub, aud, iss string
	groups        []string
	guest         bool
	name, email   string
	idp           string
	recent        bool
	exp           time.Duration // relative to now; 0 = +5m
	kid           string
	method        jwt.SigningMethod
	key           any
	noExp         bool
}

func mint(t *testing.T, spec tokenSpec) string {
	t.Helper()
	if spec.aud == "" {
		spec.aud = testPlugin
	}
	if spec.iss == "" {
		spec.iss = "kigumi"
	}
	if spec.exp == 0 {
		spec.exp = 5 * time.Minute
	}
	if spec.kid == "" {
		spec.kid = testKid
	}
	if spec.method == nil {
		spec.method = jwt.SigningMethodEdDSA
	}
	c := jwt.MapClaims{"iss": spec.iss, "aud": spec.aud, "sub": spec.sub, "iat": time.Now().Unix()}
	if !spec.noExp {
		c["exp"] = time.Now().Add(spec.exp).Unix()
	}
	if spec.groups != nil {
		c["groups"] = spec.groups
	}
	if spec.guest {
		c["guest"] = true
	}
	if spec.name != "" {
		c["name"] = spec.name
	}
	if spec.email != "" {
		c["email"] = spec.email
	}
	if spec.idp != "" {
		c["idp"] = spec.idp
	}
	if spec.recent {
		c["recentSignIn"] = true
	}
	tok := jwt.NewWithClaims(spec.method, c)
	tok.Header["kid"] = spec.kid
	s, err := tok.SignedString(spec.key)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestVerify(t *testing.T) {
	core := newFakeCore(t)
	key := core.addKey(testKid)
	_, otherKey, _ := ed25519.GenerateKey(rand.Reader)
	v := NewVerifier(core.srv.URL+"/", testPlugin, nil)

	cases := []struct {
		name    string
		spec    tokenSpec
		want    *Identity // nil = invalid identity
		rawFrom string    // replaces the minted token when set
	}{
		{name: "every claim", spec: tokenSpec{sub: "user:default/alice", groups: []string{"group:default/dev"}, name: "Alice", email: "a@example.com", idp: "auth-oidc", recent: true, key: key},
			want: &Identity{Sub: "user:default/alice", Groups: []string{"group:default/dev"}, Name: "Alice", Email: "a@example.com", IdP: "auth-oidc", RecentSignIn: true}},
		{name: "kept as signed", spec: tokenSpec{sub: "User:default/Alice", groups: []string{"Group:Team/Dev"}, key: key},
			want: &Identity{Sub: "User:default/Alice", Groups: []string{"Group:Team/Dev"}}},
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
				if !errors.Is(err, ErrInvalid) {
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

func TestVerifyKeysDown(t *testing.T) {
	core := newFakeCore(t)
	key := core.addKey(testKid)
	core.setDown(true)
	v := NewVerifier(core.srv.URL, testPlugin, nil)
	if _, err := v.Verify(context.Background(), mint(t, tokenSpec{sub: "user:default/a", key: key})); !errors.Is(err, ErrUnavailable) || errors.Is(err, ErrInvalid) {
		t.Errorf("err = %v, want unavailable", err)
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
	if _, err := ks.key(ctx, "b"); !errors.Is(err, ErrInvalid) || core.hits.Load() != 1 {
		t.Fatalf("err %v hits %d", err, core.hits.Load())
	}
	// Another replica of core starts with "b"; after the gap the unknown kid triggers one refetch.
	core.addKey("b")
	now = now.Add(31 * time.Second)
	if _, err := ks.key(ctx, "b"); err != nil || core.hits.Load() != 2 {
		t.Fatalf("err %v hits %d", err, core.hits.Load())
	}
	// Still unknown, inside the gap: no request.
	if _, err := ks.key(ctx, "c"); !errors.Is(err, ErrInvalid) || core.hits.Load() != 2 {
		t.Fatalf("err %v hits %d", err, core.hits.Load())
	}
}

// TestKeyStoreNewReplica has a replica of core start right after a fetch: what it
// signs is good at once, not refused until the next fetch is due.
func TestKeyStoreNewReplica(t *testing.T) {
	core := newFakeCore(t)
	core.addKey("a")
	ks := newKeyStore(core.jwksURL(), nil)
	if _, err := ks.key(context.Background(), "a"); err != nil {
		t.Fatal(err)
	}
	core.addKey("b")
	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() {
			if _, err := ks.key(context.Background(), "b"); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if n := core.hits.Load(); n != 2 {
		t.Errorf("%d requests to core, want one for all who waited", n)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	if _, err := ks.key(ctx, "c"); !errors.Is(err, ErrUnavailable) {
		t.Errorf("a caller that gave up: %v", err)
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
		if _, err := ks.key(ctx, "a"); !errors.Is(err, ErrUnavailable) {
			t.Fatalf("err = %v", err)
		}
	}
	if core.hits.Load() != 1 {
		t.Errorf("hits = %d, want no retry within the backoff", core.hits.Load())
	}
	now = now.Add(jwksRetryBackoff + time.Millisecond)
	if _, err := ks.key(ctx, "a"); !errors.Is(err, ErrUnavailable) || core.hits.Load() != 2 {
		t.Fatalf("after backoff: err %v hits %d", err, core.hits.Load())
	}
	now = now.Add(jwksRetryBackoff + time.Millisecond)
	core.setDown(false)
	if _, err := ks.key(ctx, "a"); err != nil {
		t.Fatalf("recovery: %v", err)
	}
	// A failed refetch cannot say that a token is bad: another replica of core
	// may have signed it.
	core.setDown(true)
	ks.lastFetch = time.Time{}
	if _, err := ks.key(ctx, "zzz"); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("err = %v", err)
	}
	if _, err := ks.key(ctx, "a"); err != nil {
		t.Fatalf("cached key lost: %v", err)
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
	ks := newKeyStore(slow.URL+jwksPath, nil)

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
	v := &Verifier{keys: ks, audience: testPlugin}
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
	if err := <-done; !errors.Is(err, ErrInvalid) {
		t.Errorf("unknown kid: %v", err)
	}
}
