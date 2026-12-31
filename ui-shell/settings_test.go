package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func TestSettingsPage(t *testing.T) {
	s := newTestServer(t)
	if rec := do(s, "PUT", "/_kigumi/config", `{"title":"Acme <Platform>"}`); rec.Code != 204 {
		t.Fatalf("config: %d %s", rec.Code, rec.Body)
	}
	rec := do(s, "GET", "/home/settings", "", "X-Forwarded-Prefix", "/home")
	if rec.Code != 200 || rec.Header().Get("Cache-Control") != "no-store" || rec.Header().Get("X-Frame-Options") != "DENY" {
		t.Fatalf("settings: %d %v", rec.Code, rec.Header())
	}
	body := rec.Body.String()
	for _, want := range []string{
		"<title>Settings · Acme &lt;Platform&gt;</title>", "<kigumi-shell>", "<h1>General</h1>",
		`shell.savePreferences({ theme:`, `shell.savePreferences({ timezone: zone })`, `name="theme" value="system"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("settings page lacks %q", want)
		}
	}
	if strings.Contains(body, "innerHTML") {
		t.Error("settings page uses innerHTML")
	}
	if rec := do(s, "GET", "/home/settings/x", "", "X-Forwarded-Prefix", "/home"); rec.Code != 404 {
		t.Errorf("below it: %d", rec.Code)
	}
}

// Settings' sections: General first, the plugins' account links, then
// signed-in devices; none for guests or without a Settings page. Admin and
// help links stay in the user menu. A page is in the section it is at or
// below, unless an admin or help link is closer.
func TestSettingsSections(t *testing.T) {
	n := node(t)
	b, err := os.ReadFile("web/shell.js")
	if err != nil {
		t.Fatal(err)
	}
	js := string(b)
	items := block(js, "function settingsItems(me)")
	section := block(js, "function settingsSection(me, pathname)")
	if items == "" || section == "" {
		t.Fatal("shell.js has no settingsItems or settingsSection")
	}
	// The section drawn current is the one the page is in; settingsSection
	// answers a copy, so it is matched by its link.
	if !strings.Contains(block(js, "  #renderSettings(me) {"), `"aria-current": i.href === current?.href ? "page" : null`) {
		t.Error("#renderSettings does not mark the page's section")
	}
	script := `const ICON_NAMES = new Set(["settings", "bell", "key", "shield"]);
const isPath = (p) => typeof p === "string" && /^\/(?![\/\\\x00-\x20])/.test(p);
function settingsItems(me) {` + items + `}
function settingsSection(me, pathname) {` + section + `}
const menu = [{ label: "Notifications", href: "/notifications/", section: "account", icon: "bell" },
  { label: "API tokens", href: "/tokens/", section: "account", icon: "key" },
  { label: "API tokens", href: "/tokens/all", section: "admin", icon: "key" },
  { label: "Status", href: "/home/status", section: "help" },
  { label: "Odd", href: "//evil.example/", section: "account" }];
const me = { user: { sub: "user:default/alice" }, settings: "/home/settings", sessions: "/home/sessions", menu };
const out = {
  full: settingsItems(me).map((i) => i.label + " " + i.href + " " + i.icon),
  guest: settingsItems({ ...me, user: { guest: true } }).length,
  old: settingsItems({ ...me, settings: undefined }).length,
  in: ["/notifications", "/notifications/silences/", "/tokens/cli", "/tokens/all", "/tokens/all/x", "/tokens-x", "/home/settings", "/home/status", "/catalog/"]
    .map((p) => p + " " + (settingsSection(me, p)?.label ?? "-")),
};
console.log(JSON.stringify(out));`
	p := filepath.Join(t.TempDir(), "s.mjs")
	if err := os.WriteFile(p, []byte(script), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command(n, p).CombinedOutput()
	if err != nil {
		t.Fatalf("node: %v\n%s", err, out)
	}
	want := `{"full":["General /home/settings settings","Notifications /notifications/ bell","API tokens /tokens/ key","Signed-in devices /home/sessions shield"],"guest":0,"old":0,` +
		`"in":["/notifications Notifications","/notifications/silences/ Notifications","/tokens/cli API tokens","/tokens/all -","/tokens/all/x -","/tokens-x -","/home/settings General","/home/status -","/catalog/ -"]}`
	if got := strings.TrimSpace(string(out)); got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
}

// The sidebar marks the item a page is in, and none for a page the user menu
// links that only shares its path's start with one.
func TestCurrentNavItem(t *testing.T) {
	n := node(t)
	b, err := os.ReadFile("web/shell.js")
	if err != nil {
		t.Fatal(err)
	}
	current := block(string(b), "function currentItem(items, pathname, me)")
	if current == "" {
		t.Fatal("shell.js has no currentItem")
	}
	script := `const isPath = (p) => typeof p === "string" && /^\/(?![\/\\\x00-\x20])/.test(p);
function currentItem(items, pathname, me) {` + current + `}
const items = ["/home/", "/catalog/", "/api-docs/"].map((path) => ({ path }));
const me = { menu: [{ href: "/home/events" }, { href: "/home/status" }, { href: "/api-docs/" }, { href: "//evil.example/" }] };
const at = (p, who) => currentItem(items, p, who)?.path ?? "-";
console.log([...["/home/", "/home/events", "/home/status/x", "/home/eventsx", "/catalog/a/b", "/api-docs/", "/tokens/"].map((p) => at(p, me)), at("/home/events", null)].join(" "));`
	out, err := exec.Command(n, "--input-type=module", "-e", script).CombinedOutput()
	if err != nil {
		t.Fatalf("node: %v\n%s", err, out)
	}
	if want := "/home/ - - /home/ /catalog/ /api-docs/ - /home/"; strings.TrimSpace(string(out)) != want {
		t.Errorf("got %s want %s", out, want)
	}
}

// The scripts in the shell's own pages parse.
func TestPageScriptsParse(t *testing.T) {
	n := node(t)
	pages, err := filepath.Glob("web/*.html")
	if err != nil || len(pages) == 0 {
		t.Fatalf("pages: %v %v", pages, err)
	}
	inline := regexp.MustCompile(`(?s)<script type="module">(.*?)</script>`)
	dir := t.TempDir()
	for _, page := range pages {
		b, err := os.ReadFile(page)
		if err != nil {
			t.Fatal(err)
		}
		for i, m := range inline.FindAllStringSubmatch(string(b), -1) {
			p := filepath.Join(dir, strings.TrimSuffix(filepath.Base(page), ".html")+string(rune('a'+i))+".mjs")
			// The script a page includes, checked with it.
			with := strings.Replace(m[1], `{{template "sessions-table"}}`, sessionsTableHTML, 1)
			src := regexp.MustCompile(`\{\{[^}]*\}\}`).ReplaceAllStringFunc(with, func(v string) string {
				if strings.HasPrefix(v, "{{- /*") {
					return ""
				}
				return "null"
			}) // template values
			if err := os.WriteFile(p, []byte(src), 0o600); err != nil {
				t.Fatal(err)
			}
			if out, err := exec.Command(n, "--check", p).CombinedOutput(); err != nil {
				t.Errorf("node --check %s script %d: %v\n%s", page, i, err, out)
			}
		}
	}
}

// Changing theme, chosen or the device's, turns colour transitions off for
// the moment, so buttons do not fade after the rest of the page.
func TestThemeChangeDoesNotFade(t *testing.T) {
	css, err := os.ReadFile("web/kit.css")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(css), ":root[data-k-theme-change] *,") {
		t.Error("kit.css does not turn transitions off while the theme changes")
	}
	b, err := os.ReadFile("web/shell.js")
	if err != nil {
		t.Fatal(err)
	}
	js := string(b)
	if !strings.Contains(block(js, "function applyTheme(theme)"), "stillColors(") {
		t.Error("applyTheme changes colours with transitions on")
	}
	if !strings.Contains(block(js, "#onScheme = () =>"), "stillColors(") {
		t.Error("following the device's theme fades")
	}
}
