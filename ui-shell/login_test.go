package main

import (
	"crypto/sha256"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
)

const threeLogins = `{"user":null,"logins":[
	{"name":"basic","label":"Username and password","icon":"lock","href":"/_kigumi/login?provider=basic"},
	{"name":"oidc","label":"Sign in with <Dex>","icon":"BAD","href":"/oidc/login"},
	{"name":"guest","label":"Continue as guest","anonymous":true,"href":"/guest/login"},
	{"name":"evil","label":"Evil","href":"//evil.example.com/"},
	{"name":"nolabel","label":" ","href":"/x"}
],"login":"/home/login","logout":null,"profile":null,"menu":[]}`

// withCore points s at a fake core whose /_kigumi/me answers body with
// status; it counts the calls and fails a call carrying credentials.
func withCore(t *testing.T, s *server, status int, body string) *atomic.Int32 {
	t.Helper()
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.URL.Path != "/_kigumi/me" || r.Header.Get("Authorization") != "" || r.Header.Get("Cookie") != "" {
			t.Errorf("core asked %s with credentials %q %q", r.URL.Path, r.Header.Get("Authorization"), r.Header.Get("Cookie"))
		}
		w.WriteHeader(status)
		w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	s.core = srv.URL
	return &calls
}

func TestLoginChooser(t *testing.T) {
	s := newTestServer(t)
	withCore(t, s, 200, threeLogins)
	if rec := do(s, "PUT", "/_kigumi/config", `{"title":"Acme <Platform>"}`); rec.Code != 204 {
		t.Fatalf("config: %d %s", rec.Code, rec.Body)
	}
	rec := do(s, "GET", "/home/login?next=/catalog?x%3D1", "", "X-Forwarded-Prefix", "/home", "Cookie", "kigumi_session=secret")
	if rec.Code != 200 {
		t.Fatalf("login: %d %s", rec.Code, rec.Body)
	}
	h := rec.Header()
	if h.Get("Content-Type") != "text/html; charset=utf-8" || h.Get("Cache-Control") != "no-store" || h.Get("X-Frame-Options") != "DENY" {
		t.Errorf("headers %v", h)
	}
	body := rec.Body.String()
	for _, want := range []string{
		"<!doctype html>", `lang="en"`, `name="viewport"`,
		"/_kigumi/ui/kit.css", `<script type="module" blocking="render" src="/_kigumi/ui/shell.js"></script>`,
		"<kigumi-shell bare>", "</kigumi-shell>", "<title>Sign in · Acme &lt;Platform&gt;</title>",
		`id="logins"`, "<script type=\"module\">" + loginJS + "</script>",
		// Drawn here, in order: the first stands out, guests last after "or".
		`<a class="login first" href="/_kigumi/login?provider=basic&amp;next=%2Fcatalog%3Fx%3D1"><svg viewBox="0 0 24 24" aria-hidden="true"><use href="/_kigumi/ui/icons.svg#i-lock"></use></svg>Username and password</a>`,
		`<a class="login " href="/oidc/login?next=%2Fcatalog%3Fx%3D1">`, `#i-key"></use></svg>Sign in with &lt;Dex&gt;</a>`,
		`<li class="or">or</li>`,
		`<a class="login guest" href="/guest/login?next=%2Fcatalog%3Fx%3D1">`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("chooser lacks %q", want)
		}
	}
	if strings.Contains(body, "evil") || strings.Contains(body, `href="/x`) {
		t.Error("chooser lists an off-site or unlabelled login")
	}
	if strings.Index(body, "Username and password") > strings.Index(body, "Continue as guest") {
		t.Error("guest access is not last")
	}
	if strings.Contains(body, `id="apps"`) || strings.Contains(body, "<kigumi-shell>") {
		t.Error("chooser shows the home page or the full shell")
	}
	// The CSP allows exactly the inline script, by hash, and nothing inline else.
	sum := sha256.Sum256([]byte(loginJS))
	hash := "'sha256-" + base64.StdEncoding.EncodeToString(sum[:]) + "'"
	csp := h.Get("Content-Security-Policy")
	if !strings.Contains(csp, "script-src 'self' "+hash+";") || !strings.Contains(csp, "default-src 'none'") ||
		!strings.Contains(csp, "frame-ancestors 'none'") || !strings.Contains(csp, "connect-src 'self'") ||
		strings.Contains(csp, "'unsafe-eval'") || strings.Count(csp, "'unsafe-inline'") != 1 {
		t.Errorf("csp %q", csp)
	}
	// One inline script only (the hashed one): another would be blocked.
	if n := len(regexp.MustCompile(`<script type="module">`).FindAllString(body, -1)); n != 1 {
		t.Errorf("%d inline scripts", n)
	}
}

func TestLoginChooserNext(t *testing.T) {
	s := newTestServer(t)
	withCore(t, s, 200, threeLogins)
	for next, want := range map[string]string{
		"":                     "next=%2F",
		"//evil.example.com":   "next=%2F",
		"/\\evil":              "next=%2F",
		"https://evil.example": "next=%2F",
		"/a%09b":               "next=%2F",
		"/docs/":               "next=%2Fdocs%2F",
	} {
		rec := do(s, "GET", "/home/login?next="+next, "", "X-Forwarded-Prefix", "/home")
		if !strings.Contains(rec.Body.String(), `/oidc/login?`+want+`"`) {
			t.Errorf("next %q: want %s in %s", next, want, rec.Body)
		}
	}
}

func TestLoginChooserOne(t *testing.T) {
	s := newTestServer(t)
	withCore(t, s, 200, `{"logins":[{"name":"oidc","label":"SSO","href":"/oidc/login"}]}`)
	rec := do(s, "GET", "/home/login?next=/docs/", "", "X-Forwarded-Prefix", "/home")
	if rec.Code != http.StatusFound || rec.Header().Get("Location") != "/oidc/login?next=%2Fdocs%2F" {
		t.Errorf("one login: %d %q", rec.Code, rec.Header().Get("Location"))
	}
}

func TestLoginChooserProblems(t *testing.T) {
	for name, tt := range map[string]struct {
		status      int
		body        string
		noCore      bool
		code        int
		text, retry string
	}{
		"none":      {status: 200, body: `{"logins":[]}`, code: 200, text: "No sign-in methods are configured."},
		"core down": {status: 503, body: `{}`, code: 503, text: "Sign-in is unavailable right now.", retry: `<a href="/home/login?next=%2Fdocs%2F">Try again</a>`},
		"not JSON":  {status: 200, body: `<html>`, code: 503, text: "Sign-in is unavailable right now."},
		"no core":   {noCore: true, code: 503, text: "Sign-in is unavailable right now."},
	} {
		s := newTestServer(t)
		if !tt.noCore {
			withCore(t, s, tt.status, tt.body)
		}
		rec := do(s, "GET", "/home/login?next=/docs/", "", "X-Forwarded-Prefix", "/home")
		body := rec.Body.String()
		if rec.Code != tt.code || !strings.Contains(body, tt.text) || !strings.Contains(body, tt.retry) || strings.Contains(body, `id="logins"`) {
			t.Errorf("%s: %d %s", name, rec.Code, body)
		}
	}
}

func TestLoginChooserMounts(t *testing.T) {
	s := newTestServer(t)
	withCore(t, s, 200, threeLogins)
	for _, c := range []struct {
		path, prefix string
		code         int
		chooser      bool
	}{
		{"/home/login", "/home", 200, true},
		{"/iam/login", "/iam", 200, true},
		{"/home/login", "//evil", 200, true}, // falls back to /home
		{"/home/login", "", 200, true},
		{"/home/login/", "/home", 404, false},
		{"/home/loginx", "/home", 404, false},
		{"/login", "/home", 404, false},
		{"/home/login", "/iam", 404, false},
	} {
		rec := do(s, "GET", c.path, "", "X-Forwarded-Prefix", c.prefix)
		if rec.Code != c.code || strings.Contains(rec.Body.String(), "<kigumi-shell bare>") != c.chooser {
			t.Errorf("GET %s prefix %q: %d, want %d (chooser %v)", c.path, c.prefix, rec.Code, c.code, c.chooser)
		}
	}
	rec := do(s, "HEAD", "/iam/login", "", "X-Forwarded-Prefix", "/iam")
	if rec.Code != 200 || rec.Body.Len() != 0 || rec.Header().Get("Content-Security-Policy") == "" {
		t.Errorf("HEAD: %d body %d", rec.Code, rec.Body.Len())
	}
	if rec := do(s, "POST", "/home/login", "", "X-Forwarded-Prefix", "/home"); rec.Code != 404 || errCode(t, rec) != "not_found" {
		t.Errorf("POST: %d %s", rec.Code, rec.Body)
	}
	if rec := do(s, "GET", "/home/login", "", "Authorization", ""); rec.Code != 401 {
		t.Errorf("no token: %d", rec.Code)
	}
}

// The chooser's script only sends a signed-in user on, to a same-site
// next, and draws nothing.
func TestLoginChooserScript(t *testing.T) {
	for _, want := range []string{
		pathCheck, `!/[\x00-\x1f\x7f]/.test(p)`,
		`isPath(params.get("next")) ? params.get("next") : "/"`,
		`fetch("/_kigumi/me"`, `credentials: "same-origin"`,
		`if (user && !user.guest) location.replace(next)`,
	} {
		if !strings.Contains(loginJS, want) {
			t.Errorf("login.js lacks %q", want)
		}
	}
	if strings.Contains(loginJS, "innerHTML") || strings.Contains(loginJS, "createElement") || strings.Contains(loginJS, "{{") {
		t.Error("login.js draws the page or uses template actions")
	}
	for p, ok := range map[string]bool{"/": true, "/catalog?x=1": true, "//evil": false, "/\\evil": false, "/ x": false, "/a\tb": false, "/a\x7f": false, "x": false, "": false} {
		if isLocalPath(p) != ok {
			t.Errorf("isLocalPath(%q) = %v", p, !ok)
		}
	}
}

func TestShellSpeculationSkipsAuthMounts(t *testing.T) {
	js, _ := renderedFiles(t)
	spec := block(js, "#speculate(")
	for _, want := range []string{"me.logins.map((l) => l?.href)", "me?.logout].map(firstSegment)", "skip.push(me.login.split(/[?#]/)[0])"} {
		if !strings.Contains(spec, want) {
			t.Errorf("#speculate lacks %q", want)
		}
	}
	// The login page may live under the shell's own mount (/home/login): its
	// first segment must not be skipped.
	if strings.Contains(spec, "firstSegment(me?.login)") {
		t.Error("#speculate skips the whole mount of the login page")
	}
}
