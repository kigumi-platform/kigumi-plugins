package main

import (
	"encoding/json"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/buildinfo"
)

const tok = "secret-token"

func newTestServer(t *testing.T) *server {
	t.Helper()
	return newServer("ui-shell", tok)
}

func do(s *server, method, path, body string, hdr ...string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+tok)
	for i := 0; i+1 < len(hdr); i += 2 {
		if hdr[i+1] == "" {
			req.Header.Del(hdr[i])
		} else {
			req.Header.Set(hdr[i], hdr[i+1])
		}
	}
	rec := httptest.NewRecorder()
	contracts.Handler(s).ServeHTTP(rec, req)
	return rec
}

func errCode(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	var v struct{ Error struct{ Code string } }
	if err := json.Unmarshal(rec.Body.Bytes(), &v); err != nil {
		t.Fatalf("not json: %q", rec.Body.String())
	}
	return v.Error.Code
}

func TestBeforeConfig(t *testing.T) {
	s := newTestServer(t)
	rec := do(s, "GET", "/_kigumi/health", "")
	if rec.Code != 503 || !strings.Contains(rec.Body.String(), "WaitingForConfig") {
		t.Errorf("health: %d %s", rec.Code, rec.Body)
	}
	rec = do(s, "GET", "/_kigumi/cap/ui.v1/kit.css", "")
	if rec.Code != 503 || errCode(t, rec) != "not_configured" {
		t.Errorf("asset: %d %s", rec.Code, rec.Body)
	}
}

func TestAssetsAfterConfig(t *testing.T) {
	s := newTestServer(t)
	if rec := do(s, "PUT", "/_kigumi/config", `{}`); rec.Code != 204 {
		t.Fatalf("config: %d %s", rec.Code, rec.Body)
	}
	if rec := do(s, "GET", "/_kigumi/health", ""); rec.Code != 200 || !strings.Contains(rec.Body.String(), `"ok"`) {
		t.Errorf("health: %d %s", rec.Code, rec.Body)
	}
	types := map[string]string{"kit.css": "text/css; charset=utf-8", "shell.js": "text/javascript; charset=utf-8", "icons.svg": "image/svg+xml",
		"inter.woff2": "font/woff2", "jetbrains-mono.woff2": "font/woff2"}
	etagRe := regexp.MustCompile(`^"[0-9a-f]{16}"$`)
	etags := map[string]string{}
	for name, ct := range types {
		p := "/_kigumi/cap/ui.v1/" + name
		rec := do(s, "GET", p, "")
		if rec.Code != 200 {
			t.Fatalf("%s: %d", name, rec.Code)
		}
		if got := rec.Header().Get("Content-Type"); got != ct {
			t.Errorf("%s type %q", name, got)
		}
		wantCache := "no-cache"
		if strings.HasSuffix(name, ".woff2") {
			wantCache = "public, max-age=604800"
		}
		if rec.Header().Get("Cache-Control") != wantCache {
			t.Errorf("%s cache-control %q", name, rec.Header().Get("Cache-Control"))
		}
		et := rec.Header().Get("ETag")
		if !etagRe.MatchString(et) {
			t.Errorf("%s etag %q", name, et)
		}
		etags[name] = et
		if rec.Body.Len() == 0 {
			t.Errorf("%s empty", name)
		}
		for _, inm := range []string{et, `"zzz", ` + et, "*"} {
			r := do(s, "GET", p, "", "If-None-Match", inm)
			if r.Code != 304 || r.Body.Len() != 0 {
				t.Errorf("%s inm %q: %d body %d", name, inm, r.Code, r.Body.Len())
			}
		}
		if r := do(s, "GET", p, "", "If-None-Match", `"other"`); r.Code != 200 {
			t.Errorf("%s non-matching inm: %d", name, r.Code)
		}
		h := do(s, "HEAD", p, "")
		if h.Code != 200 || h.Body.Len() != 0 || h.Header().Get("ETag") != et {
			t.Errorf("%s head: %d body %d etag %q", name, h.Code, h.Body.Len(), h.Header().Get("ETag"))
		}
	}
	rec := do(s, "GET", "/_kigumi/cap/ui.v1/nope.js", "")
	if rec.Code != 404 || errCode(t, rec) != "not_found" {
		t.Errorf("nope: %d %s", rec.Code, rec.Body)
	}
	if rec := do(s, "GET", "/_kigumi/cap/ui.v1/../x", ""); rec.Code == 200 {
		t.Errorf("traversal gave 200")
	}

	if rec := do(s, "PUT", "/_kigumi/config", `{"colors":{"primary":"#00ff00"},"title":"Acme"}`); rec.Code != 204 {
		t.Fatalf("config2: %d", rec.Code)
	}
	if et := do(s, "GET", "/_kigumi/cap/ui.v1/kit.css", "").Header().Get("ETag"); et == etags["kit.css"] {
		t.Error("kit.css etag unchanged after colors change")
	}
	if et := do(s, "GET", "/_kigumi/cap/ui.v1/shell.js", "").Header().Get("ETag"); et == etags["shell.js"] {
		t.Error("shell.js etag unchanged after title change")
	}
	if et := do(s, "GET", "/_kigumi/cap/ui.v1/icons.svg", "").Header().Get("ETag"); et != etags["icons.svg"] {
		t.Error("icons.svg etag changed")
	}
}

func TestConfigDefaultsAndValidation(t *testing.T) {
	s := newTestServer(t)
	if rec := do(s, "PUT", "/_kigumi/config", `{}`); rec.Code != 204 {
		t.Fatal(rec.Code)
	}
	body := do(s, "GET", "/_kigumi/cap/ui.v1/shell.js", "").Body.String()
	if !strings.Contains(body, `"title":"kigumi"}`) {
		t.Errorf("default title missing: %q", body)
	}
	if !strings.Contains(do(s, "GET", "/_kigumi/cap/ui.v1/kit.css", "").Body.String(), "--k-primary: #2457c5;") {
		t.Error("default primary missing")
	}
	bad := []string{
		`{"accent":"#2457c5"}`, `{"colors":{"primary":"red"}}`, `{"colors":{"primary":"#12345"}}`,
		`{"colors":{"secondary":"#12345g"}}`, `{"colors":{"header":"#1234"}}`, `{"colors":{"accent":"#123456"}}`,
		`{"colors":"#123456"}`, `{"title":""}`,
		`{"title":"` + strings.Repeat("a", 65) + `"}`, `{"nope":1}`, `not json`, `[]`, `null`, `{"title":5}`, `{} {}`,
		`{"header":["inbox"]}`, `{"header":["notifications/Inbox"]}`, `{"header":["a/b","a/b"]}`, `{"header":"a/b"}`,
		`{"header":[` + strings.Repeat(`"a/b",`, 16) + `"a/c"]}`,
	}
	for _, b := range bad {
		rec := do(s, "PUT", "/_kigumi/config", b)
		if rec.Code != 400 || errCode(t, rec) != "invalid_config" {
			t.Errorf("%s: %d %s", b, rec.Code, rec.Body)
		}
	}
	// an invalid config changes nothing
	if !strings.Contains(do(s, "GET", "/_kigumi/cap/ui.v1/shell.js", "").Body.String(), `"kigumi"`) {
		t.Error("state changed by bad config")
	}
	if rec := do(s, "PUT", "/_kigumi/config", `{"title":"`+strings.Repeat("a", 64)+`","colors":{"primary":"#AbCdEf"}}`); rec.Code != 204 {
		t.Errorf("valid boundary config: %d %s", rec.Code, rec.Body)
	}
}

func TestConfigHeader(t *testing.T) {
	s := newTestServer(t)
	if rec := do(s, "PUT", "/_kigumi/config", `{"header":["notifications/inbox","docs/help"]}`); rec.Code != 204 {
		t.Fatal(rec.Code, rec.Body)
	}
	if body := do(s, "GET", "/_kigumi/cap/ui.v1/shell.js", "").Body.String(); !strings.Contains(body, `"header":["notifications/inbox","docs/help"]`) {
		t.Error("header missing from the shell's config")
	}
	// An empty list hides every item, so it is kept; unset leaves them all.
	do(s, "PUT", "/_kigumi/config", `{"header":[]}`)
	if body := do(s, "GET", "/_kigumi/cap/ui.v1/shell.js", "").Body.String(); !strings.Contains(body, `"header":[]`) {
		t.Error("empty header dropped")
	}
	do(s, "PUT", "/_kigumi/config", `{}`)
	if body := do(s, "GET", "/_kigumi/cap/ui.v1/shell.js", "").Body.String(); !strings.Contains(body, `const CONFIG = {"favicon":"/_kigumi/ui/logo","guide":"https://kigumi.sadman.xyz/docs/using-kigumi/","logo":"/_kigumi/ui/logo","title":"kigumi"};`) {
		t.Error("unset header in the shell's config")
	}
}

func TestConfigGuide(t *testing.T) {
	s := newTestServer(t)
	shell := func() string { return do(s, "GET", "/_kigumi/cap/ui.v1/shell.js", "").Body.String() }
	for _, to := range []string{"https://docs.example.com/portal?a=b", "http://wiki.example.com", "/docs/kigumi/"} {
		if rec := do(s, "PUT", "/_kigumi/config", `{"guide":"`+to+`"}`); rec.Code != 204 {
			t.Errorf("%s: %d %s", to, rec.Code, rec.Body)
		}
		if !strings.Contains(shell(), `"guide":"`+to+`"`) {
			t.Errorf("%s is missing from the shell's config", to)
		}
	}
	for _, bad := range []string{"javascript:alert(1)", "//evil.example.com", "/\\\\evil.example.com", "docs", "https://", "https://a:b@example.com"} {
		if rec := do(s, "PUT", "/_kigumi/config", `{"guide":"`+bad+`"}`); rec.Code != 400 {
			t.Errorf("%s: %d", bad, rec.Code)
		}
	}
	do(s, "PUT", "/_kigumi/config", `{"guide":""}`)
	if strings.Contains(shell(), `"guide":"`) {
		t.Error("an empty guide still has a link")
	}
}

func TestUnauthorized(t *testing.T) {
	s := newTestServer(t)
	do(s, "PUT", "/_kigumi/config", `{}`)
	paths := []struct{ m, p string }{
		{"GET", "/_kigumi/manifest"}, {"GET", "/_kigumi/health"}, {"PUT", "/_kigumi/config"},
		{"GET", "/_kigumi/cap/ui.v1/kit.css"}, {"HEAD", "/_kigumi/cap/ui.v1/shell.js"}, {"GET", "/"},
	}
	for _, e := range paths {
		for _, auth := range []string{"", "Bearer wrong", "Basic " + tok, "Bearer "} {
			req := httptest.NewRequest(e.m, e.p, strings.NewReader("{}"))
			if auth != "" {
				req.Header.Set("Authorization", auth)
			}
			rec := httptest.NewRecorder()
			contracts.Handler(s).ServeHTTP(rec, req)
			if rec.Code != 401 {
				t.Errorf("%s %s auth %q: %d", e.m, e.p, auth, rec.Code)
			}
			if e.m != "HEAD" && errCode(t, rec) != "unauthorized" {
				t.Errorf("%s %s: wrong code", e.m, e.p)
			}
		}
	}
}

func TestManifest(t *testing.T) {
	s := newTestServer(t)
	rec := do(s, "GET", "/_kigumi/manifest", "")
	if rec.Code != 200 {
		t.Fatal(rec.Code)
	}
	var m map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &m); err != nil {
		t.Fatal(err)
	}
	if m["apiVersion"] != "kigumi/v1" || m["name"] != "ui-shell" || m["version"] != buildinfo.Version() || m["mount"] != "/home" ||
		m["description"] != "Page chrome, styles and home page for kigumi UIs" {
		t.Errorf("manifest: %v", m)
	}
	if p, _ := m["provides"].([]any); len(p) != 1 || p[0] != "ui.v1" {
		t.Errorf("provides: %v", m["provides"])
	}
	ui, _ := m["ui"].(map[string]any)
	nav, _ := ui["nav"].(map[string]any)
	if ui["entry"] != "/" || nav["label"] != "Home" || nav["icon"] != "home" || nav["order"] != float64(0) {
		t.Errorf("ui: %v", ui)
	}
	if rt, _ := m["runtime"].(map[string]any); rt["localFs"] != true {
		t.Errorf("runtime: %v", m["runtime"])
	}
	cs, _ := m["configSchema"].(map[string]any)
	if cs["type"] != "object" || cs["additionalProperties"] != false {
		t.Errorf("schema: %v", cs)
	}
	props, _ := cs["properties"].(map[string]any)
	title, _ := props["title"].(map[string]any)
	if title["type"] != "string" || title["minLength"] != float64(1) || title["maxLength"] != float64(64) || title["default"] != "kigumi" {
		t.Errorf("title: %v", title)
	}
	if _, ok := props["accent"]; ok {
		t.Error("schema still has accent")
	}
	cols, _ := props["colors"].(map[string]any)
	cprops, _ := cols["properties"].(map[string]any)
	if cols["additionalProperties"] != false || len(cprops) != 3 {
		t.Errorf("colors: %v", cols)
	}
	for _, k := range []string{"primary", "secondary", "header"} {
		if p, _ := cprops[k].(map[string]any); p["pattern"] != hexPattern {
			t.Errorf("colors.%s: %v", k, p)
		}
	}
}

func TestHomeStub(t *testing.T) {
	s := newTestServer(t)
	rec := do(s, "GET", "/home/", "")
	if rec.Code != 200 || !strings.Contains(rec.Header().Get("Content-Type"), "text/html") {
		t.Errorf("home: %d %q", rec.Code, rec.Header().Get("Content-Type"))
	}
}
