package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	testToken = "tok-123"
	testBase  = "http://kigumi.test"
)

type testEnv struct {
	t   *testing.T
	s   *server
	idp *fakeIDP
	dir string

	mu  sync.Mutex
	now time.Time
}

func (e *testEnv) clock() time.Time {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.now
}

func (e *testEnv) advance(d time.Duration) {
	e.mu.Lock()
	e.now = e.now.Add(d)
	e.mu.Unlock()
}

// newTestEnv returns a server configured against a fresh fake provider.
// extra is merged into the config.
func newTestEnv(t *testing.T, extra map[string]any) *testEnv {
	t.Helper()
	env := &testEnv{t: t, dir: t.TempDir(), now: time.Unix(1_700_000_000, 0)}
	env.idp = newFakeIDP(t, env.clock)
	env.s = env.newServer()
	secretFile := filepath.Join(t.TempDir(), "secret")
	os.WriteFile(secretFile, []byte(env.idp.secret+"\n"), 0o600)
	cfg := map[string]any{"issuer": env.idp.url(), "clientId": "kigumi", "clientSecretFile": secretFile}
	for k, v := range extra {
		cfg[k] = v
	}
	raw, _ := json.Marshal(cfg)
	if err := env.s.applyConfig(raw); err != nil {
		t.Fatal(err)
	}
	return env
}

// newServer returns another server on the same data directory and clock.
func (e *testEnv) newServer() *server {
	e.t.Helper()
	s, err := newServer(testToken, e.dir, testBase)
	if err != nil {
		e.t.Fatal(err)
	}
	s.now = e.clock
	s.client = e.idp.srv.Client()
	return s
}

func (e *testEnv) do(method, target string, cookies []*http.Cookie, hdr map[string]string) *httptest.ResponseRecorder {
	e.t.Helper()
	req := httptest.NewRequest(method, target, nil)
	req.Header.Set("Authorization", "Bearer "+testToken)
	req.Header.Set("X-Forwarded-Prefix", "/oidc")
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	for _, c := range cookies {
		req.AddCookie(c)
	}
	rec := httptest.NewRecorder()
	e.s.ServeHTTP(rec, req)
	apiSpec.Record(req, rec)
	return rec
}

func cookieOf(rec *httptest.ResponseRecorder, name string) *http.Cookie {
	for _, c := range rec.Result().Cookies() {
		if c.Name == name {
			return c
		}
	}
	return nil
}

func mustQuery(t *testing.T, raw string) url.Values {
	t.Helper()
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	return u.Query()
}

// startLogin opens <mount>/login and returns the redirect and flow cookie.
func (e *testEnv) startLogin(next string) (string, *http.Cookie) {
	e.t.Helper()
	rec := e.do("GET", "/oidc/login?next="+url.QueryEscape(next), nil, nil)
	if rec.Code != 302 {
		e.t.Fatalf("login: %d %s", rec.Code, rec.Body)
	}
	c := cookieOf(rec, flowCookieName)
	if c == nil || c.Value == "" {
		e.t.Fatal("no flow cookie")
	}
	return rec.Header().Get("Location"), c
}

// signIn runs the whole flow with claim overrides and returns the callback response.
func (e *testEnv) signIn(next string, claims map[string]any, signWith *fakeKey) *httptest.ResponseRecorder {
	e.t.Helper()
	loc, flowCookie := e.startLogin(next)
	code, state := e.idp.authorize(loc, claims, signWith)
	return e.do("GET", "/oidc/callback?code="+url.QueryEscape(code)+"&state="+url.QueryEscape(state), []*http.Cookie{flowCookie}, nil)
}

// authenticate asks the auth.v1 endpoint about a request carrying cookies.
func (e *testEnv) authenticate(cookies ...*http.Cookie) string {
	e.t.Helper()
	var parts []string
	for _, c := range cookies {
		parts = append(parts, c.Name+"="+c.Value)
	}
	body, _ := json.Marshal(map[string]any{"method": "GET", "path": "/catalog", "host": "x", "headers": map[string][]string{"Cookie": {strings.Join(parts, "; ")}}})
	req := httptest.NewRequest("POST", "/_kigumi/cap/auth.v1/authenticate", bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+testToken)
	rec := httptest.NewRecorder()
	e.s.ServeHTTP(rec, req)
	apiSpec.Record(req, rec)
	if rec.Code != 200 {
		e.t.Fatalf("authenticate: %d %s", rec.Code, rec.Body)
	}
	return strings.TrimSpace(rec.Body.String())
}

const carol = `{"identity":{"sub":"carol","name":"Carol Example","email":"carol@example.com"}}`
const nobody = `{"identity":null}`

// failed checks for the friendly error page and that no session was set.
func failed(t *testing.T, rec *httptest.ResponseRecorder, code int, text string) {
	t.Helper()
	body := rec.Body.String()
	if rec.Code != code || !strings.Contains(body, "Sign-in failed") || !strings.Contains(body, text) {
		t.Fatalf("got %d, want %d with %q: %s", rec.Code, code, text, body)
	}
	if c := cookieOf(rec, sessionCookieName); c != nil {
		t.Fatalf("session cookie set on failure: %+v", c)
	}
	for k, want := range map[string]string{"Content-Security-Policy": pageCSP, "X-Frame-Options": "DENY", "Cache-Control": "no-store"} {
		if rec.Header().Get(k) != want {
			t.Errorf("%s = %q", k, rec.Header().Get(k))
		}
	}
	for _, want := range []string{"<kigumi-shell bare>", `href="/_kigumi/ui/kit.css"`, `href="/oidc/login?next=`} {
		if !strings.Contains(body, want) {
			t.Errorf("error page lacks %s", want)
		}
	}
}

func TestHappyPath(t *testing.T) {
	env := newTestEnv(t, nil)
	loc, flowCookie := env.startLogin("/catalog/x?a=1")
	q := mustQuery(t, loc)
	if q.Get("redirect_uri") != testBase+"/oidc/callback" || q.Get("scope") != "openid profile email" ||
		len(q.Get("state")) < 40 || len(q.Get("nonce")) < 40 || len(q.Get("code_challenge")) != 43 {
		t.Fatalf("authorization request %v", q)
	}
	if flowCookie.Path != "/oidc" || !flowCookie.HttpOnly || flowCookie.SameSite != http.SameSiteLaxMode || flowCookie.MaxAge != 600 || flowCookie.Secure {
		t.Fatalf("flow cookie %+v", flowCookie)
	}
	code, state := env.idp.authorize(loc, nil, nil)
	callback := "/oidc/callback?code=" + url.QueryEscape(code) + "&state=" + url.QueryEscape(state)
	rec := env.do("GET", callback, []*http.Cookie{flowCookie}, nil)
	if rec.Code != 303 || rec.Header().Get("Location") != "/catalog/x?a=1" {
		t.Fatalf("callback: %d %v %s", rec.Code, rec.Header(), rec.Body)
	}
	sess := cookieOf(rec, sessionCookieName)
	if sess == nil || sess.Path != "/" || !sess.HttpOnly || sess.SameSite != http.SameSiteLaxMode || sess.MaxAge != 12*3600 {
		t.Fatalf("session cookie %+v", sess)
	}
	if c := cookieOf(rec, flowCookieName); c == nil || c.MaxAge != -1 || c.Path != "/oidc" {
		t.Fatalf("flow cookie not cleared: %+v", c)
	}
	if got := env.authenticate(sess); got != carol {
		t.Fatalf("authenticate: %s", got)
	}
	if got := env.authenticate(&http.Cookie{Name: sessionCookieName, Value: sess.Value + "x"}); got != nobody {
		t.Fatalf("forged cookie: %s", got)
	}
	// The state is single use.
	failed(t, env.do("GET", callback, []*http.Cookie{flowCookie}, nil), 400, "expired")

	// Sessions are on disk, mode 0600, without the cookie value, and survive a restart.
	path := filepath.Join(env.dir, sessionsFileName)
	st, err := os.Stat(path)
	if err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("sessions file: %v %v", err, st)
	}
	if b, _ := os.ReadFile(path); bytes.Contains(b, []byte(sess.Value)) {
		t.Fatal("sessions file holds the cookie value")
	}
	env.s = env.newServer()
	env.s.applyConfig(fmt.Appendf(nil, `{"issuer":%q,"clientId":"kigumi"}`, env.idp.url()))
	if got := env.authenticate(sess); got != carol {
		t.Fatalf("after restart: %s", got)
	}
	// Signed in already: login goes straight to next.
	rec = env.do("GET", "/oidc/login?next=/home", []*http.Cookie{sess}, nil)
	if rec.Code != 303 || rec.Header().Get("Location") != "/home" {
		t.Fatalf("login while signed in: %d %v", rec.Code, rec.Header())
	}
}

func TestHappyPathES256AndOptions(t *testing.T) {
	env := newTestEnv(t, map[string]any{"scopes": []string{"openid", "groups"}, "usernameClaim": "email", "secureCookie": true,
		"redirectURL": "https://kigumi.example/sso/cb", "sessionTTL": "1h", "label": "Acme"})
	env.idp.rotate(newECKey(t, "e1"), false)
	loc, flowCookie := env.startLogin("/")
	q := mustQuery(t, loc)
	if q.Get("scope") != "openid groups" || q.Get("redirect_uri") != "https://kigumi.example/sso/cb" || !flowCookie.Secure {
		t.Fatalf("authorization request %v, cookie %+v", q, flowCookie)
	}
	code, state := env.idp.authorize(loc, nil, nil)
	rec := env.do("GET", "/oidc/callback?code="+code+"&state="+url.QueryEscape(state), []*http.Cookie{flowCookie}, nil)
	sess := cookieOf(rec, sessionCookieName)
	if rec.Code != 303 || sess == nil || !sess.Secure || sess.MaxAge != 3600 {
		t.Fatalf("callback: %d %s %+v", rec.Code, rec.Body, sess)
	}
	if got := env.authenticate(sess); !strings.Contains(got, `"sub":"carol@example.com"`) {
		t.Fatalf("authenticate: %s", got)
	}
}

func TestBadState(t *testing.T) {
	env := newTestEnv(t, nil)
	loc, flowCookie := env.startLogin("/x")
	code, state := env.idp.authorize(loc, nil, nil)
	// Unknown state.
	failed(t, env.do("GET", "/oidc/callback?code="+code+"&state=forged", []*http.Cookie{flowCookie}, nil), 400, "expired")
	// Right state, but no flow cookie (another browser): the flow is used up.
	loc, _ = env.startLogin("/x")
	code, state = env.idp.authorize(loc, nil, nil)
	failed(t, env.do("GET", "/oidc/callback?code="+code+"&state="+url.QueryEscape(state), nil, nil), 400, "expired")
	// Right state with another sign-in's cookie.
	loc, _ = env.startLogin("/x")
	_, other := env.startLogin("/y")
	code, state = env.idp.authorize(loc, nil, nil)
	failed(t, env.do("GET", "/oidc/callback?code="+code+"&state="+url.QueryEscape(state), []*http.Cookie{other}, nil), 400, "expired")
	// An expired flow.
	loc, flowCookie = env.startLogin("/x")
	code, state = env.idp.authorize(loc, nil, nil)
	env.advance(11 * time.Minute)
	failed(t, env.do("GET", "/oidc/callback?code="+code+"&state="+url.QueryEscape(state), []*http.Cookie{flowCookie}, nil), 400, "expired")
}

func TestIDTokenRejected(t *testing.T) {
	stranger := newRSAKey(t, "k1") // same kid as the provider's key, different key
	for name, c := range map[string]struct {
		claims   map[string]any
		signWith *fakeKey
	}{
		"bad nonce":          {claims: map[string]any{"nonce": "other"}},
		"no nonce":           {claims: map[string]any{"nonce": nil}},
		"wrong aud":          {claims: map[string]any{"aud": "someone-else"}},
		"aud list, no azp":   {claims: map[string]any{"aud": []string{"kigumi", "other"}}},
		"azp mismatch":       {claims: map[string]any{"aud": []string{"kigumi", "other"}, "azp": "other"}},
		"wrong iss":          {claims: map[string]any{"iss": "https://evil.example"}},
		"expired":            {claims: map[string]any{"exp": 1_700_000_000 - 120}},
		"no exp":             {claims: map[string]any{"exp": nil}},
		"issued in future":   {claims: map[string]any{"iat": 1_700_000_000 + 3600}},
		"not yet valid":      {claims: map[string]any{"nbf": 1_700_000_000 + 3600}},
		"bad signature":      {signWith: &stranger},
		"aud of wrong type":  {claims: map[string]any{"aud": 5}},
		"exp of wrong type":  {claims: map[string]any{"exp": "tomorrow"}},
		"nonce of wrong typ": {claims: map[string]any{"nonce": 7}},
	} {
		t.Run(name, func(t *testing.T) {
			env := newTestEnv(t, nil)
			failed(t, env.signIn("/", c.claims, c.signWith), 401, "could not be verified")
		})
	}
	// Within the clock skew is fine.
	env := newTestEnv(t, nil)
	if rec := env.signIn("/", map[string]any{"exp": 1_700_000_000 - 30, "iat": 1_700_000_000 + 30}, nil); rec.Code != 303 {
		t.Fatalf("within skew: %d %s", rec.Code, rec.Body)
	}
	// azp naming this client with several audiences is fine.
	if rec := env.signIn("/", map[string]any{"aud": []string{"other", "kigumi"}, "azp": "kigumi"}, nil); rec.Code != 303 {
		t.Fatalf("aud list with azp: %d %s", rec.Code, rec.Body)
	}
}

func TestKeyRotation(t *testing.T) {
	env := newTestEnv(t, nil)
	env.s.idp.minRefetch = time.Minute
	if rec := env.signIn("/", nil, nil); rec.Code != 303 {
		t.Fatalf("first: %d %s", rec.Code, rec.Body)
	}
	if env.idp.hits() != 1 {
		t.Fatalf("jwks fetched %d times", env.idp.hits())
	}
	// Cached keys serve the next sign-in.
	if rec := env.signIn("/", nil, nil); rec.Code != 303 || env.idp.hits() != 1 {
		t.Fatalf("second: %d, %d fetches", rec.Code, env.idp.hits())
	}
	// The provider rotates to k2 (dropping k1): the unknown kid triggers a refetch.
	env.advance(2 * time.Minute)
	env.idp.rotate(newRSAKey(t, "k2"), false)
	if rec := env.signIn("/", nil, nil); rec.Code != 303 || env.idp.hits() != 2 {
		t.Fatalf("after rotation: %d %s, %d fetches", rec.Code, rec.Body, env.idp.hits())
	}
	// A kid nobody published fails, and refetches are rate limited.
	ghost := newRSAKey(t, "ghost")
	failed(t, env.signIn("/", nil, &ghost), 401, "could not be verified")
	failed(t, env.signIn("/", nil, &ghost), 401, "could not be verified")
	if env.idp.hits() != 2 {
		t.Fatalf("unknown kid refetched within the limit: %d fetches", env.idp.hits())
	}
	env.advance(2 * time.Minute)
	failed(t, env.signIn("/", nil, &ghost), 401, "could not be verified")
	if env.idp.hits() != 3 {
		t.Fatalf("no refetch after the limit: %d fetches", env.idp.hits())
	}
	// Keys go stale after jwksTTL and are fetched again.
	env.advance(jwksTTL)
	if rec := env.signIn("/", nil, nil); rec.Code != 303 || env.idp.hits() != 4 {
		t.Fatalf("stale keys: %d, %d fetches", rec.Code, env.idp.hits())
	}
}

func TestPKCEMismatch(t *testing.T) {
	env := newTestEnv(t, nil)
	loc, flowCookie := env.startLogin("/")
	code, state := env.idp.authorize(loc, nil, nil)
	env.idp.mu.Lock()
	g := env.idp.codes[code]
	g.challenge = "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA" // not this verifier's
	env.idp.codes[code] = g
	env.idp.mu.Unlock()
	failed(t, env.do("GET", "/oidc/callback?code="+code+"&state="+url.QueryEscape(state), []*http.Cookie{flowCookie}, nil), 502, "did not accept")
	if e := env.idp.tokenErrors; len(e) != 1 || e[0] != "invalid_grant" {
		t.Fatalf("token errors %v", e)
	}
}

func TestClientAuthentication(t *testing.T) {
	// client_secret_post when the provider supports only that.
	env := newTestEnv(t, nil)
	env.idp.authMethods = []string{"client_secret_post"}
	if rec := env.signIn("/", nil, nil); rec.Code != 303 {
		t.Fatalf("client_secret_post: %d %s %v", rec.Code, rec.Body, env.idp.tokenErrors)
	}
	// A public client sends only its client_id.
	env = newTestEnv(t, nil)
	env.idp.secret = ""
	env.s.applyConfig(fmt.Appendf(nil, `{"issuer":%q,"clientId":"kigumi"}`, env.idp.url()))
	if rec := env.signIn("/", nil, nil); rec.Code != 303 {
		t.Fatalf("public client: %d %s %v", rec.Code, rec.Body, env.idp.tokenErrors)
	}
	// A wrong secret fails at the token endpoint.
	env = newTestEnv(t, nil)
	env.idp.secret = "rotated"
	failed(t, env.signIn("/", nil, nil), 502, "did not accept")
}

func TestUsernameClaim(t *testing.T) {
	for name, v := range map[string]any{"missing": nil, "empty": "", "not a string": 42, "full ref": "user:default/alice", "slash": "a/b", "space": "carol x"} {
		t.Run(name, func(t *testing.T) {
			env := newTestEnv(t, nil)
			failed(t, env.signIn("/", map[string]any{"preferred_username": v}, nil), 403, "no user name")
		})
	}
}

func TestProviderErrorPage(t *testing.T) {
	env := newTestEnv(t, nil)
	loc, flowCookie := env.startLogin("/catalog")
	_, state := env.idp.authorize(loc, nil, nil)
	rec := env.do("GET", "/oidc/callback?error=access_denied&error_description=%3Cb%3Enope&state="+url.QueryEscape(state), []*http.Cookie{flowCookie}, nil)
	failed(t, rec, 401, "cancelled or refused")
	if body := rec.Body.String(); !strings.Contains(body, "<code>access_denied</code>") || strings.Contains(body, "nope") ||
		!strings.Contains(body, `href="/oidc/login?next=%2Fcatalog"`) {
		t.Fatalf("error page: %s", body)
	}
	// Another error code is shown when well-formed, never otherwise.
	loc, flowCookie = env.startLogin("/")
	_, state = env.idp.authorize(loc, nil, nil)
	rec = env.do("GET", "/oidc/callback?error=temporarily_unavailable&state="+url.QueryEscape(state), []*http.Cookie{flowCookie}, nil)
	failed(t, rec, 401, "could not sign you in")
	if !strings.Contains(rec.Body.String(), "temporarily_unavailable") {
		t.Error("code not shown")
	}
	loc, flowCookie = env.startLogin("/")
	_, state = env.idp.authorize(loc, nil, nil)
	rec = env.do("GET", "/oidc/callback?error=%3Cscript%3E&state="+url.QueryEscape(state), []*http.Cookie{flowCookie}, nil)
	failed(t, rec, 401, "could not sign you in")
	if strings.Contains(rec.Body.String(), "script&gt;") || strings.Contains(rec.Body.String(), "Error code") {
		t.Error("malformed code shown")
	}
	// No code at all.
	loc, flowCookie = env.startLogin("/")
	_, state = env.idp.authorize(loc, nil, nil)
	failed(t, env.do("GET", "/oidc/callback?state="+url.QueryEscape(state), []*http.Cookie{flowCookie}, nil), 400, "no authorization code")
}

func TestDiscoveryFailures(t *testing.T) {
	env := newTestEnv(t, nil)
	env.idp.issuer = "https://other.example"
	failed(t, env.do("GET", "/oidc/login", nil, nil), 502, "cannot be reached")
	// Unreachable provider.
	env = newTestEnv(t, nil)
	env.idp.srv.Close()
	failed(t, env.do("GET", "/oidc/login?next=/x", nil, nil), 502, "cannot be reached")
}

func TestLogout(t *testing.T) {
	env := newTestEnv(t, nil)
	env.idp.endSession = true
	sess := cookieOf(env.signIn("/", nil, nil), sessionCookieName)
	rec := env.do("POST", "/oidc/logout", []*http.Cookie{sess}, nil)
	if rec.Code != 303 {
		t.Fatalf("logout: %d", rec.Code)
	}
	loc := rec.Header().Get("Location")
	q := mustQuery(t, loc)
	if !strings.HasPrefix(loc, env.idp.url()+"/logout?") || q.Get("x") != "1" || q.Get("post_logout_redirect_uri") != testBase+"/" ||
		q.Get("client_id") != "kigumi" || strings.Count(q.Get("id_token_hint"), ".") != 2 {
		t.Fatalf("end session redirect %q", loc)
	}
	if c := cookieOf(rec, sessionCookieName); c == nil || c.MaxAge != -1 || c.Path != "/" {
		t.Fatalf("cookie not cleared: %+v", c)
	}
	if got := env.authenticate(sess); got != nobody {
		t.Fatalf("session survived logout: %s", got)
	}
	// Logging out again, or without a session, stays local.
	if rec := env.do("POST", "/oidc/logout", []*http.Cookie{sess}, nil); rec.Code != 303 || rec.Header().Get("Location") != "/" {
		t.Fatalf("second logout: %d %v", rec.Code, rec.Header())
	}
	// A configured post-logout URL.
	env.s.applyConfig(fmt.Appendf(nil, `{"issuer":%q,"clientId":"kigumi","postLogoutRedirectURL":"https://kigumi.example/bye"}`, env.idp.url()))
	env.idp.secret = ""
	sess = cookieOf(env.signIn("/", nil, nil), sessionCookieName)
	loc = env.do("POST", "/oidc/logout", []*http.Cookie{sess}, nil).Header().Get("Location")
	if mustQuery(t, loc).Get("post_logout_redirect_uri") != "https://kigumi.example/bye" {
		t.Fatalf("post logout %q", loc)
	}
	if rec := env.do("GET", "/oidc/logout", nil, nil); rec.Code != 405 {
		t.Errorf("GET logout: %d", rec.Code)
	}
}

func TestLogoutWithoutEndSession(t *testing.T) {
	env := newTestEnv(t, nil)
	sess := cookieOf(env.signIn("/", nil, nil), sessionCookieName)
	rec := env.do("POST", "/oidc/logout", []*http.Cookie{sess}, nil)
	if rec.Code != 303 || rec.Header().Get("Location") != "/" {
		t.Fatalf("logout: %d %v", rec.Code, rec.Header())
	}
	if got := env.authenticate(sess); got != nobody {
		t.Fatalf("session survived logout: %s", got)
	}
}

func TestSessionExpiry(t *testing.T) {
	env := newTestEnv(t, nil)
	sess := cookieOf(env.signIn("/", nil, nil), sessionCookieName)
	env.advance(11 * time.Hour)
	if got := env.authenticate(sess); got != carol {
		t.Fatalf("11h: %s", got)
	}
	// Lowering sessionTTL ends older sessions.
	env.s.applyConfig(fmt.Appendf(nil, `{"issuer":%q,"clientId":"kigumi","sessionTTL":"10h"}`, env.idp.url()))
	if got := env.authenticate(sess); got != nobody {
		t.Fatalf("lowered TTL: %s", got)
	}
	env.s.applyConfig(fmt.Appendf(nil, `{"issuer":%q,"clientId":"kigumi"}`, env.idp.url()))
	if got := env.authenticate(sess); got != carol {
		t.Fatalf("restored TTL: %s", got)
	}
	env.advance(time.Hour)
	if got := env.authenticate(sess); got != nobody {
		t.Fatalf("12h: %s", got)
	}
	// Expired sessions are dropped from the file at the next write.
	env.idp.secret = ""
	env.s.applyConfig(fmt.Appendf(nil, `{"issuer":%q,"clientId":"kigumi"}`, env.idp.url()))
	env.signIn("/", nil, nil)
	b, _ := os.ReadFile(filepath.Join(env.dir, sessionsFileName))
	var m map[string]session
	if json.Unmarshal(b, &m) != nil || len(m) != 1 {
		t.Fatalf("sessions file %s", b)
	}
}

func TestNextValidation(t *testing.T) {
	for _, next := range []string{"//evil.com", `/\evil.com`, "https://evil.com", "javascript:alert(1)", "/x\ny", ""} {
		env := newTestEnv(t, nil)
		if rec := env.signIn(next, nil, nil); rec.Code != 303 || rec.Header().Get("Location") != "/" {
			t.Errorf("next %q: %d %q", next, rec.Code, rec.Header().Get("Location"))
		}
	}
}

func TestCustomMount(t *testing.T) {
	env := newTestEnv(t, nil)
	sso := map[string]string{"X-Forwarded-Prefix": "/sso"}
	rec := env.do("GET", "/sso/login", nil, sso)
	if q := mustQuery(t, rec.Header().Get("Location")); rec.Code != 302 || q.Get("redirect_uri") != testBase+"/sso/callback" {
		t.Fatalf("login: %d %v", rec.Code, rec.Header())
	}
	if c := cookieOf(rec, flowCookieName); c == nil || c.Path != "/sso" {
		t.Fatalf("flow cookie %+v", c)
	}
	for _, c := range []struct {
		method, path string
		code         int
	}{{"GET", "/oidc/login", 404}, {"GET", "/sso/other", 404}, {"POST", "/sso/login", 405}, {"POST", "/sso/callback", 405}, {"GET", "/sso/logout", 405},
		{"HEAD", "/sso/login", 405}, {"HEAD", "/sso/callback", 405}} {
		if rec := env.do(c.method, c.path, nil, sso); rec.Code != c.code {
			t.Errorf("%s %s: %d, want %d", c.method, c.path, rec.Code, c.code)
		}
	}
}

// Secrets, codes and tokens never reach the log, whatever happens.
func TestNothingSecretLogged(t *testing.T) {
	var buf bytes.Buffer
	var mu sync.Mutex
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(writerFunc(func(p []byte) (int, error) {
		mu.Lock()
		defer mu.Unlock()
		return buf.Write(p)
	}), &slog.HandlerOptions{Level: slog.LevelDebug})))
	defer slog.SetDefault(old)

	env := newTestEnv(t, nil)
	loc, flowCookie := env.startLogin("/")
	code, state := env.idp.authorize(loc, nil, nil)
	rec := env.do("GET", "/oidc/callback?code="+code+"&state="+url.QueryEscape(state), []*http.Cookie{flowCookie}, nil)
	sess := cookieOf(rec, sessionCookieName)
	env.do("POST", "/oidc/logout", []*http.Cookie{sess}, nil)
	env.idp.secret = "other" // the next exchange fails
	failed(t, env.signIn("/", nil, nil), 502, "did not accept")
	env.idp.secret = "s3cret-value"
	failed(t, env.signIn("/", map[string]any{"nonce": "x"}, nil), 401, "verified")

	mu.Lock()
	log := buf.String()
	mu.Unlock()
	for _, secret := range []string{"s3cret-value", code, state, sess.Value, flowCookie.Value, mustQuery(t, loc).Get("nonce")} {
		if strings.Contains(log, secret) {
			t.Errorf("log contains %q:\n%s", secret, log)
		}
	}
	if !strings.Contains(log, "signed in") || !strings.Contains(log, "invalid_client") {
		t.Errorf("expected log lines missing:\n%s", log)
	}
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }
