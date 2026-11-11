package main

import (
	"crypto/sha256"
	"encoding/base64"
	"regexp"
	"strings"
	"testing"
)

func TestLoginChooser(t *testing.T) {
	s := newTestServer(t)
	if rec := do(s, "PUT", "/_kigumi/config", `{"title":"Acme <Platform>"}`); rec.Code != 204 {
		t.Fatalf("config: %d %s", rec.Code, rec.Body)
	}
	rec := do(s, "GET", "/home/login?next=/catalog", "", "X-Forwarded-Prefix", "/home")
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
		`<kigumi-shell bare aria-busy="true">`, "</kigumi-shell>", "<title>Sign in · Acme &lt;Platform&gt;</title>",
		`id="logins"`, `role="status"`, `aria-live="polite"`, "<noscript>",
		"<script type=\"module\">" + loginJS + "</script>",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("chooser lacks %q", want)
		}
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

func TestLoginChooserMounts(t *testing.T) {
	s := newTestServer(t)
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
		if rec.Code != c.code || strings.Contains(rec.Body.String(), `<kigumi-shell bare aria-busy="true">`) != c.chooser {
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

// The chooser's script: next is a same-site path, guests choose, signed-in
// users and single-method setups are sent on, and nothing goes through
// innerHTML.
func TestLoginChooserScript(t *testing.T) {
	for _, want := range []string{
		pathCheck, `!/[\x00-\x1f\x7f]/.test(p)`,
		`isPath(params.get("next")) ? params.get("next") : "/"`,
		`"next=" + encodeURIComponent(next)`, `href.includes("?") ? "&" : "?"`,
		`fetch("/_kigumi/me"`, `credentials: "same-origin"`,
		`if (user && !user.guest)`, "location.replace(next)",
		"logins.length === 1", "location.replace(withNext(logins[0].href))",
		"isPath(l.href)", `typeof l.label === "string"`,
		"No sign-in methods are configured.", "Try again",
		"logins.filter((l) => l.anonymous)", `i === 0 ? "first" : ""`, `/^[a-z-]+$/.test(name ?? "")`,
	} {
		if !strings.Contains(loginJS, want) {
			t.Errorf("login.js lacks %q", want)
		}
	}
	if strings.Contains(loginJS, "innerHTML") || strings.Contains(loginJS, "{{") {
		t.Error("login.js uses innerHTML or template actions")
	}
	// Mirror the control-character rule in Go.
	ctl := regexp.MustCompile(`[\x00-\x1f\x7f]`)
	for p, bad := range map[string]bool{"/a\tb": true, "/a\nb": true, "/a\x7f": true, "/catalog?x=1": false} {
		if ctl.MatchString(p) != bad {
			t.Errorf("%q: control check %v", p, !bad)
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
