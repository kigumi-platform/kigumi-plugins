package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"
)

var formHdr = map[string]string{"Content-Type": "application/x-www-form-urlencoded"}

// fakeCore answers POST /_kigumi/login/tickets for the server: login "gone"
// is unknown, "down" fails, "busy" is unavailable, any other gets a ticket. It records each body.
type fakeCore struct {
	mu     sync.Mutex
	bodies []map[string]any
	auth   []string
}

func (e *testEnv) fakeCore() *fakeCore {
	e.t.Helper()
	fc := &fakeCore{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		json.NewDecoder(r.Body).Decode(&body)
		fc.mu.Lock()
		fc.bodies = append(fc.bodies, body)
		fc.auth = append(fc.auth, r.Method+" "+r.URL.Path+" "+r.Header.Get("Authorization"))
		fc.mu.Unlock()
		switch body["login"] {
		case "gone":
			w.WriteHeader(http.StatusNotFound)
		case "down":
			w.WriteHeader(http.StatusInternalServerError)
		case "busy":
			w.WriteHeader(http.StatusServiceUnavailable)
			w.Write([]byte(`{"error":{"code":"catalog_unavailable","message":"try again shortly"}}`))
		default:
			w.WriteHeader(http.StatusCreated)
			json.NewEncoder(w).Encode(map[string]string{"redirect": "/_kigumi/login/complete?ticket=t-" + body["login"].(string)})
		}
	}))
	e.t.Cleanup(srv.Close)
	e.s.core = srv.URL
	return fc
}

func (fc *fakeCore) last() map[string]any {
	fc.mu.Lock()
	defer fc.mu.Unlock()
	if len(fc.bodies) == 0 {
		return nil
	}
	return fc.bodies[len(fc.bodies)-1]
}

func (e *testEnv) login(user, pass, login string, extra map[string]string) *httptest.ResponseRecorder {
	e.t.Helper()
	form := url.Values{"username": {user}, "password": {pass}}
	if login != "" {
		form.Set("login", login)
	}
	h := map[string]string{}
	for k, v := range formHdr {
		h[k] = v
	}
	for k, v := range extra {
		h[k] = v
	}
	return e.do("POST", "/auth/login", form.Encode(), h)
}

func TestLoginFormRenders(t *testing.T) {
	env := newTestEnv(t)
	rec := env.do("GET", "/auth/login?login=L1", "", map[string]string{"X-Forwarded-Prefix": "/auth"})
	body := rec.Body.String()
	if rec.Code != 200 || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/html") {
		t.Fatalf("%d %v", rec.Code, rec.Header())
	}
	for _, want := range []string{`action="/auth/login"`, `name="username"`, `name="password"`, `type="password"`, `name="login" value="L1"`, `<script type="module" blocking="render" src="/_kigumi/ui/shell.js"></script>`, `href="/_kigumi/ui/kit.css"`, `<form class="k-form k-signin"`, `<a data-k-logins hidden>`, "<kigumi-shell bare>", "</kigumi-shell>"} {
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

// The form is reached through core, which starts the sign-in; reached
// directly, it sends the browser to core first.
func TestLoginFormStartsAtCore(t *testing.T) {
	env := newTestEnv(t)
	for next, want := range map[string]string{
		"/catalog/x?a=1": "/_kigumi/login?provider=auth-basic&next=%2Fcatalog%2Fx%3Fa%3D1",
		"//evil.com":     "/_kigumi/login?provider=auth-basic&next=%2F",
		"":               "/_kigumi/login?provider=auth-basic&next=%2F",
	} {
		rec := env.do("GET", "/auth/login?next="+url.QueryEscape(next), "", nil)
		if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != want {
			t.Errorf("next %q: %d %s", next, rec.Code, rec.Header().Get("Location"))
		}
	}
	if r := env.login("alice", "wonderland1", "", nil); r.Code != http.StatusSeeOther || r.Header().Get("Location") != "/_kigumi/login?provider=auth-basic&next=%2F" {
		t.Errorf("post without login: %d %s", r.Code, r.Header().Get("Location"))
	}
}

// Run under another name (KIGUMI_PLUGIN_NAME), the plugin reports that name
// and starts sign-ins as that provider.
func TestConfiguredName(t *testing.T) {
	env := newTestEnv(t)
	env.s.name = "auth-staff"
	if body := env.do("GET", "/_kigumi/manifest", "", nil).Body.String(); !strings.Contains(body, `"name":"auth-staff"`) {
		t.Errorf("manifest: %s", body)
	}
	if rec := env.do("GET", "/auth/login", "", nil); rec.Header().Get("Location") != "/_kigumi/login?provider=auth-staff&next=%2F" {
		t.Errorf("login: %d %s", rec.Code, rec.Header().Get("Location"))
	}
}

func TestLoginFormUsesForwardedPrefixAndFallback(t *testing.T) {
	env := newTestEnv(t)
	rec := env.do("GET", "/sso/login?login=L1", "", map[string]string{"X-Forwarded-Prefix": "/sso"})
	if !strings.Contains(rec.Body.String(), `action="/sso/login"`) {
		t.Errorf("prefix ignored: %s", rec.Body.String())
	}
	rec = env.do("GET", "/auth/login?login=L1", "", nil)
	if !strings.Contains(rec.Body.String(), `action="/auth/login"`) {
		t.Errorf("fallback missing")
	}
	rec = env.do("GET", "/auth/login?login=L1", "", map[string]string{"X-Forwarded-Prefix": "//evil.com"})
	if !strings.Contains(rec.Body.String(), `action="/auth/login"`) {
		t.Errorf("unsafe prefix used: %s", rec.Body.String())
	}
}

func TestLoginFormEscapesInput(t *testing.T) {
	env := newTestEnv(t)
	rec := env.do("GET", "/auth/login?login="+url.QueryEscape(`"><script>alert(1)</script>`), "", nil)
	if strings.Contains(rec.Body.String(), "<script>alert") {
		t.Fatalf("unescaped: %s", rec.Body.String())
	}
	r := env.login(`"><script>x</script>`, "bad", "L1", nil)
	if strings.Contains(r.Body.String(), "<script>x") {
		t.Fatalf("unescaped username: %s", r.Body.String())
	}
}

func TestLoginSuccessHandsOverToCore(t *testing.T) {
	env := newTestEnv(t)
	fc := env.fakeCore()
	if err := env.s.applyConfig([]byte(`{"sessionTTL":"30m"}`)); err != nil {
		t.Fatal(err)
	}
	r := env.login("Alice", "wonderland1", "L1", nil)
	if r.Code != http.StatusSeeOther || r.Header().Get("Location") != "/_kigumi/login/complete?ticket=t-L1" {
		t.Fatalf("%d %v %s", r.Code, r.Header(), r.Body)
	}
	if len(r.Result().Cookies()) != 0 {
		t.Errorf("the plugin set cookies: %v", r.Result().Cookies())
	}
	b := fc.last()
	u, _ := env.s.store.lookup("alice")
	id, _ := b["identity"].(map[string]any)
	if b["login"] != "L1" || id["sub"] != "alice" || id["groups"].([]any)[0] != "dev" || b["externalId"] != fingerprint(env.s.key, u.PasswordHash) {
		t.Errorf("ticket request %v", b)
	}
	if na, err := time.Parse(time.RFC3339, b["notAfter"].(string)); err != nil || na.Sub(time.Now()) > 30*time.Minute || na.Sub(time.Now()) < 29*time.Minute {
		t.Errorf("notAfter %v %v", b["notAfter"], err)
	}
	if fc.auth[0] != "POST /_kigumi/login/tickets Bearer "+testToken {
		t.Errorf("called core with %s", fc.auth[0])
	}
}

func TestLoginCoreFailures(t *testing.T) {
	env := newTestEnv(t)
	env.fakeCore()
	// A sign-in core no longer has starts again.
	if r := env.login("alice", "wonderland1", "gone", nil); r.Code != http.StatusSeeOther || r.Header().Get("Location") != "/_kigumi/login?provider=auth-basic&next=%2F" {
		t.Errorf("gone: %d %s", r.Code, r.Header().Get("Location"))
	}
	r := env.login("alice", "wonderland1", "down", nil)
	if r.Code != http.StatusServiceUnavailable || !strings.Contains(r.Body.String(), "Sign-in is unavailable") || !strings.Contains(r.Body.String(), `name="login" value="down"`) {
		t.Errorf("core failing: %d %s", r.Code, r.Body)
	}
	// Core that cannot take sign-ins yet: unavailable, try again, no
	// redirect to a session.
	r = env.login("alice", "wonderland1", "busy", nil)
	if r.Code != http.StatusServiceUnavailable || r.Header().Get("Location") != "" || len(r.Result().Cookies()) != 0 ||
		!strings.Contains(r.Body.String(), "Try again shortly") || !strings.Contains(r.Body.String(), `name="login" value="busy"`) {
		t.Errorf("core busy: %d %v %s", r.Code, r.Header(), r.Body)
	}
	env.s.core = ""
	if r := env.login("alice", "wonderland1", "L1", nil); r.Code != http.StatusServiceUnavailable {
		t.Errorf("no core: %d", r.Code)
	}
}

func TestLoginFailure(t *testing.T) {
	env := newTestEnv(t)
	fc := env.fakeCore()
	for _, c := range []struct{ user, pass string }{{"alice", "wrong-password"}, {"nobody", "wonderland1"}, {"", ""}} {
		r := env.login(c.user, c.pass, "L1", nil)
		if r.Code != 401 || !strings.Contains(r.Body.String(), "invalid username or password") {
			t.Errorf("%+v: %d %q", c, r.Code, r.Body)
		}
		if !strings.Contains(r.Body.String(), `name="login" value="L1"`) {
			t.Errorf("login lost on failure")
		}
	}
	if fc.last() != nil {
		t.Error("a failed sign-in reached core")
	}
}

func TestLoginLockoutShowsSameError(t *testing.T) {
	env := newTestEnv(t)
	env.fakeCore()
	var failBody string
	for i := 0; i < 5; i++ {
		failBody = env.login("alice", "wrong-password", "L1", nil).Body.String()
	}
	r := env.login("alice", "wonderland1", "L1", nil)
	if r.Code != 401 || r.Body.String() != failBody {
		t.Fatalf("locked login: %d %q", r.Code, r.Body)
	}
	env.now = env.now.Add(time.Minute + time.Second)
	if r := env.login("alice", "wonderland1", "L1", nil); r.Code != 303 {
		t.Fatalf("after lock: %d", r.Code)
	}
}

func TestLoginRunsBcryptForUnknownUser(t *testing.T) {
	env := newTestEnv(t)
	if c, err := bcrypt.Cost(env.s.dummyHash); err != nil || c != bcryptCost {
		t.Fatalf("dummy hash cost %d, %v", c, err)
	}
	// An unknown user must hit the dummy hash: the comparison helper returns false and no user.
	if u, ok := env.s.checkPassword("nobody", "whatever1", ""); ok || u != nil {
		t.Fatal("unknown user authenticated")
	}
}

func TestUIUnderCustomMount(t *testing.T) {
	env := newTestEnv(t)
	env.fakeCore()
	sso := map[string]string{"X-Forwarded-Prefix": "/sso"}

	rec := env.do("GET", "/sso/login?login=L1", "", sso)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `action="/sso/login"`) {
		t.Fatalf("GET login: %d %s", rec.Code, rec.Body.String())
	}
	form := url.Values{"username": {"alice"}, "password": {"wonderland1"}, "login": {"L1"}}
	h := map[string]string{"Content-Type": "application/x-www-form-urlencoded", "X-Forwarded-Prefix": "/sso"}
	rec = env.do("POST", "/sso/login", form.Encode(), h)
	if rec.Code != 303 || rec.Header().Get("Location") != "/_kigumi/login/complete?ticket=t-L1" {
		t.Fatalf("POST login: %d %v", rec.Code, rec.Header())
	}

	// Paths outside the mount, and unknown paths under it, are not served;
	// signing out is core's.
	for _, c := range []struct{ method, path string }{{"GET", "/auth/login"}, {"GET", "/sso/other"}, {"GET", "/sso/loginx"}, {"POST", "/sso/logout"}} {
		if rec := env.do(c.method, c.path, "", sso); rec.Code != 404 {
			t.Errorf("%s %s: %d", c.method, c.path, rec.Code)
		}
	}
	if rec := env.do("PUT", "/sso/login", "", sso); rec.Code != 405 {
		t.Errorf("PUT login: %d", rec.Code)
	}
}

// A sign-in core starts to confirm it's the user (reauth) says so, keeps
// saying so after a wrong password, and asks for the password as ever.
func TestReauthForm(t *testing.T) {
	env := newTestEnv(t)
	env.fakeCore()
	body := env.do("GET", "/auth/login?login=L1&reauth=1", "", nil).Body.String()
	for _, want := range []string{"<h1>Confirm it's you</h1>", `name="reauth" value="1"`, `name="password"`} {
		if !strings.Contains(body, want) {
			t.Errorf("reauth form lacks %s: %s", want, body)
		}
	}
	// Core's hint fills the username in, and the password has the focus.
	hinted := env.do("GET", "/auth/login?login=L1&reauth=1&loginHint=alice", "", nil).Body.String()
	if !strings.Contains(hinted, `value="alice" autocomplete="username" required`) || !strings.Contains(hinted, `autocomplete="current-password" autofocus`) {
		t.Errorf("hinted reauth form: %s", hinted)
	}
	if body := env.do("GET", "/auth/login?login=L1&loginHint=alice", "", nil).Body.String(); strings.Contains(body, `value="alice"`) {
		t.Errorf("a plain sign-in took the hint: %s", body)
	}
	if body := env.do("GET", "/auth/login?login=L1", "", nil).Body.String(); strings.Contains(body, "reauth") {
		t.Errorf("ordinary form says reauth: %s", body)
	}
	form := url.Values{"username": {"alice"}, "password": {"wrong-password"}, "login": {"L1"}, "reauth": {"1"}}
	if r := env.do("POST", "/auth/login", form.Encode(), formHdr); r.Code != 401 || !strings.Contains(r.Body.String(), `name="reauth" value="1"`) {
		t.Errorf("reauth lost on failure: %d %s", r.Code, r.Body)
	}
}

// Password spraying, a few passwords across many users, locks the address
// it comes from, sign-in form and HTTP Basic alike, while other addresses
// and a correct password elsewhere go on working.
func TestAddressLockout(t *testing.T) {
	env := newTestEnv(t)
	env.fakeCore()
	from := func(ip string) map[string]string { return map[string]string{"X-Forwarded-For": ip} }
	for i := range defaultAddressFailures {
		if r := env.login(fmt.Sprintf("user%d", i), "Summer2026!", "L1", from("198.51.100.7")); r.Code != 401 {
			t.Fatalf("attempt %d: %d", i, r.Code)
		}
	}
	if r := env.login("alice", "wonderland1", "L1", from("198.51.100.7")); r.Code != 401 {
		t.Errorf("locked address signed in: %d", r.Code)
	}
	b, _ := json.Marshal(map[string]any{"headers": map[string][]string{"Authorization": {basic("alice", "wonderland1")}}, "client": map[string]string{"ip": "198.51.100.7"}})
	if rec := env.do("POST", "/_kigumi/cap/auth.v1/authenticate", string(b), nil); !strings.Contains(rec.Body.String(), `"identity":null`) {
		t.Errorf("locked address authenticated over HTTP Basic: %s", rec.Body)
	}
	if r := env.login("alice", "wonderland1", "L1", from("198.51.100.8")); r.Code != 303 {
		t.Errorf("another address: %d", r.Code)
	}
	env.now = env.now.Add(failWindow + time.Second)
	if r := env.login("alice", "wonderland1", "L1", from("198.51.100.7")); r.Code != 303 {
		t.Errorf("after the lock: %d", r.Code)
	}

	// An IPv6 sprayer cannot step around the limit within its /64.
	for i := range defaultAddressFailures {
		env.login(fmt.Sprintf("user%d", i), "Summer2026!", "L1", from(fmt.Sprintf("2001:db8::%x", i+1)))
	}
	if r := env.login("alice", "wonderland1", "L1", from("2001:db8::ffff")); r.Code != 401 {
		t.Errorf("locked /64 signed in: %d", r.Code)
	}

	// addressFailures 0 turns it off.
	if err := env.s.applyConfig([]byte(`{"addressFailures":0}`)); err != nil {
		t.Fatal(err)
	}
	for i := range defaultAddressFailures + 5 {
		env.login(fmt.Sprintf("user%d", i), "Summer2026!", "L1", from("203.0.113.9"))
	}
	if r := env.login("alice", "wonderland1", "L1", from("203.0.113.9")); r.Code != 303 {
		t.Errorf("without a limit: %d", r.Code)
	}
	if err := env.s.applyConfig([]byte(`{"addressFailures":-1}`)); err == nil {
		t.Error("negative addressFailures accepted")
	}
}
