package main

import (
	"strings"
	"testing"
)

func TestHomePage(t *testing.T) {
	s := newTestServer(t)
	if rec := do(s, "PUT", "/_kigumi/config", `{"title":"Acme <Platform>"}`); rec.Code != 204 {
		t.Fatalf("config: %d %s", rec.Code, rec.Body)
	}
	rec := do(s, "GET", "/", "", "X-Forwarded-Prefix", "/home")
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
		"/_kigumi/ui/kit.css", "/_kigumi/ui/shell.js", "<kigumi-shell>",
		`id="greeting"`, `id="apps"`, "No plugins available to you.",
		`"/home"`, "<title>Acme &lt;Platform&gt;</title>",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("home page lacks %q", want)
		}
	}
}

func TestHomePrefixFallback(t *testing.T) {
	s := newTestServer(t)
	for _, p := range []string{"//evil", "/a/../b", "", "https://evil", "/a b", "/./x"} {
		rec := do(s, "GET", "/", "", "X-Forwarded-Prefix", p)
		body := rec.Body.String()
		if rec.Code != 200 || !strings.Contains(body, `"/home"`) {
			t.Errorf("prefix %q: %d, no /home fallback", p, rec.Code)
		}
		if p != "" && strings.Contains(body, "evil") {
			t.Errorf("prefix %q leaked into page", p)
		}
	}
	rec := do(s, "GET", "/", "", "X-Forwarded-Prefix", "/portal/home/")
	if !strings.Contains(rec.Body.String(), `"/portal/home"`) {
		t.Errorf("clean nested prefix not used")
	}
}

func TestHomeNotFound(t *testing.T) {
	s := newTestServer(t)
	rec := do(s, "GET", "/x", "", "X-Forwarded-Prefix", "/home")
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
	rec := do(s, "GET", "/", "")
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
		`const CONFIG = {"title":"kigumi"};`, `"kigumi.theme"`, "/_kigumi/ui/icons.svg",
		"Navigation unavailable. The page still works; try reloading in a moment.",
	} {
		if !strings.Contains(js, want) {
			t.Errorf("shell.js lacks %q", want)
		}
	}
	if strings.Contains(js, "innerHTML") {
		t.Errorf("shell.js uses innerHTML")
	}
	// Every icon in the sprite is known to the shell, and vice versa.
	icons := string((*set)["icons.svg"].body)
	for _, name := range knownIcons {
		if !strings.Contains(icons, `id="i-`+name+`"`) {
			t.Errorf("sprite lacks i-%s", name)
		}
		if !strings.Contains(js, `"`+name+`"`) {
			t.Errorf("shell.js icon list lacks %q", name)
		}
	}
}

var knownIcons = []string{"home", "list", "shield", "users", "user", "settings", "box", "book", "code",
	"database", "git-branch", "rocket", "chart", "key", "lock", "search", "server", "cloud", "file", "layers"}
