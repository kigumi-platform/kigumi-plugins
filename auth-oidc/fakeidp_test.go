package main

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeKey is a signing key of the fake provider.
type fakeKey struct {
	kid string
	alg string // RS256 or ES256
	rsa *rsa.PrivateKey
	ec  *ecdsa.PrivateKey
}

func newRSAKey(t *testing.T, kid string) fakeKey {
	t.Helper()
	k, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	return fakeKey{kid: kid, alg: "RS256", rsa: k}
}

func newECKey(t *testing.T, kid string) fakeKey {
	t.Helper()
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return fakeKey{kid: kid, alg: "ES256", ec: k}
}

func (k fakeKey) jwk() map[string]any {
	if k.rsa != nil {
		return map[string]any{"kty": "RSA", "kid": k.kid, "use": "sig", "alg": k.alg,
			"n": b64.EncodeToString(k.rsa.N.Bytes()), "e": b64.EncodeToString(big.NewInt(int64(k.rsa.E)).Bytes())}
	}
	b, _ := k.ec.PublicKey.Bytes() // 0x04 || x || y
	return map[string]any{"kty": "EC", "kid": k.kid, "use": "sig", "crv": "P-256",
		"x": b64.EncodeToString(b[1:33]), "y": b64.EncodeToString(b[33:])}
}

// sign makes a compact JWS of claims with header {alg, kid}.
func (k fakeKey) sign(t *testing.T, header, claims map[string]any) string {
	t.Helper()
	if header == nil {
		header = map[string]any{"alg": k.alg, "kid": k.kid, "typ": "JWT"}
	}
	h, _ := json.Marshal(header)
	c, _ := json.Marshal(claims)
	input := b64.EncodeToString(h) + "." + b64.EncodeToString(c)
	digest := sha256.Sum256([]byte(input))
	var sig []byte
	var err error
	if k.rsa != nil {
		sig, err = rsa.SignPKCS1v15(rand.Reader, k.rsa, crypto.SHA256, digest[:])
	} else {
		var r, s *big.Int
		r, s, err = ecdsa.Sign(rand.Reader, k.ec, digest[:])
		sig = make([]byte, 64)
		r.FillBytes(sig[:32])
		s.FillBytes(sig[32:])
	}
	if err != nil {
		t.Fatal(err)
	}
	return input + "." + b64.EncodeToString(sig)
}

// codeGrant is what the fake provider remembers about an issued code.
type codeGrant struct {
	clientID, redirectURI, challenge, nonce, scope string
	// claims override the defaults; a nil value removes the claim.
	claims map[string]any
	// signWith signs the token with this key instead of the current one.
	signWith *fakeKey
}

// fakeIDP is an in-test OpenID provider: discovery, JWKS, token endpoint
// (checking client authentication and PKCE) and optionally end_session.
type fakeIDP struct {
	t   *testing.T
	srv *httptest.Server
	now func() time.Time

	mu          sync.Mutex
	published   []fakeKey
	current     fakeKey
	codes       map[string]codeGrant
	clientID    string
	secret      string   // "" for a public client
	authMethods []string // token_endpoint_auth_methods_supported
	endSession  bool
	issuer      string // announced in discovery; default the server URL
	jwksHits    int
	tokenErrors []string // error codes the token endpoint answered
	// refreshes are the refresh tokens in force, with the claims of the
	// sign-in they came from; issued for scope offline_access.
	refreshes     map[string]map[string]any
	noIDOnRefresh bool // answer refreshes without an id_token
	refreshDown   bool // answer refreshes 500
}

func newFakeIDP(t *testing.T, now func() time.Time) *fakeIDP {
	t.Helper()
	f := &fakeIDP{t: t, now: now, codes: map[string]codeGrant{}, refreshes: map[string]map[string]any{}, clientID: "kigumi", secret: "s3cret-value"}
	f.current = newRSAKey(t, "k1")
	f.published = []fakeKey{f.current}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /.well-known/openid-configuration", f.discovery)
	mux.HandleFunc("GET /jwks", f.jwks)
	mux.HandleFunc("POST /token", f.token)
	f.srv = httptest.NewServer(mux)
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeIDP) url() string { return f.srv.URL }

func (f *fakeIDP) discovery(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	iss := f.issuer
	if iss == "" {
		iss = f.srv.URL
	}
	doc := map[string]any{
		"issuer":                                iss,
		"authorization_endpoint":                f.srv.URL + "/authorize?tenant=x",
		"token_endpoint":                        f.srv.URL + "/token",
		"jwks_uri":                              f.srv.URL + "/jwks",
		"code_challenge_methods_supported":      []string{"plain", "S256"},
		"id_token_signing_alg_values_supported": []string{"RS256", "ES256"},
	}
	if f.authMethods != nil {
		doc["token_endpoint_auth_methods_supported"] = f.authMethods
	}
	if f.endSession {
		doc["end_session_endpoint"] = f.srv.URL + "/logout?x=1"
	}
	writeJSON(w, 200, doc)
}

func (f *fakeIDP) jwks(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.jwksHits++
	var keys []any
	for _, k := range f.published {
		keys = append(keys, k.jwk())
	}
	// A key this plugin must skip without failing the set.
	keys = append(keys, map[string]any{"kty": "oct", "kid": "sym", "k": "c2VjcmV0"})
	writeJSON(w, 200, map[string]any{"keys": keys})
}

func (f *fakeIDP) tokenError(w http.ResponseWriter, code int, e string) {
	f.tokenErrors = append(f.tokenErrors, e)
	writeJSON(w, code, map[string]string{"error": e, "error_description": "echo " + e})
}

func (f *fakeIDP) token(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := r.ParseForm(); err != nil {
		f.tokenError(w, 400, "invalid_request")
		return
	}
	// Client authentication.
	id, secret, basic := r.BasicAuth()
	if !basic {
		id, secret = r.PostForm.Get("client_id"), r.PostForm.Get("client_secret")
	}
	post := slicesContains(f.authMethods, "client_secret_post") && !slicesContains(f.authMethods, "client_secret_basic")
	switch {
	case id != f.clientID || secret != f.secret:
		f.tokenError(w, 401, "invalid_client")
		return
	case f.secret != "" && basic == post:
		f.tokenError(w, 401, "invalid_client") // wrong method
		return
	}
	if r.PostForm.Get("grant_type") == "refresh_token" {
		f.refresh(w, r)
		return
	}
	g, ok := f.codes[r.PostForm.Get("code")]
	delete(f.codes, r.PostForm.Get("code"))
	sum := sha256.Sum256([]byte(r.PostForm.Get("code_verifier")))
	switch {
	case !ok || r.PostForm.Get("grant_type") != "authorization_code" || g.clientID != id:
		f.tokenError(w, 400, "invalid_grant")
		return
	case r.PostForm.Get("redirect_uri") != g.redirectURI:
		f.tokenError(w, 400, "invalid_grant")
		return
	case b64.EncodeToString(sum[:]) != g.challenge:
		f.tokenError(w, 400, "invalid_grant") // PKCE
		return
	}
	now := f.now()
	claims := map[string]any{
		"iss": f.srv.URL, "aud": f.clientID, "sub": "CiQwOGE4Njg0Yi1kYjg4", "nonce": g.nonce,
		"iat": now.Unix(), "exp": now.Add(time.Hour).Unix(),
		"preferred_username": "Carol", "name": "Carol Example", "email": "carol@example.com",
	}
	for k, v := range g.claims {
		if v == nil {
			delete(claims, k)
		} else {
			claims[k] = v
		}
	}
	key := f.current
	if g.signWith != nil {
		key = *g.signWith
	}
	out := map[string]any{"access_token": "at-" + randomToken(8), "token_type": "Bearer", "id_token": key.sign(f.t, nil, claims)}
	if slicesContains(strings.Fields(g.scope), "offline_access") {
		rt := "rt-" + randomToken(8)
		delete(claims, "nonce")
		f.refreshes[rt] = claims
		out["refresh_token"] = rt
	}
	writeJSON(w, 200, out)
}

// refresh redeems a refresh token, rotating it, with an ID token of the
// same claims unless noIDOnRefresh.
func (f *fakeIDP) refresh(w http.ResponseWriter, r *http.Request) {
	if f.refreshDown {
		f.tokenError(w, 500, "server_error")
		return
	}
	claims, ok := f.refreshes[r.PostForm.Get("refresh_token")]
	if !ok {
		f.tokenError(w, 400, "invalid_grant")
		return
	}
	delete(f.refreshes, r.PostForm.Get("refresh_token"))
	rt := "rt-" + randomToken(8)
	f.refreshes[rt] = claims
	now := f.now()
	claims["iat"], claims["exp"] = now.Unix(), now.Add(time.Hour).Unix()
	out := map[string]any{"access_token": "at-" + randomToken(8), "token_type": "Bearer", "refresh_token": rt}
	if !f.noIDOnRefresh {
		out["id_token"] = f.current.sign(f.t, nil, claims)
	}
	writeJSON(w, 200, out)
}

// revokeAll ends every refresh token, as when a user is disabled.
func (f *fakeIDP) revokeAll() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.refreshes = map[string]map[string]any{}
}

// setRefreshClaim changes a claim in every refresh token's next ID token.
func (f *fakeIDP) setRefreshClaim(k string, v any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, c := range f.refreshes {
		c[k] = v
	}
}

// authorize plays the provider's login page: it checks the authorization
// request in loc and issues a code for it.
func (f *fakeIDP) authorize(loc string, claims map[string]any, signWith *fakeKey) (code, state string) {
	f.t.Helper()
	if !strings.HasPrefix(loc, f.srv.URL+"/authorize?") {
		f.t.Fatalf("not sent to the provider: %q", loc)
	}
	q := mustQuery(f.t, loc)
	if q.Get("tenant") != "x" || q.Get("response_type") != "code" || q.Get("code_challenge_method") != "S256" || q.Get("client_id") != f.clientID {
		f.t.Fatalf("authorization request %v", q)
	}
	code = "code-" + randomToken(8)
	f.mu.Lock()
	f.codes[code] = codeGrant{clientID: q.Get("client_id"), redirectURI: q.Get("redirect_uri"), challenge: q.Get("code_challenge"), nonce: q.Get("nonce"), scope: q.Get("scope"), claims: claims, signWith: signWith}
	f.mu.Unlock()
	return code, q.Get("state")
}

func (f *fakeIDP) rotate(k fakeKey, keepOld bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if keepOld {
		f.published = append(f.published, k)
	} else {
		f.published = []fakeKey{k}
	}
	f.current = k
}

func (f *fakeIDP) hits() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.jwksHits
}

func slicesContains(s []string, v string) bool {
	for _, x := range s {
		if x == v {
			return true
		}
	}
	return false
}
