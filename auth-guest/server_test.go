package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/buildinfo"
	records "kigumi.sadman.xyz/kigumi-plugins/sdk/go/store"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/store/storetest"
)

const testToken = "tok-123"

type testEnv struct {
	t   *testing.T
	s   *server
	dir string
	now time.Time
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

// newTestEnv returns a server configured with cfg ("" leaves it unconfigured).
func newTestEnv(t *testing.T, cfg string) *testEnv {
	t.Helper()
	dir := t.TempDir()
	s := newServer(testToken, testDB(t, dir))
	env := &testEnv{t: t, s: s, dir: dir, now: time.Unix(1_700_000_000, 0)}
	s.signer.now = func() time.Time { return env.now }
	if cfg != "" {
		if err := s.applyConfig([]byte(cfg)); err != nil {
			t.Fatal(err)
		}
	}
	return env
}

func (e *testEnv) do(method, path, body string, hdr map[string]string) *httptest.ResponseRecorder {
	e.t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+testToken)
	for k, v := range hdr {
		if v == "" {
			req.Header.Del(k)
		} else {
			req.Header.Set(k, v)
		}
	}
	rec := httptest.NewRecorder()
	contracts.Handler(e.s).ServeHTTP(rec, req)
	return rec
}

// authenticate returns the raw answer for a request with these headers.
func (e *testEnv) authenticate(headers map[string][]string) (int, string) {
	e.t.Helper()
	b, _ := json.Marshal(map[string]any{"method": "GET", "path": "/catalog", "host": "x", "headers": headers})
	rec := e.do("POST", "/_kigumi/cap/auth.v1/authenticate", string(b), nil)
	return rec.Code, strings.TrimSpace(rec.Body.String())
}

func guestCookieOf(rec *httptest.ResponseRecorder) *http.Cookie {
	for _, c := range rec.Result().Cookies() {
		if c.Name == cookieName {
			return c
		}
	}
	return nil
}

const (
	answerGuest = `{"guest":true}`
	answerNone  = `{"identity":null}`
)

func TestTokenRequiredOnEveryPath(t *testing.T) {
	env := newTestEnv(t, `{}`)
	for _, p := range []struct{ method, path string }{
		{"GET", "/_kigumi/manifest"}, {"GET", "/_kigumi/health"}, {"PUT", "/_kigumi/config"},
		{"POST", "/_kigumi/cap/auth.v1/authenticate"}, {"GET", "/guest/login"}, {"POST", "/guest/logout"}, {"GET", "/"},
	} {
		for name, auth := range map[string]string{"missing": "", "wrong": "Bearer nope", "basic scheme": "Basic " + testToken, "prefix only": "Bearer tok-12"} {
			if rec := env.do(p.method, p.path, `{}`, map[string]string{"Authorization": auth}); rec.Code != http.StatusUnauthorized {
				t.Errorf("%s %s (%s token): got %d", p.method, p.path, name, rec.Code)
			}
		}
	}
}

func TestManifest(t *testing.T) {
	env := newTestEnv(t, "")
	var m map[string]any
	if err := json.Unmarshal(env.do("GET", "/_kigumi/manifest", "", nil).Body.Bytes(), &m); err != nil {
		t.Fatal(err)
	}
	for k, v := range map[string]any{"apiVersion": "kigumi/v1", "name": "auth-guest", "version": buildinfo.Version(), "mount": "/guest"} {
		if m[k] != v {
			t.Errorf("%s = %v", k, m[k])
		}
	}
	if p, _ := m["provides"].([]any); len(p) != 1 || p[0] != "auth.v1" {
		t.Errorf("provides %v", m["provides"])
	}
	if ui, _ := m["ui"].(map[string]any); ui["entry"] != "/login" || ui["logout"] != "/logout" || ui["nav"] != nil {
		t.Errorf("ui %v", m["ui"])
	}
	auth, _ := m["auth"].(map[string]any)
	cookies, _ := auth["cookies"].([]any)
	if auth["label"] != "Continue as guest" || auth["anonymous"] != true || len(cookies) != 1 || cookies[0] != "kigumi_guest" {
		t.Errorf("auth %v", m["auth"])
	}
	props, _ := m["configSchema"].(map[string]any)["properties"].(map[string]any)
	if len(props) != 5 || props["mode"].(map[string]any)["default"] != "optional" {
		t.Errorf("schema %v", props)
	}

	if err := env.s.applyConfig([]byte(`{"label":"Look around"}`)); err != nil {
		t.Fatal(err)
	}
	if err := env.s.applyConfig([]byte(`{"icon":"cloud"}`)); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(env.do("GET", "/_kigumi/manifest", "", nil).Body.String(), `"icon":"cloud"`) {
		t.Error("configured icon not in the manifest")
	}
	if err := env.s.applyConfig([]byte(`{"label":"Look around"}`)); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(env.do("GET", "/_kigumi/manifest", "", nil).Body.String(), `"label":"Look around"`) {
		t.Error("manifest label does not follow config")
	}
}

func TestConfig(t *testing.T) {
	env := newTestEnv(t, "")
	if rec := env.do("GET", "/_kigumi/health", "", nil); rec.Code != 503 {
		t.Fatalf("health before config: %d", rec.Code)
	}
	for _, bad := range []string{`{"mode":"always"}`, `{"label":""}`, `{"icon":"nope"}`, `{"label":"` + strings.Repeat("x", 65) + `"}`, `{"sessionTTL":"0s"}`, `{"sessionTTL":"x"}`,
		`{"secureCookie":"yes"}`, `{"guest":true}`, `null`, `[]`, ``, `{} {}`} {
		if rec := env.do("PUT", "/_kigumi/config", bad, nil); rec.Code != 400 {
			t.Errorf("config %q: %d", bad, rec.Code)
		}
	}
	if rec := env.do("PUT", "/_kigumi/config", `{"mode":"auto","label":"Browse","sessionTTL":"1h","secureCookie":true}`, nil); rec.Code != 204 {
		t.Fatalf("valid config: %d %s", rec.Code, rec.Body)
	}
	if c := env.s.config(); c.Mode != "auto" || c.Label != "Browse" || c.SessionTTL != time.Hour || !c.SecureCookie {
		t.Fatalf("config %+v", c)
	}
	if rec := env.do("GET", "/_kigumi/health", "", nil); rec.Code != 200 {
		t.Fatalf("health after config: %d", rec.Code)
	}
	if err := env.s.applyConfig([]byte(`{}`)); err != nil {
		t.Fatal(err)
	}
	if c := env.s.config(); c.Mode != "optional" || c.Label != "Continue as guest" || c.SessionTTL != 12*time.Hour || c.SecureCookie {
		t.Fatalf("defaults %+v", c)
	}
}

func TestNotConfigured(t *testing.T) {
	env := newTestEnv(t, "")
	if rec := env.do("POST", "/_kigumi/cap/auth.v1/authenticate", `{}`, nil); rec.Code != 503 {
		t.Errorf("authenticate: %d", rec.Code)
	}
	if rec := env.do("GET", "/guest/login", "", nil); rec.Code != 503 || guestCookieOf(rec) != nil {
		t.Errorf("login: %d", rec.Code)
	}
}

func TestAuthenticateBadBody(t *testing.T) {
	env := newTestEnv(t, `{}`)
	for _, b := range []string{``, `[]`, `"x"`, `null`, `{bad`} {
		if rec := env.do("POST", "/_kigumi/cap/auth.v1/authenticate", b, nil); rec.Code != 400 {
			t.Errorf("body %q: %d", b, rec.Code)
		}
	}
}

func TestOptionalMode(t *testing.T) {
	env := newTestEnv(t, `{}`)
	if code, body := env.authenticate(nil); code != 200 || body != answerNone {
		t.Fatalf("no cookie: %d %s", code, body)
	}
	rec := env.do("GET", "/guest/login?next="+url.QueryEscape("/catalog/x?a=1"), "", nil)
	if rec.Code != 303 || rec.Header().Get("Location") != "/catalog/x?a=1" || rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("login: %d %v", rec.Code, rec.Header())
	}
	c := guestCookieOf(rec)
	if c == nil || c.Value == "" || !c.HttpOnly || c.Path != "/" || c.SameSite != http.SameSiteLaxMode || c.Secure || c.MaxAge != 12*3600 {
		t.Fatalf("cookie %+v", c)
	}
	cookie := map[string][]string{"Cookie": {"other=1; " + cookieName + "=" + c.Value}}
	if code, body := env.authenticate(cookie); code != 200 || body != answerGuest {
		t.Fatalf("with cookie: %d %s", code, body)
	}
	// Tampered, foreign or junk cookies are nobody.
	for _, v := range []string{c.Value + "x", "x" + c.Value, "junk", "", strings.Replace(c.Value, ".", "..", 1)} {
		if _, body := env.authenticate(map[string][]string{"Cookie": {cookieName + "=" + v}}); body != answerNone {
			t.Errorf("cookie %q: %s", v, body)
		}
	}
	other := newTestEnv(t, `{}`)
	if _, body := other.authenticate(cookie); body != answerNone {
		t.Errorf("cookie signed with another key accepted: %s", body)
	}
	// Expiry, and a lowered sessionTTL ends cookies already issued.
	env.now = env.now.Add(2 * time.Hour)
	if _, body := env.authenticate(cookie); body != answerGuest {
		t.Fatalf("2h later: %s", body)
	}
	env.s.applyConfig([]byte(`{"sessionTTL":"1h"}`))
	if _, body := env.authenticate(cookie); body != answerNone {
		t.Fatalf("lowered TTL kept the cookie: %s", body)
	}
	env.s.applyConfig([]byte(`{}`))
	env.now = env.now.Add(10 * time.Hour)
	if _, body := env.authenticate(cookie); body != answerNone {
		t.Fatalf("expired cookie accepted: %s", body)
	}
}

func TestAutoMode(t *testing.T) {
	env := newTestEnv(t, `{"mode":"auto"}`)
	for name, h := range map[string]map[string][]string{
		"nothing": nil, "junk cookie": {"Cookie": {"kigumi_session=abc"}}, "empty authorization": {"Authorization": {}},
	} {
		if code, body := env.authenticate(h); code != 200 || body != answerGuest {
			t.Errorf("%s: %d %s", name, code, body)
		}
	}
	// Credentials nobody accepted stay unauthenticated, so core answers 401.
	for _, k := range []string{"Authorization", "authorization"} {
		if _, body := env.authenticate(map[string][]string{k: {"Basic YTpi"}}); body != answerNone {
			t.Errorf("%s: %s", k, body)
		}
	}
	// The chooser entry just goes on to next, without a cookie.
	rec := env.do("GET", "/guest/login?next=/catalog", "", nil)
	if rec.Code != 303 || rec.Header().Get("Location") != "/catalog" || guestCookieOf(rec) != nil {
		t.Fatalf("login: %d %v", rec.Code, rec.Header())
	}
}

func TestLoginNextGuard(t *testing.T) {
	env := newTestEnv(t, `{}`)
	for _, next := range []string{"", "//evil.com", `/\evil.com`, "https://evil.com", "javascript:alert(1)", "/x\ny", "/x\ty", "catalog"} {
		rec := env.do("GET", "/guest/login?next="+url.QueryEscape(next), "", nil)
		if rec.Code != 303 || rec.Header().Get("Location") != "/" {
			t.Errorf("next %q: %d %q", next, rec.Code, rec.Header().Get("Location"))
		}
	}
}

func TestSecureCookie(t *testing.T) {
	env := newTestEnv(t, `{"secureCookie":true,"sessionTTL":"30m"}`)
	c := guestCookieOf(env.do("GET", "/guest/login", "", nil))
	if c == nil || !c.Secure || c.MaxAge != 1800 {
		t.Fatalf("cookie %+v", c)
	}
	c = guestCookieOf(env.do("POST", "/guest/logout", "", nil))
	if c == nil || !c.Secure || c.MaxAge != -1 {
		t.Fatalf("logout cookie %+v", c)
	}
}

func TestLogout(t *testing.T) {
	env := newTestEnv(t, `{}`)
	rec := env.do("POST", "/guest/logout", "", nil)
	c := guestCookieOf(rec)
	if rec.Code != 303 || rec.Header().Get("Location") != "/" || c == nil || c.Value != "" || c.MaxAge != -1 || c.Path != "/" {
		t.Fatalf("%d %v %+v", rec.Code, rec.Header(), c)
	}
	if !strings.Contains(strings.Join(rec.Header().Values("Set-Cookie"), ";"), "Max-Age=0") {
		t.Fatalf("no Max-Age=0: %v", rec.Header().Values("Set-Cookie"))
	}
}

func TestUIRoutesAndMount(t *testing.T) {
	env := newTestEnv(t, `{}`)
	visit := map[string]string{"X-Forwarded-Prefix": "/visit"}
	if rec := env.do("GET", "/visit/login?next=/x", "", visit); rec.Code != 303 || guestCookieOf(rec) == nil {
		t.Errorf("custom mount login: %d", rec.Code)
	}
	if rec := env.do("HEAD", "/visit/login", "", visit); rec.Code != 303 {
		t.Errorf("HEAD login: %d", rec.Code)
	}
	for _, c := range []struct {
		method, path string
		hdr          map[string]string
		code         int
	}{
		{"GET", "/guest/login", visit, 404},
		{"GET", "/visit/other", visit, 404},
		{"GET", "/visit/loginx", visit, 404},
		{"POST", "/visit/login", visit, 405},
		{"GET", "/visit/logout", visit, 405},
		{"GET", "/guest/login", map[string]string{"X-Forwarded-Prefix": "//evil"}, 303},
	} {
		if rec := env.do(c.method, c.path, "", c.hdr); rec.Code != c.code {
			t.Errorf("%s %s: %d, want %d", c.method, c.path, rec.Code, c.code)
		}
	}
}

// Guest sessions outlast a restart, until sign-out ends them, which works
// while the plugin runs.
func TestSessionsKept(t *testing.T) {
	env := newTestEnv(t, `{}`)
	v, err := env.s.signer.sign(t.Context(), time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	cookie := map[string][]string{"Cookie": {cookieName + "=" + v}}
	env.s.db.Close()
	db := testDB(t, env.dir)
	env.s = newServer(testToken, db)
	env.s.signer.now = func() time.Time { return env.now }
	if err := env.s.applyConfig([]byte(`{}`)); err != nil {
		t.Fatal(err)
	}
	if _, body := env.authenticate(cookie); !strings.Contains(body, `"guest":true`) {
		t.Errorf("after a restart: %s", body)
	}
	var out, errb strings.Builder
	if code := realMain([]string{"sign-out", "--data-dir", env.dir}, func(string) string { return "" }, &out, &errb); code != 0 {
		t.Fatalf("sign-out: %d %s", code, errb.String())
	}
	if _, body := env.authenticate(cookie); strings.Contains(body, `"guest":true`) {
		t.Errorf("after sign-out: %s", body)
	}
	if a, b := newSigner(nil), newSigner(nil); func() bool {
		x, _ := a.key(t.Context())
		y, _ := b.key(t.Context())
		return len(x) != keyLen || string(x) == string(y)
	}() {
		t.Error("keys without a store are not random")
	}
}

// Replicas take each other's guest cookies, also when both make the key at
// once, and signing everyone out reaches both.
func TestReplicas(t *testing.T) {
	e := &storetest.Env{Opts: records.Options{URL: storetest.Schema(t), Migrations: migrations}}
	var envs []*testEnv
	for range 2 {
		env := newTestEnv(t, "")
		env.s = newServer(testToken, e.Open(t))
		if err := env.s.applyConfig([]byte(`{}`)); err != nil {
			t.Fatal(err)
		}
		envs = append(envs, env)
	}
	cookies := make([]*http.Cookie, 2)
	var wg sync.WaitGroup
	for i, env := range envs {
		wg.Go(func() { cookies[i] = guestCookieOf(env.do("GET", "/guest/login", "", nil)) })
	}
	wg.Wait()
	guests := func() (n int) {
		for _, env := range envs {
			for _, c := range cookies {
				if _, body := env.authenticate(map[string][]string{"Cookie": {c.Name + "=" + c.Value}}); strings.Contains(body, `"guest":true`) {
					n++
				}
			}
		}
		return n
	}
	if n := guests(); n != 4 {
		t.Errorf("%d of 4 cookies taken", n)
	}
	var out, errb strings.Builder
	if code := realMain([]string{"sign-out"}, func(k string) string { return map[string]string{"KIGUMI_DATABASE_URL": e.Opts.URL}[k] }, &out, &errb); code != 0 {
		t.Fatalf("sign-out: %d %s", code, errb.String())
	}
	if n := guests(); n != 0 {
		t.Errorf("%d cookies still taken after sign-out", n)
	}
}

// With the database away a guest's session can't be told from a forged
// one: core hears 503, not "nobody".
func TestStoreDown(t *testing.T) {
	db, err := records.Open(t.Context(), records.Options{URL: "postgres://127.0.0.1:1/none", Migrations: migrations})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	env := newTestEnv(t, "")
	env.s = newServer(testToken, db)
	if err := env.s.applyConfig([]byte(`{}`)); err != nil {
		t.Fatal(err)
	}
	if code, body := env.authenticate(map[string][]string{"Cookie": {cookieName + "=a.b"}}); code != 503 || !strings.Contains(body, "store_unavailable") {
		t.Errorf("%d %s", code, body)
	}
	if code, _ := env.authenticate(nil); code != 200 {
		t.Errorf("no cookie: %d", code)
	}
	if rec := env.do("GET", "/guest/login", "", nil); rec.Code != 503 {
		t.Errorf("sign in: %d", rec.Code)
	}
}

func TestHelpAndToken(t *testing.T) {
	var out, errb strings.Builder
	if code := realMain([]string{"-h"}, func(string) string { return "" }, &out, &errb); code != 0 || !strings.Contains(out.String(), "usage:") {
		t.Fatalf("help: %d %q", code, out.String())
	}
	if code := realMain([]string{"-listen", "127.0.0.1:0"}, func(string) string { return "" }, &out, &errb); code != 1 || !strings.Contains(errb.String(), "KIGUMI_TOKEN") {
		t.Fatalf("no token: %d %q", code, errb.String())
	}
	if code := realMain([]string{"extra"}, func(string) string { return "" }, &out, &errb); code != 2 {
		t.Fatalf("extra arg: %d", code)
	}
}
