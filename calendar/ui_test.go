package main

import (
	"encoding/json"
	"io/fs"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"testing"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/entitymatch"
	apispec "kigumi.sadman.xyz/kigumi/spec"
)

func TestPage(t *testing.T) {
	g := newRig(t, "")
	if rec := g.do("GET", "/calendar", "", nil, nil); rec.Code != http.StatusMovedPermanently || rec.Header().Get("Location") != "/calendar/" {
		t.Errorf("mount: %d %q", rec.Code, rec.Header().Get("Location"))
	}
	rec := g.do("GET", "/calendar/", "", nil, nil)
	h := rec.Header()
	if rec.Code != 200 || rec.Body.String() != string(page.body) || !strings.HasPrefix(h.Get("Content-Type"), "text/html") {
		t.Fatalf("page: %d %q", rec.Code, h.Get("Content-Type"))
	}
	for k, want := range map[string]string{"Content-Security-Policy": pageCSP, "X-Frame-Options": "DENY", "X-Content-Type-Options": "nosniff", "Cache-Control": "no-store", "Referrer-Policy": "same-origin"} {
		if h.Get(k) != want {
			t.Errorf("%s = %q, want %q", k, h.Get(k), want)
		}
	}
	// At another mount, the page is there and not at the default one.
	at := map[string]string{"X-Forwarded-Prefix": "/when/"}
	if rec := g.do("GET", "/when/", "", nil, at); rec.Code != 200 {
		t.Errorf("at /when: %d", rec.Code)
	}
	if rec := g.do("GET", "/when/assets/view.js", "", nil, at); rec.Code != 200 {
		t.Errorf("asset at /when: %d", rec.Code)
	}
	if rec := g.do("GET", "/calendar/", "", nil, at); rec.Code != 404 {
		t.Errorf("default mount at /when: %d", rec.Code)
	}
	for _, c := range []struct {
		method, path string
		code         int
	}{
		{"POST", "/calendar/", 405},
		{"GET", "/calendar/nope", 404},
		{"GET", "/calendar/assets/nope.js", 404},
		{"GET", "/calendar/assets/", 404},
		{"GET", "/calendar/calendar.html", 404},
		{"GET", "/elsewhere", 404},
		{"GET", "/", 404},
		{"GET", "/assets/view.js", 404},
	} {
		if rec := g.do(c.method, c.path, "", nil, nil); rec.Code != c.code {
			t.Errorf("%s %s: %d, want %d", c.method, c.path, rec.Code, c.code)
		}
	}
	if rec := g.do("POST", "/calendar/", "", nil, nil); rec.Header().Get("Allow") != "GET, HEAD" {
		t.Errorf("Allow = %q", rec.Header().Get("Allow"))
	}
}

func TestAssets(t *testing.T) {
	g := newRig(t, "")
	types := map[string]string{"view.js": "text/javascript", "page.js": "text/javascript", "tab.js": "text/javascript", "calendar.css": "text/css"}
	if len(assets) != len(types) {
		t.Errorf("assets %d, want %d", len(assets), len(types))
	}
	for name, ctype := range types {
		rec := g.do("GET", "/calendar/assets/"+name, "", nil, nil)
		h := rec.Header()
		if rec.Code != 200 || rec.Body.Len() == 0 || rec.Body.String() != string(assets[name].body) || !strings.HasPrefix(h.Get("Content-Type"), ctype) {
			t.Errorf("%s: %d %q", name, rec.Code, h.Get("Content-Type"))
		}
		if h.Get("ETag") != assets[name].etag || h.Get("Cache-Control") != "no-cache" || h.Get("X-Content-Type-Options") != "nosniff" {
			t.Errorf("%s headers: %v", name, h)
		}
		if rec := g.do("GET", "/calendar/assets/"+name, "", nil, map[string]string{"If-None-Match": assets[name].etag}); rec.Code != http.StatusNotModified || rec.Body.Len() != 0 {
			t.Errorf("%s again: %d", name, rec.Code)
		}
	}
}

// What the page and scripts load is served, and everything served is
// loaded.
func TestAssetsLinked(t *testing.T) {
	refs := map[string]bool{}
	for _, m := range regexp.MustCompile(`(?:src|href)="assets/([^"]+)"`).FindAllStringSubmatch(string(page.body), -1) {
		refs[m[1]] = true
	}
	for name, a := range assets {
		if !strings.HasSuffix(name, ".js") {
			continue
		}
		for _, m := range regexp.MustCompile(`from "\./([^"]+)"|new URL\("(\w[^"]*)", import\.meta\.url\)`).FindAllStringSubmatch(string(a.body), -1) {
			refs[m[1]+m[2]] = true
		}
	}
	refs["tab.js"] = true // the catalog loads it
	for r := range refs {
		if assets[r].body == nil {
			t.Errorf("%s is loaded but not served", r)
		}
	}
	for name := range assets {
		if !refs[name] {
			t.Errorf("%s is served but not loaded", name)
		}
	}
	// The page's files are only the page and assets.
	fs.WalkDir(webFS, "web", func(p string, d fs.DirEntry, err error) error {
		if !d.IsDir() && p != "web/calendar.html" && !strings.HasPrefix(p, "web/assets/") {
			t.Errorf("%s is never served", p)
		}
		return nil
	})
}

// The page draws each color the contract allows, and no others.
func TestColorsDrawn(t *testing.T) {
	m := regexp.MustCompile(`const COLORS = new Set\(\[([^\]]*)\]\)`).FindStringSubmatch(string(assets["view.js"].body))
	if m == nil {
		t.Fatal("no COLORS in view.js")
	}
	var js []string
	if err := json.Unmarshal([]byte("["+m[1]+"]"), &js); err != nil || !slices.Equal(js, colors) {
		t.Errorf("view.js COLORS %v, want %v", js, colors)
	}
	var css []string
	for _, c := range regexp.MustCompile(`\.c-([a-z]+) \{ --c:`).FindAllStringSubmatch(string(assets["calendar.css"].body), -1) {
		css = append(css, c[1])
	}
	if !slices.Equal(css, colors) {
		t.Errorf("calendar.css colors %v, want %v", css, colors)
	}
}

func TestExtensions(t *testing.T) {
	g := newRig(t, "")
	var ans struct {
		Items []struct {
			ID, Title, Placement, Module, Element string
			Match                                 entitymatch.Match
			Kit                                   bool
		}
	}
	rec := g.do("GET", "/_kigumi/cap/catalog-entity-ui.v1/extensions", "", nil, nil)
	if err := json.Unmarshal(rec.Body.Bytes(), &ans); err != nil || rec.Code != 200 || len(ans.Items) != 1 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	tab := ans.Items[0]
	if tab.ID != "calendar" || tab.Placement != "tab" || tab.Kit || !slices.Equal(tab.Match.Kinds, []string{"group", "schedule"}) {
		t.Errorf("tab %+v", tab)
	}
	// The module is served and public, and defines the element, named
	// after the plugin.
	name, _ := strings.CutPrefix(tab.Module, "/assets/")
	if assets[name].body == nil || !strings.Contains(string(assets[name].body), `const TAG = "`+tab.Element+`"`) || !strings.HasPrefix(tab.Element, defaultPluginName+"-") {
		t.Errorf("module %s, element %s", tab.Module, tab.Element)
	}
	public := g.s.manifest()["public"].([]string)
	if !slices.ContainsFunc(public, func(p string) bool { return strings.HasPrefix(tab.Module, p) }) {
		t.Errorf("module %s not under public %v", tab.Module, public)
	}
	etag := rec.Header().Get("ETag")
	if etag == "" || rec.Header().Get("Vary") != entitymatch.Header {
		t.Errorf("headers %v", rec.Header())
	}
	if rec := g.do("GET", "/_kigumi/cap/catalog-entity-ui.v1/extensions", "", nil, map[string]string{"If-None-Match": etag}); rec.Code != http.StatusNotModified {
		t.Errorf("again: %d", rec.Code)
	}

	// The admin's match, with not only for a catalog that applies it.
	g.do("PUT", "/_kigumi/config", `{"entityTab":{"match":{"kinds":["component"],"not":[{"types":["library"]}]}}}`, nil, nil)
	if rec := g.do("GET", "/_kigumi/cap/catalog-entity-ui.v1/extensions", "", nil, map[string]string{"If-None-Match": etag}); rec.Code != 200 || !strings.Contains(rec.Body.String(), `"items":[]`) {
		t.Errorf("not, unapplied: %d %s", rec.Code, rec.Body)
	}
	rec = g.do("GET", "/_kigumi/cap/catalog-entity-ui.v1/extensions", "", nil, map[string]string{entitymatch.Header: "not"})
	ans.Items = nil
	json.Unmarshal(rec.Body.Bytes(), &ans)
	if len(ans.Items) != 1 || !slices.Equal(ans.Items[0].Match.Kinds, []string{"component"}) || len(ans.Items[0].Match.Not) != 1 || rec.Header().Get("ETag") == etag {
		t.Errorf("not, applied: %s", rec.Body)
	}
}

func TestPresence(t *testing.T) {
	g := newRig(t, "")
	if rec := g.do("GET", "/_kigumi/cap/catalog-entity-ui.v1/presence?entity=group:default/platform", "", &alice, nil); rec.Code != 200 || strings.TrimSpace(rec.Body.String()) != `{"items":{}}` {
		t.Errorf("%d %s", rec.Code, rec.Body)
	}
	for _, bad := range []string{"", "platform", strings.Repeat("k", 210) + ":" + strings.Repeat("n", 60) + "/" + strings.Repeat("x", 250)} {
		if rec := g.do("GET", "/_kigumi/cap/catalog-entity-ui.v1/presence?entity="+bad, "", &alice, nil); rec.Code != 400 || !strings.Contains(rec.Body.String(), "bad_entity") {
			t.Errorf("%q: %d %s", bad, rec.Code, rec.Body)
		}
	}
}

func TestExtensionsStarting(t *testing.T) {
	g := newRig(t, "")
	s, err := newServer(defaultPluginName, testToken, t.TempDir(), g.core.srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	g.s = s
	if rec := g.do("GET", "/_kigumi/cap/catalog-entity-ui.v1/extensions", "", nil, nil); rec.Code != 200 || !strings.Contains(rec.Body.String(), `"items":[]`) {
		t.Errorf("%d %s", rec.Code, rec.Body)
	}
}

func TestManifestUI(t *testing.T) {
	g := newRig(t, "")
	ui := g.s.manifest()["ui"].(map[string]any)
	nav := ui["nav"].(map[string]any)
	if ui["entry"] != "/" || nav["label"] != "Calendar" || !slices.Contains(apispec.Icons, nav["icon"].(string)) {
		t.Errorf("ui %v", ui)
	}
}
