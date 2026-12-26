package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/health"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/oidc"
	records "kigumi.sadman.xyz/kigumi-plugins/sdk/go/store"
)

const (
	testToken = "tok-123"
	testBase  = "http://kigumi.test"
)

type testEnv struct {
	t    *testing.T
	s    *server
	idp  *fakeIDP
	core *fakeCore
	dir  string
	cfg  map[string]any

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
	env.core = newFakeCore(t)
	env.s = env.newServer()
	secretFile := filepath.Join(t.TempDir(), "secret")
	os.WriteFile(secretFile, []byte(env.idp.secret+"\n"), 0o600)
	cfg := map[string]any{"issuer": env.idp.url(), "clientId": "kigumi", "clientSecretFile": secretFile}
	for k, v := range extra {
		cfg[k] = v
	}
	env.cfg = cfg
	env.s.configure(t, cfg)
	return env
}

func (s *server) configure(t *testing.T, cfg map[string]any) {
	t.Helper()
	raw, _ := json.Marshal(cfg)
	if err := s.applyConfig(raw); err != nil {
		t.Fatal(err)
	}
}

// replicaOn returns another replica of the plugin, at the same provider and core,
// with its records in db and a data directory of its own.
func (e *testEnv) replicaOn(db *records.DB, extra map[string]any) *testEnv {
	e.t.Helper()
	c := &testEnv{t: e.t, idp: e.idp, core: e.core, dir: e.t.TempDir(), cfg: maps.Clone(e.cfg)}
	maps.Copy(c.cfg, extra)
	c.s = e.serverOn(db, c.dir)
	c.s.configure(e.t, c.cfg)
	return c
}

func testDB(t testing.TB, dir string) *records.DB {
	t.Helper()
	db, err := records.Open(context.Background(), records.Options{DataDir: dir, Migrations: migrations})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

// newServer returns another server on the same data directory and clock.
func (e *testEnv) newServer() *server {
	e.t.Helper()
	if e.s != nil {
		e.s.db.Close() // as a restart does
	}
	return e.serverOn(testDB(e.t, e.dir), e.dir)
}

func (e *testEnv) serverOn(db *records.DB, dir string) *server {
	s := newServer(testToken, db, dir, testBase)
	s.now, s.flows.kept.Now, s.seen.kept.Now = e.clock, e.clock, e.clock
	s.client = e.idp.srv.Client()
	s.core = e.core.srv.URL
	return s
}

func (e *testEnv) do(method, target string, hdr map[string]string) *httptest.ResponseRecorder {
	e.t.Helper()
	return e.doBody(method, target, "", hdr)
}

func (e *testEnv) doBody(method, target, body string, hdr map[string]string) *httptest.ResponseRecorder {
	e.t.Helper()
	req := httptest.NewRequest(method, target, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+testToken)
	req.Header.Set("X-Forwarded-Prefix", "/oidc")
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	contracts.Handler(e.s).ServeHTTP(rec, req)
	return rec
}

func mustQuery(t *testing.T, raw string) url.Values {
	t.Helper()
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	return u.Query()
}

// fakeCore answers the plugin's calls to core: tickets (login "gone" is
// unknown, "down" fails, any other gets one) and sessions/end (failing
// while down is set). It records each call.
type fakeCore struct {
	srv *httptest.Server

	mu      sync.Mutex
	tickets []map[string]any
	ends    []string
	auth    []string
	down    bool
	// perms are the permissions core's permission.v1 provider grants, as
	// "<sub> <permission>"; nil is no provider.
	perms map[string]bool
}

func newFakeCore(t *testing.T) *fakeCore {
	fc := &fakeCore{}
	fc.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		json.NewDecoder(r.Body).Decode(&body)
		fc.mu.Lock()
		defer fc.mu.Unlock()
		fc.auth = append(fc.auth, r.Method+" "+r.URL.Path+" "+r.Header.Get("Authorization"))
		switch r.URL.Path {
		case "/_kigumi/login/tickets":
			fc.tickets = append(fc.tickets, body)
			switch body["login"] {
			case "gone":
				w.WriteHeader(http.StatusNotFound)
			case "down":
				w.WriteHeader(http.StatusInternalServerError)
			case "busy":
				w.WriteHeader(http.StatusServiceUnavailable)
				json.NewEncoder(w).Encode(map[string]any{"error": map[string]string{"code": "catalog_unavailable", "message": "try again shortly"}})
			default:
				w.WriteHeader(http.StatusCreated)
				json.NewEncoder(w).Encode(map[string]string{"redirect": "/_kigumi/login/complete?ticket=t-" + body["login"].(string)})
			}
		case "/_kigumi/sessions/end":
			if fc.down {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			fc.ends = append(fc.ends, body["externalId"].(string))
			json.NewEncoder(w).Encode(map[string]int{"ended": 1})
		case "/_kigumi/cap/permission.v1/authorize":
			if fc.perms == nil {
				w.WriteHeader(http.StatusNotFound)
				json.NewEncoder(w).Encode(map[string]any{"error": map[string]string{"code": "capability_not_found", "message": "none"}})
				return
			}
			sub := claimsOf(r.Header.Get("X-Kigumi-Identity")).Sub
			var res []map[string]bool
			checks, _ := body["checks"].([]any)
			for _, c := range checks {
				p, _ := c.(map[string]any)["permission"].(string)
				res = append(res, map[string]bool{"allow": fc.perms[sub+" "+p]})
			}
			json.NewEncoder(w).Encode(map[string]any{"results": res})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(fc.srv.Close)
	return fc
}

// lastTicket is the body of the last ticket request.
func (fc *fakeCore) lastTicket() map[string]any {
	fc.mu.Lock()
	defer fc.mu.Unlock()
	if len(fc.tickets) == 0 {
		return nil
	}
	return fc.tickets[len(fc.tickets)-1]
}

func (fc *fakeCore) ended() []string {
	fc.mu.Lock()
	defer fc.mu.Unlock()
	return append([]string(nil), fc.ends...)
}

// startLogin opens <mount>/login for core's login id and returns the
// redirect to the provider.
func (e *testEnv) startLogin(login string) string {
	e.t.Helper()
	rec := e.do("GET", "/oidc/login?login="+url.QueryEscape(login), nil)
	if rec.Code != 302 {
		e.t.Fatalf("login: %d %s", rec.Code, rec.Body)
	}
	if len(rec.Result().Cookies()) != 0 {
		e.t.Fatalf("the plugin set cookies: %v", rec.Result().Cookies())
	}
	return rec.Header().Get("Location")
}

// signIn runs the whole flow for login L1 with claim overrides and returns
// the callback response.
func (e *testEnv) signIn(claims map[string]any, signWith *fakeKey) *httptest.ResponseRecorder {
	e.t.Helper()
	return e.signInAs("L1", claims, signWith)
}

func (e *testEnv) signInAs(login string, claims map[string]any, signWith *fakeKey) *httptest.ResponseRecorder {
	e.t.Helper()
	loc := e.startLogin(login)
	code, state := e.idp.authorize(loc, claims, signWith)
	return e.do("GET", "/oidc/callback?code="+url.QueryEscape(code)+"&state="+url.QueryEscape(state), nil)
}

// handle signs in and returns the externalId handed to core.
func (e *testEnv) handle(claims map[string]any) string {
	e.t.Helper()
	if rec := e.signIn(claims, nil); rec.Code != 303 {
		e.t.Fatalf("sign-in: %d %s", rec.Code, rec.Body)
	}
	h, _ := e.core.lastTicket()["externalId"].(string)
	if len(h) < 40 {
		e.t.Fatalf("externalId %q", h)
	}
	return h
}

// check asks the session check about sub's session with externalId.
func (e *testEnv) check(sub, externalID string) string {
	e.t.Helper()
	body, _ := json.Marshal(map[string]string{"sub": sub, "externalId": externalID})
	rec := e.doBody("POST", "/_kigumi/cap/auth.v1/session", string(body), nil)
	if rec.Code != 200 {
		e.t.Fatalf("session check: %d %s", rec.Code, rec.Body)
	}
	return strings.TrimSpace(rec.Body.String())
}

// logout tells the plugin sub's session with externalId ended, returning
// the redirect it answers.
func (e *testEnv) logout(sub, externalID string) string {
	e.t.Helper()
	body, _ := json.Marshal(map[string]string{"sub": sub, "externalId": externalID})
	rec := e.doBody("POST", "/_kigumi/cap/auth.v1/logout", string(body), nil)
	var out struct{ Redirect *string }
	if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &out) != nil {
		e.t.Fatalf("logout: %d %s", rec.Code, rec.Body)
	}
	if out.Redirect == nil {
		return ""
	}
	return *out.Redirect
}

const carol = `{"identity":{"sub":"carol","name":"Carol Example","email":"carol@example.com","idpSubject":"CiQwOGE4Njg0Yi1kYjg4"}}`
const nobody = `{"identity":null}`

// failed checks for the friendly error page.
func failed(t *testing.T, rec *httptest.ResponseRecorder, code int, text string) {
	t.Helper()
	body := rec.Body.String()
	if rec.Code != code || !strings.Contains(body, "Sign-in failed") || !strings.Contains(body, text) {
		t.Fatalf("got %d, want %d with %q: %s", rec.Code, code, text, body)
	}
	for k, want := range map[string]string{"Content-Security-Policy": pageCSP, "X-Frame-Options": "DENY", "Cache-Control": "no-store"} {
		if rec.Header().Get(k) != want {
			t.Errorf("%s = %q", k, rec.Header().Get(k))
		}
	}
	for _, want := range []string{"<kigumi-shell bare>", `href="/_kigumi/ui/kit.css"`, `href="/oidc/login"`} {
		if !strings.Contains(body, want) {
			t.Errorf("error page lacks %s", want)
		}
	}
}

func TestHappyPath(t *testing.T) {
	env := newTestEnv(t, nil)
	loc := env.startLogin("L1")
	q := mustQuery(t, loc)
	if q.Get("redirect_uri") != testBase+"/oidc/callback" || q.Get("scope") != "openid profile email" ||
		len(q.Get("state")) < 40 || len(q.Get("nonce")) < 40 || len(q.Get("code_challenge")) != 43 {
		t.Fatalf("authorization request %v", q)
	}
	code, state := env.idp.authorize(loc, map[string]any{"sid": "idp-session-1"}, nil)
	callback := "/oidc/callback?code=" + url.QueryEscape(code) + "&state=" + url.QueryEscape(state)
	rec := env.do("GET", callback, nil)
	if rec.Code != 303 || rec.Header().Get("Location") != "/_kigumi/login/complete?ticket=t-L1" || rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("callback: %d %v %s", rec.Code, rec.Header(), rec.Body)
	}
	if len(rec.Result().Cookies()) != 0 {
		t.Errorf("the plugin set cookies: %v", rec.Result().Cookies())
	}
	b := env.core.lastTicket()
	id, _ := b["identity"].(map[string]any)
	if b["login"] != "L1" || id["sub"] != "carol" || id["name"] != "Carol Example" || id["email"] != "carol@example.com" || id["groups"] != nil {
		t.Errorf("ticket %v", b)
	}
	if na, err := time.Parse(time.RFC3339, b["notAfter"].(string)); err != nil || !na.Equal(env.clock().Add(12*time.Hour)) {
		t.Errorf("notAfter %v %v", b["notAfter"], err)
	}
	if env.core.auth[0] != "POST /_kigumi/login/tickets Bearer "+testToken {
		t.Errorf("called core with %s", env.core.auth[0])
	}
	h := b["externalId"].(string)
	if got := env.check("user:default/carol", h); got != carol {
		t.Fatalf("session check: %s", got)
	}
	// The state is single use.
	failed(t, env.do("GET", callback, nil), 400, "expired")

	// Sign-ins survive a restart.
	env.s = env.newServer()
	env.s.applyConfig(fmt.Appendf(nil, `{"issuer":%q,"clientId":"kigumi"}`, env.idp.url()))
	if got := env.check("user:default/carol", h); got != carol {
		t.Fatalf("after restart: %s", got)
	}
}

func (e *testEnv) secretFile() string {
	p := filepath.Join(e.t.TempDir(), "secret")
	os.WriteFile(p, []byte(e.idp.secret), 0o600)
	return p
}

func TestHappyPathES256AndOptions(t *testing.T) {
	env := newTestEnv(t, map[string]any{"scopes": []string{"openid", "groups"}, "usernameClaim": "email", "emailDomains": []string{"example.com"},
		"redirectURL": "https://kigumi.example/sso/cb", "sessionTTL": "1h", "label": "Acme"})
	env.idp.rotate(newECKey(t, "e1"), false)
	loc := env.startLogin("L1")
	q := mustQuery(t, loc)
	if q.Get("scope") != "openid groups" || q.Get("redirect_uri") != "https://kigumi.example/sso/cb" {
		t.Fatalf("authorization request %v", q)
	}
	code, state := env.idp.authorize(loc, map[string]any{"email_verified": true}, nil)
	if rec := env.do("GET", "/oidc/callback?code="+code+"&state="+url.QueryEscape(state), nil); rec.Code != 303 {
		t.Fatalf("callback: %d %s", rec.Code, rec.Body)
	}
	b := env.core.lastTicket()
	if id, _ := b["identity"].(map[string]any); id["sub"] != "carol" || b["notAfter"] != env.clock().Add(time.Hour).UTC().Format(time.RFC3339) {
		t.Fatalf("ticket %v", b)
	}
}

// The login page is reached through core, which starts the sign-in;
// reached directly, it sends the browser to core first.
func TestLoginStartsAtCore(t *testing.T) {
	env := newTestEnv(t, nil)
	for next, want := range map[string]string{
		"/catalog/x?a=1":      "/_kigumi/login?provider=auth-oidc&next=%2Fcatalog%2Fx%3Fa%3D1",
		"//evil.com":          "/_kigumi/login?provider=auth-oidc&next=%2F",
		`/\evil.com`:          "/_kigumi/login?provider=auth-oidc&next=%2F",
		"https://evil.com":    "/_kigumi/login?provider=auth-oidc&next=%2F",
		"javascript:alert(1)": "/_kigumi/login?provider=auth-oidc&next=%2F",
		"/x\ny":               "/_kigumi/login?provider=auth-oidc&next=%2F",
		"":                    "/_kigumi/login?provider=auth-oidc&next=%2F",
	} {
		rec := env.do("GET", "/oidc/login?next="+url.QueryEscape(next), nil)
		if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != want {
			t.Errorf("next %q: %d %s", next, rec.Code, rec.Header().Get("Location"))
		}
	}
}

// Run under another name (KIGUMI_PLUGIN_NAME), the plugin reports that name
// and starts sign-ins as that provider.
func TestConfiguredName(t *testing.T) {
	env := newTestEnv(t, nil)
	env.s.name = "auth-google"
	if body := env.do("GET", "/_kigumi/manifest", nil).Body.String(); !strings.Contains(body, `"name":"auth-google"`) {
		t.Errorf("manifest: %s", body)
	}
	if rec := env.do("GET", "/oidc/login", nil); rec.Header().Get("Location") != "/_kigumi/login?provider=auth-google&next=%2F" {
		t.Errorf("login: %d %s", rec.Code, rec.Header().Get("Location"))
	}
}

func TestBadState(t *testing.T) {
	env := newTestEnv(t, nil)
	loc := env.startLogin("L1")
	code, _ := env.idp.authorize(loc, nil, nil)
	failed(t, env.do("GET", "/oidc/callback?code="+code+"&state=forged", nil), 400, "expired")
	// An expired flow.
	loc = env.startLogin("L1")
	code, state := env.idp.authorize(loc, nil, nil)
	env.advance(11 * time.Minute)
	failed(t, env.do("GET", "/oidc/callback?code="+code+"&state="+url.QueryEscape(state), nil), 400, "expired")
	if env.core.lastTicket() != nil {
		t.Error("a failed sign-in reached core")
	}
}

func TestCoreFailures(t *testing.T) {
	env := newTestEnv(t, nil)
	// A sign-in core no longer has starts again.
	if rec := env.signInAs("gone", nil, nil); rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/_kigumi/login?provider=auth-oidc&next=%2F" {
		t.Errorf("gone: %d %s", rec.Code, rec.Header().Get("Location"))
	}
	failed(t, env.signInAs("down", nil, nil), http.StatusServiceUnavailable, "unavailable")
	// Core that cannot take sign-ins yet: briefly unavailable, no session.
	rec := env.signInAs("busy", nil, nil)
	failed(t, rec, http.StatusServiceUnavailable, "briefly unavailable. Try again shortly")
	if rec.Header().Get("Location") != "" || len(rec.Result().Cookies()) != 0 {
		t.Errorf("busy: %v", rec.Header())
	}
	env.s.core = ""
	failed(t, env.signIn(nil, nil), http.StatusServiceUnavailable, "unavailable")
	// None of them left a sign-in behind.
	if n, err := env.s.signins.removeAll(t.Context()); err != nil || n != 0 {
		t.Errorf("sign-ins left: %d %v", n, err)
	}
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
			failed(t, env.signIn(c.claims, c.signWith), 401, "could not be verified")
		})
	}
	// Within the clock skew is fine.
	env := newTestEnv(t, nil)
	if rec := env.signIn(map[string]any{"exp": 1_700_000_000 - 30, "iat": 1_700_000_000 + 30}, nil); rec.Code != 303 {
		t.Fatalf("within skew: %d %s", rec.Code, rec.Body)
	}
	// azp naming this client with several audiences is fine.
	if rec := env.signIn(map[string]any{"aud": []string{"other", "kigumi"}, "azp": "kigumi"}, nil); rec.Code != 303 {
		t.Fatalf("aud list with azp: %d %s", rec.Code, rec.Body)
	}
}

func TestKeyRotation(t *testing.T) {
	env := newTestEnv(t, nil)
	env.s.idp.keys.MinRefetch = time.Minute
	if rec := env.signIn(nil, nil); rec.Code != 303 {
		t.Fatalf("first: %d %s", rec.Code, rec.Body)
	}
	if env.idp.hits() != 1 {
		t.Fatalf("jwks fetched %d times", env.idp.hits())
	}
	// Cached keys serve the next sign-in.
	if rec := env.signIn(nil, nil); rec.Code != 303 || env.idp.hits() != 1 {
		t.Fatalf("second: %d, %d fetches", rec.Code, env.idp.hits())
	}
	// The provider rotates to k2 (dropping k1): the unknown kid triggers a refetch.
	env.advance(2 * time.Minute)
	env.idp.rotate(newRSAKey(t, "k2"), false)
	if rec := env.signIn(nil, nil); rec.Code != 303 || env.idp.hits() != 2 {
		t.Fatalf("after rotation: %d %s, %d fetches", rec.Code, rec.Body, env.idp.hits())
	}
	// A kid nobody published fails, and refetches are rate limited.
	ghost := newRSAKey(t, "ghost")
	failed(t, env.signIn(nil, &ghost), 401, "could not be verified")
	failed(t, env.signIn(nil, &ghost), 401, "could not be verified")
	if env.idp.hits() != 2 {
		t.Fatalf("unknown kid refetched within the limit: %d fetches", env.idp.hits())
	}
	env.advance(2 * time.Minute)
	failed(t, env.signIn(nil, &ghost), 401, "could not be verified")
	if env.idp.hits() != 3 {
		t.Fatalf("no refetch after the limit: %d fetches", env.idp.hits())
	}
	// Keys go stale after jwksTTL and are fetched again.
	env.advance(oidc.KeysTTL)
	if rec := env.signIn(nil, nil); rec.Code != 303 || env.idp.hits() != 4 {
		t.Fatalf("stale keys: %d, %d fetches", rec.Code, env.idp.hits())
	}
}

func TestPKCEMismatch(t *testing.T) {
	env := newTestEnv(t, nil)
	loc := env.startLogin("L1")
	code, state := env.idp.authorize(loc, nil, nil)
	env.idp.mu.Lock()
	g := env.idp.codes[code]
	g.challenge = "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA" // not this verifier's
	env.idp.codes[code] = g
	env.idp.mu.Unlock()
	failed(t, env.do("GET", "/oidc/callback?code="+code+"&state="+url.QueryEscape(state), nil), 503, "did not accept")
	if e := env.idp.tokenErrors; len(e) != 1 || e[0] != "invalid_grant" {
		t.Fatalf("token errors %v", e)
	}
}

func TestClientAuthentication(t *testing.T) {
	// client_secret_post when the provider supports only that.
	env := newTestEnv(t, nil)
	env.idp.authMethods = []string{"client_secret_post"}
	if rec := env.signIn(nil, nil); rec.Code != 303 {
		t.Fatalf("client_secret_post: %d %s %v", rec.Code, rec.Body, env.idp.tokenErrors)
	}
	// A public client sends only its client_id.
	env = newTestEnv(t, nil)
	env.idp.secret = ""
	env.s.applyConfig(fmt.Appendf(nil, `{"issuer":%q,"clientId":"kigumi"}`, env.idp.url()))
	if rec := env.signIn(nil, nil); rec.Code != 303 {
		t.Fatalf("public client: %d %s %v", rec.Code, rec.Body, env.idp.tokenErrors)
	}
	// A wrong secret fails at the token endpoint.
	env = newTestEnv(t, nil)
	env.idp.secret = "rotated"
	failed(t, env.signIn(nil, nil), 503, "did not accept")
}

func TestUsernameClaim(t *testing.T) {
	for name, v := range map[string]any{"missing": nil, "empty": "", "not a string": 42, "full ref": "user:default/alice", "slash": "a/b", "space": "carol x"} {
		t.Run(name, func(t *testing.T) {
			env := newTestEnv(t, nil)
			failed(t, env.signIn(map[string]any{"preferred_username": v}, nil), 403, "no user name")
		})
	}
}

func TestProviderErrorPage(t *testing.T) {
	env := newTestEnv(t, nil)
	loc := env.startLogin("L1")
	_, state := env.idp.authorize(loc, nil, nil)
	rec := env.do("GET", "/oidc/callback?error=access_denied&error_description=%3Cb%3Enope&state="+url.QueryEscape(state), nil)
	failed(t, rec, 401, "cancelled or refused")
	if body := rec.Body.String(); !strings.Contains(body, "<code>access_denied</code>") || strings.Contains(body, "nope") {
		t.Fatalf("error page: %s", body)
	}
	// Another error code is shown when well-formed, never otherwise.
	_, state = env.idp.authorize(env.startLogin("L1"), nil, nil)
	rec = env.do("GET", "/oidc/callback?error=temporarily_unavailable&state="+url.QueryEscape(state), nil)
	failed(t, rec, 401, "could not sign you in")
	if !strings.Contains(rec.Body.String(), "temporarily_unavailable") {
		t.Error("code not shown")
	}
	_, state = env.idp.authorize(env.startLogin("L1"), nil, nil)
	rec = env.do("GET", "/oidc/callback?error=%3Cscript%3E&state="+url.QueryEscape(state), nil)
	failed(t, rec, 401, "could not sign you in")
	if strings.Contains(rec.Body.String(), "script&gt;") || strings.Contains(rec.Body.String(), "Error code") {
		t.Error("malformed code shown")
	}
	// No code at all.
	_, state = env.idp.authorize(env.startLogin("L1"), nil, nil)
	failed(t, env.do("GET", "/oidc/callback?state="+url.QueryEscape(state), nil), 400, "no authorization code")
}

func TestDiscoveryFailures(t *testing.T) {
	env := newTestEnv(t, nil)
	env.idp.issuer = "https://other.example"
	failed(t, env.do("GET", "/oidc/login?login=L1", nil), 503, "is unreachable")
	// Unreachable provider.
	env = newTestEnv(t, nil)
	env.idp.srv.Close()
	failed(t, env.do("GET", "/oidc/login?login=L1", nil), 503, "is unreachable")
}

// discovered is env's ProviderDiscovered condition; the plugin stays ready
// whatever it is.
func (e *testEnv) discovered() health.Condition {
	e.t.Helper()
	rec := e.do("GET", "/_kigumi/health", nil)
	var a health.Answer
	json.Unmarshal(rec.Body.Bytes(), &a)
	if rec.Code != 200 {
		e.t.Errorf("health %d %s", rec.Code, rec.Body)
	}
	for _, c := range a.Conditions {
		if c.Type == "ProviderDiscovered" {
			return c
		}
	}
	e.t.Fatalf("no ProviderDiscovered: %+v", a)
	return health.Condition{}
}

func TestProviderDiscoveredCondition(t *testing.T) {
	env := newTestEnv(t, nil)
	if c := env.discovered(); c.Status != health.Unknown || c.Reason != "NotYetNeeded" {
		t.Errorf("before a sign-in: %+v", c)
	}
	env.do("GET", "/oidc/login?login=L1", nil)
	if c := env.discovered(); c.Status != health.True {
		t.Errorf("discovered: %+v", c)
	}
	// A refresh that fails keeps the document it had.
	env.idp.srv.Close()
	env.advance(2 * time.Hour)
	env.do("GET", "/oidc/login?login=L2", nil)
	if c := env.discovered(); c.Status != health.False || c.Reason != "RefreshFailed" {
		t.Errorf("refresh failed: %+v", c)
	}
	// None ever fetched: sign-ins fail.
	env = newTestEnv(t, nil)
	env.idp.issuer = "https://other.example"
	env.do("GET", "/oidc/login?login=L1", nil)
	if c := env.discovered(); c.Status != health.False || c.Reason != "DiscoveryFailed" || !strings.Contains(c.Message, "does not match") {
		t.Errorf("discovery failed: %+v", c)
	}
	// The provider is fixed: health asks it again, at most each probeEvery,
	// without a sign-in.
	env.idp.issuer = ""
	env.advance(probeEvery)
	deadline := time.Now().Add(5 * time.Second)
	for env.discovered().Status != health.True {
		if time.Now().After(deadline) {
			t.Fatalf("never probed again: %+v", env.discovered())
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestSessionCheck(t *testing.T) {
	env := newTestEnv(t, nil)
	h := env.handle(nil)
	for _, c := range []struct{ sub, handle, want string }{
		{"user:default/carol", h, carol},
		{"user:default/bob", h, nobody},
		{"user:default/carol", "nope", nobody},
		{"user:default/carol", "", nobody},
	} {
		if got := env.check(c.sub, c.handle); got != c.want {
			t.Errorf("%s %s: %s", c.sub, c.handle, got)
		}
	}
	env.advance(12 * time.Hour)
	if got := env.check("user:default/carol", h); got != nobody {
		t.Errorf("after sessionTTL: %s", got)
	}
	for _, b := range []string{``, `[]`, `{}`, `{"externalId":"x"}`, `{bad`} {
		if rec := env.doBody("POST", "/_kigumi/cap/auth.v1/session", b, nil); rec.Code != 400 {
			t.Errorf("body %q: %d", b, rec.Code)
		}
	}
}

func TestLogoutCall(t *testing.T) {
	env := newTestEnv(t, nil)
	env.idp.endSession = true
	h := env.handle(nil)
	if to := env.logout("user:default/bob", h); to != "" {
		t.Errorf("another user's sign-out: %q", to)
	}
	h = env.handle(nil)
	loc := env.logout("user:default/carol", h)
	q := mustQuery(t, loc)
	if !strings.HasPrefix(loc, env.idp.url()+"/logout?") || q.Get("x") != "1" || q.Get("post_logout_redirect_uri") != testBase+"/" ||
		q.Get("client_id") != "kigumi" || strings.Count(q.Get("id_token_hint"), ".") != 2 {
		t.Fatalf("end session redirect %q", loc)
	}
	if got := env.check("user:default/carol", h); got != nobody {
		t.Fatalf("sign-in survived logout: %s", got)
	}
	// Signing out again stays local.
	if to := env.logout("user:default/carol", h); to != "" {
		t.Fatalf("second logout: %q", to)
	}
	// A configured post-logout URL.
	env.s.applyConfig(fmt.Appendf(nil, `{"issuer":%q,"clientId":"kigumi","postLogoutRedirectURL":"https://kigumi.example/bye"}`, env.idp.url()))
	env.idp.secret = ""
	h = env.handle(nil)
	if loc := env.logout("user:default/carol", h); mustQuery(t, loc).Get("post_logout_redirect_uri") != "https://kigumi.example/bye" {
		t.Fatalf("post logout %q", loc)
	}
	for _, b := range []string{``, `{}`} {
		if rec := env.doBody("POST", "/_kigumi/cap/auth.v1/logout", b, nil); rec.Code != 400 {
			t.Errorf("body %q: %d", b, rec.Code)
		}
	}
}

func TestLogoutCallWithoutEndSession(t *testing.T) {
	env := newTestEnv(t, nil)
	h := env.handle(nil)
	if to := env.logout("user:default/carol", h); to != "" {
		t.Fatalf("logout: %q", to)
	}
	if got := env.check("user:default/carol", h); got != nobody {
		t.Fatalf("sign-in survived logout: %s", got)
	}
}

// logoutToken is a logout token from the fake provider: claims override
// the defaults, a nil value removing the claim.
func (e *testEnv) logoutToken(claims map[string]any, signWith *fakeKey) string {
	e.t.Helper()
	now := e.clock()
	c := map[string]any{
		"iss": e.idp.url(), "aud": "kigumi", "iat": now.Unix(), "exp": now.Add(2 * time.Minute).Unix(), "jti": randomToken(8),
		"sub":    "CiQwOGE4Njg0Yi1kYjg4",
		"events": map[string]any{backchannelEvent: map[string]any{}},
	}
	for k, v := range claims {
		if v == nil {
			delete(c, k)
		} else {
			c[k] = v
		}
	}
	e.idp.mu.Lock()
	key := e.idp.current
	e.idp.mu.Unlock()
	if signWith != nil {
		key = *signWith
	}
	return key.sign(e.t, map[string]any{"alg": key.alg, "kid": key.kid, "typ": "logout+jwt"}, c)
}

func (e *testEnv) backchannel(token string) *httptest.ResponseRecorder {
	e.t.Helper()
	return e.doBody("POST", "/oidc/backchannel-logout", url.Values{"logout_token": {token}}.Encode(), map[string]string{"Content-Type": "application/x-www-form-urlencoded"})
}

func TestBackchannelLogout(t *testing.T) {
	env := newTestEnv(t, nil)
	h1 := env.handle(map[string]any{"sid": "s1"})
	h2 := env.handle(map[string]any{"sid": "s2"})
	other := env.handle(map[string]any{"sub": "someone-else", "preferred_username": "dave"})

	// By sid: that sign-in only.
	tok := env.logoutToken(map[string]any{"sid": "s1"}, nil)
	if rec := env.backchannel(tok); rec.Code != 200 || rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("by sid: %d %s", rec.Code, rec.Body)
	}
	if got := env.core.ended(); len(got) != 1 || got[0] != h1 {
		t.Errorf("core told to end %v", got)
	}
	if env.check("user:default/carol", h1) != nobody || env.check("user:default/carol", h2) != carol {
		t.Error("wrong sign-ins ended by sid")
	}
	// The same token again is refused.
	if rec := env.backchannel(tok); rec.Code != 400 {
		t.Errorf("replay: %d", rec.Code)
	}
	// By sub alone: all that user's sign-ins, even when core cannot be told.
	env.core.down = true
	h3 := env.handle(nil)
	if rec := env.backchannel(env.logoutToken(nil, nil)); rec.Code != 200 {
		t.Fatalf("by sub: %d %s", rec.Code, rec.Body)
	}
	if env.check("user:default/carol", h2) != nobody || env.check("user:default/carol", h3) != nobody || env.check("user:default/dave", other) == nobody {
		t.Error("wrong sign-ins ended by sub")
	}
	// A token naming no sign-in is fine.
	if rec := env.backchannel(env.logoutToken(map[string]any{"sid": "unknown"}, nil)); rec.Code != 200 {
		t.Errorf("unknown sid: %d", rec.Code)
	}
	if rec := env.do("GET", "/oidc/backchannel-logout", nil); rec.Code != 405 {
		t.Errorf("GET: %d", rec.Code)
	}
}

func TestBackchannelLogoutRejected(t *testing.T) {
	stranger := newRSAKey(t, "k1")
	now := int64(1_700_000_000)
	for name, c := range map[string]struct {
		claims   map[string]any
		signWith *fakeKey
	}{
		"nonce":          {claims: map[string]any{"nonce": "n"}},
		"no events":      {claims: map[string]any{"events": nil}},
		"other event":    {claims: map[string]any{"events": map[string]any{"urn:other": map[string]any{}}}},
		"event not obj":  {claims: map[string]any{"events": map[string]any{backchannelEvent: "yes"}}},
		"no sub nor sid": {claims: map[string]any{"sub": nil}},
		"no jti":         {claims: map[string]any{"jti": nil}},
		"wrong aud":      {claims: map[string]any{"aud": "other"}},
		"wrong iss":      {claims: map[string]any{"iss": "https://evil.example"}},
		"no iat":         {claims: map[string]any{"iat": nil}},
		"expired":        {claims: map[string]any{"exp": now - 120}},
		"too old":        {claims: map[string]any{"exp": nil, "iat": now - 3600}},
		"bad signature":  {signWith: &stranger},
	} {
		t.Run(name, func(t *testing.T) {
			env := newTestEnv(t, nil)
			h := env.handle(nil)
			if rec := env.backchannel(env.logoutToken(c.claims, c.signWith)); rec.Code != 400 || !strings.Contains(rec.Body.String(), "invalid_request") {
				t.Fatalf("%d %s", rec.Code, rec.Body)
			}
			if env.check("user:default/carol", h) != carol {
				t.Error("a refused token ended the sign-in")
			}
		})
	}
	env := newTestEnv(t, nil)
	for _, body := range []string{"", "logout_token=", "logout_token=not.a.jwt"} {
		if rec := env.doBody("POST", "/oidc/backchannel-logout", body, map[string]string{"Content-Type": "application/x-www-form-urlencoded"}); rec.Code != 400 {
			t.Errorf("body %q: %d", body, rec.Code)
		}
	}
	// An ID token is not a logout token.
	env.handle(nil)
	if rec := env.backchannel(env.logoutToken(map[string]any{"events": nil, "nonce": "x"}, nil)); rec.Code != 400 {
		t.Errorf("ID token shaped: %d", rec.Code)
	}
}

func TestCustomMount(t *testing.T) {
	env := newTestEnv(t, nil)
	sso := map[string]string{"X-Forwarded-Prefix": "/sso"}
	rec := env.do("GET", "/sso/login?login=L1", sso)
	if q := mustQuery(t, rec.Header().Get("Location")); rec.Code != 302 || q.Get("redirect_uri") != testBase+"/sso/callback" {
		t.Fatalf("login: %d %v", rec.Code, rec.Header())
	}
	for _, c := range []struct {
		method, path string
		code         int
	}{{"GET", "/oidc/login", 404}, {"GET", "/sso/other", 404}, {"POST", "/sso/login", 405}, {"POST", "/sso/callback", 405},
		{"POST", "/sso/logout", 404}, {"GET", "/sso/backchannel-logout", 405}, {"HEAD", "/sso/login", 405}, {"HEAD", "/sso/callback", 405}} {
		if rec := env.do(c.method, c.path, sso); rec.Code != c.code {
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
	loc := env.startLogin("L1")
	code, state := env.idp.authorize(loc, nil, nil)
	env.do("GET", "/oidc/callback?code="+code+"&state="+url.QueryEscape(state), nil)
	h, _ := env.core.lastTicket()["externalId"].(string)
	env.logout("user:default/carol", h)
	logoutTok := env.logoutToken(map[string]any{"nonce": "x"}, nil)
	env.backchannel(logoutTok)
	env.idp.secret = "other" // the next exchange fails
	failed(t, env.signIn(nil, nil), 503, "did not accept")
	env.idp.secret = "s3cret-value"
	failed(t, env.signIn(map[string]any{"nonce": "x"}, nil), 401, "verified")

	mu.Lock()
	log := buf.String()
	mu.Unlock()
	for _, secret := range []string{"s3cret-value", code, state, h, logoutTok, mustQuery(t, loc).Get("nonce"), testToken} {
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

// lookup asks the plugin who sub is now.
func (e *testEnv) lookup(sub string) (int, string) {
	e.t.Helper()
	body, _ := json.Marshal(map[string]string{"sub": sub})
	rec := e.doBody("POST", "/_kigumi/cap/auth.v1/user", string(body), nil)
	return rec.Code, strings.TrimSpace(rec.Body.String())
}

func TestUserLookup(t *testing.T) {
	const unknown = `{"unknown":true}`
	t.Run("off", func(t *testing.T) {
		env := newTestEnv(t, nil)
		env.handle(nil)
		if code, body := env.lookup("user:default/carol"); code != 200 || body != unknown {
			t.Fatalf("%d %s", code, body)
		}
		if loc := env.startLogin("L2"); strings.Contains(mustQuery(t, loc).Get("scope"), "offline_access") {
			t.Errorf("asked for offline_access: %s", loc)
		}
	})
	t.Run("on", func(t *testing.T) {
		env := newTestEnv(t, map[string]any{"lookup": true})
		if loc := env.startLogin("L0"); mustQuery(t, loc).Get("scope") != "openid profile email offline_access" {
			t.Errorf("scope %q", mustQuery(t, loc).Get("scope"))
		}
		if code, body := env.lookup("user:default/carol"); code != 200 || body != unknown {
			t.Fatalf("before sign-in: %d %s", code, body)
		}
		env.handle(nil)
		if code, body := env.lookup("user:default/carol"); code != 200 || body != carol {
			t.Fatalf("%d %s", code, body)
		}
		// The rotated refresh token is kept, and a restart keeps grants.
		env.s = env.newServer()
		env.s.applyConfig([]byte(`{"issuer":"` + env.idp.url() + `","clientId":"kigumi","clientSecretFile":"` + env.secretFile() + `","lookup":true}`))
		env.idp.setRefreshClaim("name", "Carol New")
		if code, body := env.lookup("user:default/carol"); code != 200 || !strings.Contains(body, `"name":"Carol New"`) {
			t.Fatalf("after restart: %d %s", code, body)
		}
		var sealed []byte
		if err := env.s.db.Row(t.Context(), `SELECT sealed FROM grants WHERE person = 'carol'`, nil, &sealed); err != nil || len(sealed) == 0 || strings.Contains(string(sealed), "rt-") {
			t.Error("refresh token stored in the clear")
		}
		if code, body := env.lookup("user:default/dave"); code != 200 || body != unknown {
			t.Errorf("another user: %d %s", code, body)
		}
		if code, body := env.lookup("user:other/carol"); code != 200 || body != nobody {
			t.Errorf("not ours: %d %s", code, body)
		}
		env.idp.mu.Lock()
		env.idp.refreshDown = true
		env.idp.mu.Unlock()
		if code, _ := env.lookup("user:default/carol"); code != 503 {
			t.Errorf("provider down: %d", code)
		}
		env.idp.mu.Lock()
		env.idp.refreshDown = false
		env.idp.mu.Unlock()
		env.idp.revokeAll()
		if code, body := env.lookup("user:default/carol"); code != 200 || body != nobody {
			t.Fatalf("revoked: %d %s", code, body)
		}
		if code, body := env.lookup("user:default/carol"); code != 200 || body != unknown {
			t.Errorf("grant kept after invalid_grant: %d %s", code, body)
		}
	})
	t.Run("renamed at the provider", func(t *testing.T) {
		env := newTestEnv(t, map[string]any{"lookup": true})
		env.handle(nil)
		env.idp.setRefreshClaim("preferred_username", "carla")
		if code, body := env.lookup("user:default/carol"); code != 200 || body != nobody {
			t.Fatalf("%d %s", code, body)
		}
	})
	t.Run("refresh without id_token keeps what was known", func(t *testing.T) {
		env := newTestEnv(t, map[string]any{"lookup": true})
		env.handle(nil)
		env.idp.mu.Lock()
		env.idp.noIDOnRefresh = true
		env.idp.mu.Unlock()
		if code, body := env.lookup("user:default/carol"); code != 200 || body != carol {
			t.Fatalf("%d %s", code, body)
		}
	})
}

// A sign-in core starts with reauth=1 asks the provider to sign the user
// in again and hands core when they did, refusing an older sign-in.
func TestReauth(t *testing.T) {
	env := newTestEnv(t, nil)
	reauth := func(claims map[string]any) *httptest.ResponseRecorder {
		t.Helper()
		rec := env.do("GET", "/oidc/login?login=L1&reauth=1", nil)
		loc := rec.Header().Get("Location")
		if q := mustQuery(t, loc); q.Get("prompt") != "login" || q.Get("max_age") != "0" {
			t.Fatalf("reauth authorization request %v", q)
		}
		code, state := env.idp.authorize(loc, claims, nil)
		return env.do("GET", "/oidc/callback?code="+url.QueryEscape(code)+"&state="+url.QueryEscape(state), nil)
	}
	authTime := func() any { return env.core.lastTicket()["authTime"] }
	now := env.clock().UTC()

	// Core's hint goes to the provider as login_hint, only with reauth.
	if q := mustQuery(t, env.do("GET", "/oidc/login?login=L1&reauth=1&loginHint=alice", nil).Header().Get("Location")); q.Get("login_hint") != "alice" {
		t.Errorf("hinted reauth request %v", q)
	}
	if q := mustQuery(t, env.do("GET", "/oidc/login?login=L1&loginHint=alice", nil).Header().Get("Location")); q.Has("login_hint") {
		t.Errorf("plain request took the hint %v", q)
	}
	// An ordinary sign-in asks nothing more; core takes the sign-in itself.
	if q := mustQuery(t, env.startLogin("L1")); q.Has("prompt") || q.Has("max_age") {
		t.Errorf("ordinary authorization request %v", q)
	}
	if env.handle(nil); authTime() != nil {
		t.Errorf("authTime without auth_time: %v", authTime())
	}
	// auth_time is handed over when the provider gives it.
	earlier := now.Add(-time.Hour)
	if env.handle(map[string]any{"auth_time": earlier.Unix()}); authTime() != earlier.Format(time.RFC3339) {
		t.Errorf("authTime %v", authTime())
	}

	if rec := reauth(map[string]any{"auth_time": now.Unix()}); rec.Code != 303 || authTime() != now.Format(time.RFC3339) {
		t.Fatalf("reauth: %d %v %s", rec.Code, authTime(), rec.Body)
	}
	// Without auth_time, the provider is trusted to have asked.
	if rec := reauth(nil); rec.Code != 303 || authTime() != now.Format(time.RFC3339) {
		t.Fatalf("reauth without auth_time: %d %v %s", rec.Code, authTime(), rec.Body)
	}
	// A provider that answers with the sign-in already in force is refused.
	n := len(env.core.tickets)
	failed(t, reauth(map[string]any{"auth_time": earlier.Unix()}), 403, "did not ask you to sign in again")
	if len(env.core.tickets) != n {
		t.Error("a stale reauth reached core")
	}
}

// The provider's zoneinfo claim goes to kigumi as the person's zone when it
// is an IANA zone; an offset or junk is left out.
func TestZoneinfo(t *testing.T) {
	for claim, want := range map[string]any{"Asia/Tokyo": "Asia/Tokyo", "+09:00": nil, "Local": nil} {
		env := newTestEnv(t, nil)
		env.s.applyConfig(fmt.Appendf(nil, `{"issuer":%q,"clientId":"kigumi","clientSecretFile":%q}`, env.idp.url(), env.secretFile()))
		loc := env.startLogin("L1")
		code, state := env.idp.authorize(loc, map[string]any{"zoneinfo": claim}, nil)
		if rec := env.do("GET", "/oidc/callback?code="+url.QueryEscape(code)+"&state="+url.QueryEscape(state), nil); rec.Code != 303 {
			t.Fatalf("%s: callback %d %s", claim, rec.Code, rec.Body)
		}
		id, _ := env.core.lastTicket()["identity"].(map[string]any)
		if id["timezone"] != want {
			t.Errorf("%s: identity %v", claim, id)
		}
	}
}
