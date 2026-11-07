package main

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"
)

var formHdr = map[string]string{"Content-Type": "application/x-www-form-urlencoded"}

func (e *testEnv) login(user, pass, next string, extra map[string]string) *httpResult {
	e.t.Helper()
	form := url.Values{"username": {user}, "password": {pass}}
	if next != "" {
		form.Set("next", next)
	}
	h := map[string]string{}
	for k, v := range formHdr {
		h[k] = v
	}
	for k, v := range extra {
		h[k] = v
	}
	rec := e.do("POST", "/auth/login", form.Encode(), h)
	return &httpResult{Code: rec.Code, Header: rec.Header(), Body: rec.Body.String(), Cookies: rec.Result().Cookies()}
}

type httpResult struct {
	Code    int
	Header  http.Header
	Body    string
	Cookies []*http.Cookie
}

func (r *httpResult) session() *http.Cookie {
	for _, c := range r.Cookies {
		if c.Name == "kigumi_session" {
			return c
		}
	}
	return nil
}

func TestLoginFormRenders(t *testing.T) {
	env := newTestEnv(t)
	rec := env.do("GET", "/auth/login?next=/catalog/x", "", map[string]string{"X-Forwarded-Prefix": "/auth"})
	body := rec.Body.String()
	if rec.Code != 200 || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/html") {
		t.Fatalf("%d %v", rec.Code, rec.Header())
	}
	for _, want := range []string{`action="/auth/login"`, `name="username"`, `name="password"`, `type="password"`, `name="next" value="/catalog/x"`, `<script type="module" blocking="render" src="/_kigumi/ui/shell.js"></script>`, `href="/_kigumi/ui/kit.css"`, `<form class="k-form k-signin"`, `<a data-k-logins hidden>`, "<kigumi-shell bare>", "</kigumi-shell>"} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %s in %s", want, body)
		}
	}
	if strings.Contains(body, "<style") {
		t.Error("inline CSS still present")
	}
	if strings.Contains(body, "invalid username or password") {
		t.Error("error shown on first render")
	}
}

func TestLoginFormUsesForwardedPrefixAndFallback(t *testing.T) {
	env := newTestEnv(t)
	rec := env.do("GET", "/sso/login", "", map[string]string{"X-Forwarded-Prefix": "/sso"})
	if !strings.Contains(rec.Body.String(), `action="/sso/login"`) {
		t.Errorf("prefix ignored: %s", rec.Body.String())
	}
	rec = env.do("GET", "/auth/login", "", nil)
	if !strings.Contains(rec.Body.String(), `action="/auth/login"`) {
		t.Errorf("fallback missing")
	}
	rec = env.do("GET", "/auth/login", "", map[string]string{"X-Forwarded-Prefix": "//evil.com"})
	if !strings.Contains(rec.Body.String(), `action="/auth/login"`) {
		t.Errorf("unsafe prefix used: %s", rec.Body.String())
	}
}

func TestLoginFormEscapesInput(t *testing.T) {
	env := newTestEnv(t)
	rec := env.do("GET", "/auth/login?next="+url.QueryEscape(`/x"><script>alert(1)</script>`), "", nil)
	if strings.Contains(rec.Body.String(), "<script>") {
		t.Fatalf("unescaped: %s", rec.Body.String())
	}
	r := env.login(`"><script>x</script>`, "bad", "", nil)
	if strings.Contains(r.Body, "<script>") {
		t.Fatalf("unescaped username: %s", r.Body)
	}
}

func TestLoginSuccess(t *testing.T) {
	env := newTestEnv(t)
	r := env.login("Alice", "wonderland1", "/catalog/services", nil)
	if r.Code != 303 || r.Header.Get("Location") != "/catalog/services" {
		t.Fatalf("%d %v", r.Code, r.Header)
	}
	c := r.session()
	if c == nil || !c.HttpOnly || c.Path != "/" || c.SameSite != http.SameSiteLaxMode || c.Secure || c.MaxAge != 12*3600 {
		t.Fatalf("cookie %+v", c)
	}
	if sp, ok := env.s.signer.verify(c.Value); !ok || sp.Sub != "alice" {
		t.Fatalf("cookie value invalid: %q %v", sp.Sub, ok)
	}
}

func TestLoginSecureCookieAndTTL(t *testing.T) {
	env := newTestEnv(t)
	if err := env.s.applyConfig([]byte(`{"sessionTTL":"30m","secureCookie":true}`)); err != nil {
		t.Fatal(err)
	}
	c := env.login("alice", "wonderland1", "", nil).session()
	if c == nil || !c.Secure || c.MaxAge != 1800 {
		t.Fatalf("%+v", c)
	}
}

func TestLoginNextOpenRedirectGuard(t *testing.T) {
	env := newTestEnv(t)
	for _, next := range []string{"//evil.com", "https://evil.com", `/\evil.com`, "evil.com", "", "javascript:alert(1)", "/\t/evil.com", "/\n/evil.com", "/ok\r\nSet-Cookie: x=y", "http://evil.com/"} {
		r := env.login("alice", "wonderland1", next, nil)
		if r.Code != 303 || r.Header.Get("Location") != "/" {
			t.Errorf("next %q -> %d %q", next, r.Code, r.Header.Get("Location"))
		}
	}
	for _, next := range []string{"/", "/catalog?x=1&y=2", "/a/b#frag"} {
		r := env.login("alice", "wonderland1", next, nil)
		if r.Header.Get("Location") != next {
			t.Errorf("next %q -> %q", next, r.Header.Get("Location"))
		}
	}
}

func TestLoginNextFromQueryIgnoredOnPost(t *testing.T) {
	env := newTestEnv(t)
	rec := env.do("POST", "/auth/login?next=//evil.com", url.Values{"username": {"alice"}, "password": {"wonderland1"}}.Encode(), formHdr)
	if rec.Header().Get("Location") != "/" {
		t.Fatalf("%q", rec.Header().Get("Location"))
	}
}

func TestLoginFailure(t *testing.T) {
	env := newTestEnv(t)
	for _, c := range []struct{ user, pass string }{{"alice", "wrong-password"}, {"nobody", "wonderland1"}, {"", ""}} {
		r := env.login(c.user, c.pass, "/catalog", nil)
		if r.Code != 401 || r.session() != nil || !strings.Contains(r.Body, "invalid username or password") {
			t.Errorf("%+v: %d %q", c, r.Code, r.Body)
		}
		if !strings.Contains(r.Body, `name="next" value="/catalog"`) {
			t.Errorf("next lost on failure")
		}
	}
}

func TestLoginLockoutShowsSameError(t *testing.T) {
	env := newTestEnv(t)
	var failBody string
	for i := 0; i < 5; i++ {
		failBody = env.login("alice", "wrong-password", "", nil).Body
	}
	r := env.login("alice", "wonderland1", "", nil)
	if r.Code != 401 || r.session() != nil || !strings.Contains(r.Body, "invalid username or password") || r.Body != failBody {
		t.Fatalf("locked login: %d %q", r.Code, r.Body)
	}
	env.now = env.now.Add(time.Minute + time.Second)
	if r := env.login("alice", "wonderland1", "", nil); r.Code != 303 {
		t.Fatalf("after lock: %d", r.Code)
	}
}

func TestLoginRunsBcryptForUnknownUser(t *testing.T) {
	env := newTestEnv(t)
	if c, err := bcrypt.Cost(env.s.dummyHash); err != nil || c != bcryptCost {
		t.Fatalf("dummy hash cost %d, %v", c, err)
	}
	// An unknown user must hit the dummy hash: the comparison helper returns false and no user.
	if u, ok := env.s.checkPassword("nobody", "whatever1"); ok || u != nil {
		t.Fatal("unknown user authenticated")
	}
}

func TestLogout(t *testing.T) {
	env := newTestEnv(t)
	rec := env.do("POST", "/auth/logout", "", nil)
	if rec.Code != 303 || rec.Header().Get("Location") != "/" {
		t.Fatalf("%d %v", rec.Code, rec.Header())
	}
	var c *http.Cookie
	for _, x := range rec.Result().Cookies() {
		if x.Name == "kigumi_session" {
			c = x
		}
	}
	if c == nil || c.Value != "" || c.MaxAge != -1 || c.Path != "/" || !c.HttpOnly {
		t.Fatalf("cookie %+v", c)
	}
	if !strings.Contains(strings.Join(rec.Header().Values("Set-Cookie"), ";"), "Max-Age=0") {
		t.Fatalf("no Max-Age=0: %v", rec.Header().Values("Set-Cookie"))
	}
	if rec := env.do("GET", "/auth/logout", "", nil); rec.Code == 303 {
		t.Error("logout works on GET")
	}
}

func TestUIUnderCustomMount(t *testing.T) {
	env := newTestEnv(t)
	sso := map[string]string{"X-Forwarded-Prefix": "/sso"}

	rec := env.do("GET", "/sso/login?next=/catalog/x", "", sso)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `action="/sso/login"`) {
		t.Fatalf("GET login: %d %s", rec.Code, rec.Body.String())
	}

	form := url.Values{"username": {"alice"}, "password": {"wonderland1"}, "next": {"/catalog/x"}}
	h := map[string]string{"Content-Type": "application/x-www-form-urlencoded", "X-Forwarded-Prefix": "/sso"}
	rec = env.do("POST", "/sso/login", form.Encode(), h)
	if rec.Code != 303 || rec.Header().Get("Location") != "/catalog/x" {
		t.Fatalf("POST login: %d %v", rec.Code, rec.Header())
	}
	var got bool
	for _, c := range rec.Result().Cookies() {
		got = got || (c.Name == "kigumi_session" && c.Value != "")
	}
	if !got {
		t.Fatal("no session cookie")
	}

	rec = env.do("POST", "/sso/logout", "", sso)
	if rec.Code != 303 || !strings.Contains(strings.Join(rec.Header().Values("Set-Cookie"), ";"), "Max-Age=0") {
		t.Fatalf("POST logout: %d %v", rec.Code, rec.Header())
	}

	// Paths outside the mount, and unknown or wrong-method paths under it, are not served.
	for _, c := range []struct{ method, path string }{{"GET", "/auth/login"}, {"GET", "/sso/other"}, {"GET", "/sso/loginx"}} {
		if rec := env.do(c.method, c.path, "", sso); rec.Code != 404 {
			t.Errorf("%s %s: %d", c.method, c.path, rec.Code)
		}
	}
	if rec := env.do("GET", "/sso/logout", "", sso); rec.Code != 405 {
		t.Errorf("GET logout: %d", rec.Code)
	}
}
