package main

import (
	"os"
	"os/exec"
	"regexp"
	"strings"
	"testing"

	"kigumi.sadman.xyz/kigumi/spec"
)

func TestHomePage(t *testing.T) {
	s := newTestServer(t)
	if rec := do(s, "PUT", "/_kigumi/config", `{"title":"Acme <Platform>"}`); rec.Code != 204 {
		t.Fatalf("config: %d %s", rec.Code, rec.Body)
	}
	rec := do(s, "GET", "/home/", "", "X-Forwarded-Prefix", "/home")
	if rec.Code != 200 {
		t.Fatalf("home: %d %s", rec.Code, rec.Body)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "text/html; charset=utf-8" {
		t.Errorf("content-type %q", ct)
	}
	if cc := rec.Header().Get("Cache-Control"); cc != "no-store" {
		t.Errorf("cache-control %q", cc)
	}
	body := rec.Body.String()
	for _, want := range []string{
		"<!doctype html>", `lang="en"`, `name="viewport"`,
		"/_kigumi/ui/kit.css", `<script type="module" blocking="render" src="/_kigumi/ui/shell.js"></script>`, "<kigumi-shell>",
		`id="greeting"`, `id="apps"`, "No plugins are available to you.",
		`"/home"`, "<title>Acme &lt;Platform&gt;</title>", pathCheck,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("home page lacks %q", want)
		}
	}
}

func TestHomePrefixFallback(t *testing.T) {
	s := newTestServer(t)
	for _, p := range []string{"//evil", "/a/../b", "", "https://evil", "/a b", "/./x"} {
		rec := do(s, "GET", "/home/", "", "X-Forwarded-Prefix", p)
		body := rec.Body.String()
		if rec.Code != 200 || !strings.Contains(body, `"/home"`) {
			t.Errorf("prefix %q: %d, no /home fallback", p, rec.Code)
		}
		if p != "" && strings.Contains(body, "evil") {
			t.Errorf("prefix %q leaked into page", p)
		}
	}
	rec := do(s, "GET", "/portal/home/", "", "X-Forwarded-Prefix", "/portal/home/")
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"/portal/home"`) {
		t.Errorf("clean nested prefix not used: %d", rec.Code)
	}
}

// Core forwards the full request path; the plugin matches its own mount.
func TestHomeMountPaths(t *testing.T) {
	s := newTestServer(t)
	for _, c := range []struct {
		path, prefix string
		code         int
	}{
		{"/home/", "/home", 200},
		{"/home", "/home", 200},
		{"/iam/", "/iam", 200},
		{"/iam", "/iam", 200},
		{"/home/", "/iam", 404},
		{"/", "/home", 404},
		{"/home/x", "/home", 404},
		{"/homex", "/home", 404},
		{"/home/", "//evil", 200},
		{"/home/", "", 200},
	} {
		rec := do(s, "GET", c.path, "", "X-Forwarded-Prefix", c.prefix)
		if rec.Code != c.code || !strings.Contains(rec.Body.String(), "<kigumi-shell>") {
			t.Errorf("GET %s prefix %q: %d, want %d", c.path, c.prefix, rec.Code, c.code)
		}
		if got := strings.Contains(rec.Body.String(), `id="apps"`); got != (c.code == 200) {
			t.Errorf("GET %s prefix %q: home page shown = %v", c.path, c.prefix, got)
		}
	}
	rec := do(s, "HEAD", "/iam/", "", "X-Forwarded-Prefix", "/iam")
	if rec.Code != 200 || rec.Body.Len() != 0 {
		t.Errorf("HEAD home: %d body %d", rec.Code, rec.Body.Len())
	}
	if rec := do(s, "POST", "/home/", "", "X-Forwarded-Prefix", "/home"); rec.Code != 404 || errCode(t, rec) != "not_found" {
		t.Errorf("POST home: %d %s", rec.Code, rec.Body)
	}
}

func TestHomeNotFound(t *testing.T) {
	s := newTestServer(t)
	rec := do(s, "GET", "/home/x", "", "X-Forwarded-Prefix", "/home")
	body := rec.Body.String()
	if rec.Code != 404 || !strings.Contains(body, "<kigumi-shell>") || !strings.Contains(body, "Not found") {
		t.Errorf("not found page: %d %s", rec.Code, body)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "text/html; charset=utf-8" {
		t.Errorf("content-type %q", ct)
	}
	if strings.Contains(body, `id="apps"`) {
		t.Errorf("404 page shows the app grid")
	}
	// Plugin protocol paths keep their JSON errors.
	rec = do(s, "GET", "/_kigumi/nope", "")
	if rec.Code != 404 || errCode(t, rec) != "not_found" {
		t.Errorf("protocol 404: %d %s", rec.Code, rec.Body)
	}
}

func TestHomeBeforeConfig(t *testing.T) {
	s := newTestServer(t)
	rec := do(s, "GET", "/home/", "")
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "<title>kigumi</title>") {
		t.Errorf("home before config: %d %s", rec.Code, rec.Body)
	}
}

func TestShellJSSanity(t *testing.T) {
	set, err := render(defaultConfig())
	if err != nil {
		t.Fatal(err)
	}
	js := string((*set)["shell.js"].body)
	for _, want := range []string{
		`customElements.define("kigumi-shell"`, "/_kigumi/me", "/_kigumi/nav",
		`const CONFIG = {"favicon":"/_kigumi/ui/logo","guide":"https://kigumi.sadman.xyz/docs/using-kigumi/","logo":"/_kigumi/ui/logo","title":"kigumi"};`, `"kigumi.theme"`, "/_kigumi/ui/icons.svg",
		"Couldn't load the navigation. The page still works; try reloading in a moment.",
	} {
		if !strings.Contains(js, want) {
			t.Errorf("shell.js lacks %q", want)
		}
	}
	if strings.Contains(js, "innerHTML") {
		t.Errorf("shell.js uses innerHTML")
	}
	// The sprite holds knownIcons, which the shell lists, plus pageIcons.
	icons := string((*set)["icons.svg"].body)
	sprite := map[string]bool{}
	for _, m := range regexp.MustCompile(`id="i-([a-z-]+)"`).FindAllStringSubmatch(icons, -1) {
		sprite[m[1]] = true
	}
	listRE := regexp.MustCompile(`(?s)const ICON_NAMES = new Set\(\[(.*?)\]\)`)
	lm := listRE.FindStringSubmatch(js)
	if lm == nil {
		t.Fatal("shell.js has no ICON_NAMES set")
	}
	shellNames := map[string]bool{}
	for _, m := range regexp.MustCompile(`"([^"]+)"`).FindAllStringSubmatch(lm[1], -1) {
		shellNames[m[1]] = true
	}
	known := map[string]bool{}
	for _, name := range knownIcons {
		known[name] = true
		if !sprite[name] {
			t.Errorf("sprite lacks i-%s", name)
		}
		if !shellNames[name] {
			t.Errorf("shell.js icon list lacks %q", name)
		}
	}
	for _, name := range pageIcons {
		if !sprite[name] {
			t.Errorf("sprite lacks page icon i-%s", name)
		}
		if shellNames[name] {
			t.Errorf("shell.js lists page icon %q as a nav icon", name)
		}
		known[name] = true
	}
	for name := range sprite {
		if !known[name] {
			t.Errorf("sprite has unknown icon i-%s", name)
		}
	}
	for name := range shellNames {
		if !known[name] {
			t.Errorf("shell.js lists unknown icon %q", name)
		}
	}
}

// pathCheck is the same-site path test used for nav, login and logout paths:
// a leading "/" not followed by "/", "\\" or an ASCII control or space, which
// browsers would turn into a network-path reference ("//host").
const pathCheck = `/^\/(?![\/\\\x00-\x20])/`

func TestPathCheck(t *testing.T) {
	set, err := render(defaultConfig())
	if err != nil {
		t.Fatal(err)
	}
	js := string((*set)["shell.js"].body)
	if !strings.Contains(js, pathCheck) || !strings.Contains(homeHTML, pathCheck) {
		t.Errorf("shell.js or home.html lacks the path check %s", pathCheck)
	}
	if strings.Contains(js, `/^\/(?!\/)/`) || strings.Contains(homeHTML, `/^\/(?!\/)/`) {
		t.Errorf("the old, looser path check is still used")
	}
	// Mirror the JS regex in Go (RE2 has no lookahead) to pin its meaning.
	re := regexp.MustCompile(`^/([^/\\\x00-\x20]|$)`)
	for p, want := range map[string]bool{
		"/catalog": true, "/": true, "/auth/login": true,
		"//evil.com": false, "/\\evil.com": false, "/\t/evil.com": false, "/ x": false,
		"/\x00x": false, "javascript:alert(1)": false, "evil": false, "": false,
	} {
		if got := re.MatchString(p); got != want {
			t.Errorf("path %q: got %v, want %v", p, got, want)
		}
	}
	// login and logout go through the same check, and next joins with & when needed.
	for _, want := range []string{"isPath(info?.login)", "isPath(me.logout)", `login.includes("?") ? "&" : "?"`} {
		if !strings.Contains(js, want) {
			t.Errorf("shell.js lacks %q", want)
		}
	}
}

// knownIcons are the icons plugins may name, which the shell must draw.
var knownIcons = spec.Icons

// pageIcons are in the sprite for pages to use, as in
// <svg><use href="/_kigumi/ui/icons.svg#i-more"/></svg>, but are not nav
// icons. They are kept in groups, in the sprite and the docs too: what a
// button does, then how a thing stands, then what a thing is.
var pageIcons = []string{
	"more", "edit", "copy", "download", "external", "folder", // actions
	"x", "alert", "star", // states
	"braces", "terminal", "monitor", "globe", // things
}

func TestSessionsPage(t *testing.T) {
	s := newTestServer(t)
	if rec := do(s, "PUT", "/_kigumi/config", `{"title":"Acme <Platform>"}`); rec.Code != 204 {
		t.Fatalf("config: %d %s", rec.Code, rec.Body)
	}
	rec := do(s, "GET", "/home/sessions", "", "X-Forwarded-Prefix", "/home")
	if rec.Code != 200 || rec.Header().Get("Cache-Control") != "no-store" || rec.Header().Get("X-Frame-Options") != "DENY" {
		t.Fatalf("sessions: %d %v", rec.Code, rec.Header())
	}
	body := rec.Body.String()
	for _, want := range []string{
		"<title>Signed-in devices · Acme &lt;Platform&gt;</title>", "<kigumi-shell>", `"/_kigumi/sessions"`,
		`id="mine"`, `api("DELETE"`, "Sign out all other devices",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("sessions page lacks %q", want)
		}
	}
	if strings.Contains(body, "innerHTML") {
		t.Error("sessions page uses innerHTML")
	}
	for _, other := range []string{"kigumi-picker", "?user=", "Sign out everywhere"} {
		if strings.Contains(body, other) {
			t.Errorf("a person's own devices page has %q, for other people's", other)
		}
	}
	if rec := do(s, "GET", "/sso/sessions", "", "X-Forwarded-Prefix", "/sso"); rec.Code != 200 {
		t.Errorf("under another mount: %d", rec.Code)
	}
	if rec := do(s, "GET", "/home/sessions/x", "", "X-Forwarded-Prefix", "/home"); rec.Code != 404 {
		t.Errorf("below it: %d", rec.Code)
	}
	set, _ := render(defaultConfig())
	js := string((*set)["shell.js"].body)
	if !strings.Contains(js, `isPath(me.sessions) ? h("a", { href: me.sessions, class: "ic" }, icon("shield"), "Signed-in devices")`) {
		t.Error("the user menu does not link the sessions page for an older core")
	}
	if !strings.Contains(js, `...(isPath(me.sessions) ? [{ label: "Signed-in devices", href: me.sessions, icon: "shield" }] : [])`) {
		t.Error("Settings does not link the sessions page")
	}
}

// Other people's sessions are an admin page of their own.
func TestUserSessionsPage(t *testing.T) {
	s := newTestServer(t)
	rec := do(s, "GET", "/home/user-sessions", "", "X-Forwarded-Prefix", "/home")
	if rec.Code != 200 || rec.Header().Get("Cache-Control") != "no-store" || rec.Header().Get("X-Frame-Options") != "DENY" {
		t.Fatalf("user sessions: %d %v", rec.Code, rec.Header())
	}
	body := rec.Body.String()
	for _, want := range []string{"<title>User sessions · kigumi</title>", "<kigumi-shell admin>", `"/_kigumi/sessions"`, `api("GET", "?user="`,
		`api("DELETE", "?user="`, "r.body?.manage", "core.sessions.manage", "Sign out everywhere"} {
		if !strings.Contains(body, want) {
			t.Errorf("user sessions page lacks %q", want)
		}
	}
	if strings.Contains(body, "innerHTML") {
		t.Error("user sessions page uses innerHTML")
	}
	menu := s.manifest()["ui"].(map[string]any)["menu"].([]map[string]any)
	if menu[1]["path"] != "/user-sessions" || menu[1]["permission"] != "core.sessions.manage" || menu[1]["section"] != "admin" {
		t.Errorf("menu %v", menu)
	}
}

func TestEventsPage(t *testing.T) {
	s := newTestServer(t)
	rec := do(s, "GET", "/home/events", "", "X-Forwarded-Prefix", "/home")
	if rec.Code != 200 || rec.Header().Get("Cache-Control") != "no-store" || rec.Header().Get("X-Frame-Options") != "DENY" {
		t.Fatalf("events: %d %v", rec.Code, rec.Header())
	}
	body := rec.Body.String()
	for _, want := range []string{
		"<title>Events · kigumi</title>", "<kigumi-shell>", `"/_kigumi/event-types"`, `"/_kigumi/events/watchers"`,
		`new EventSource("/_kigumi/events?" + q)`, `all: "true"`, "core.events.watch",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("events page lacks %q", want)
		}
	}
	if strings.Contains(body, "innerHTML") {
		t.Error("events page uses innerHTML")
	}
	// The user menu links it for holders of core.events.watch.
	menu := s.manifest()["ui"].(map[string]any)["menu"].([]map[string]any)
	if len(menu) != 3 || menu[2]["path"] != "/events" || menu[2]["permission"] != "core.events.watch" || menu[2]["section"] != "admin" {
		t.Errorf("menu %v", menu)
	}
}

func TestStatusPage(t *testing.T) {
	s := newTestServer(t)
	rec := do(s, "GET", "/home/status", "", "X-Forwarded-Prefix", "/home")
	if rec.Code != 200 || rec.Header().Get("Cache-Control") != "no-store" || rec.Header().Get("X-Frame-Options") != "DENY" {
		t.Fatalf("status: %d %v", rec.Code, rec.Header())
	}
	body := rec.Body.String()
	// Restart is offered only as core says: to a caller who may
	// (restart), for a plugin core runs (managed), after a confirmation.
	for _, want := range []string{"<title>Status · kigumi</title>", "<kigumi-shell>", `fetch("/_kigumi/status"`, "core.status.read",
		`body?.restart === true`, `!p.managed`, `"/restart"`, `"?only=notReady"`, "shell.confirm(", `"Requested"`, `p.status === "starting" ? "starting"`} {
		if !strings.Contains(body, want) {
			t.Errorf("status page lacks %q", want)
		}
	}
	if strings.Contains(body, "innerHTML") {
		t.Error("status page uses innerHTML")
	}
	menu := s.manifest()["ui"].(map[string]any)["menu"].([]map[string]any)
	if menu[0]["path"] != "/status" || menu[0]["permission"] != "core.status.read" || menu[0]["section"] != "help" {
		t.Errorf("menu %v", menu)
	}
}

// What needs a person comes first on the Status page, and keeps its place
// until Refresh: a plugin that is down, then one that works but reports a
// problem. A condition of severity Info is no problem.
func TestStatusOrder(t *testing.T) {
	n := node(t)
	part := func(from, to string) string {
		_, rest, ok := strings.Cut(statusHTML, from)
		out, _, ok2 := strings.Cut(rest, to)
		if !ok || !ok2 {
			t.Fatalf("status.html has no %q before %q", from, to)
		}
		return from + out
	}
	script := `const badge = (text, tone) => text + "/" + tone;
` + part("const falseTones", "// Those that are met fold") + part("let order = null;", "// The counts above") + part("const kindOf =", "const picked") + `
const c = (severity) => [{ type: "X", status: "False", severity }, { type: "Y", status: "True" }];
const items = [
  { name: "a", status: "ready" }, { name: "b", status: "ready", conditions: c("Info") }, { name: "c", status: "ready", conditions: c("Warning") },
  { name: "d", status: "unhealthy" }, { name: "e", status: "ready", conditions: c() }];
const names = (list) => inOrder(list).map((p) => p.name).join("");
const out = [names(items)];
items[0].status = "stopped";
out.push(names([...items, { name: "new", status: "stopped" }]));
order = null;
out.push(names(items));
out.push(...items.slice(1).map((p) => String(attention(condsOf(p)))));
console.log(out.join(" "));`
	out, err := exec.Command(n, "--input-type=module", "-e", script).CombinedOutput()
	if err != nil {
		t.Fatalf("node: %v\n%s", err, out)
	}
	if want := "dceab dceabnew adceb null Needs attention/warning null Needs attention/danger"; strings.TrimSpace(string(out)) != want {
		t.Errorf("got %s want %s", out, want)
	}
}

// Someone whose User has no display name is shown by user name, not by a
// whole ref, which is under it in the menu.
func TestUserNameWithoutDisplayName(t *testing.T) {
	b, err := os.ReadFile("web/shell.js")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`String(u.name || sub.split("/").pop())`, `sub && sub !== name ?`} {
		if !strings.Contains(string(b), want) {
			t.Errorf("shell.js has no %s", want)
		}
	}
}
