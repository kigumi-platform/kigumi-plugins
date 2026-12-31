package main

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
)

const testToken = "tok"

func call(s *server, method, path, body string, hdr ...string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+testToken)
	for i := 0; i+1 < len(hdr); i += 2 {
		req.Header.Set(hdr[i], hdr[i+1])
	}
	rec := httptest.NewRecorder()
	contracts.Handler(s).ServeHTTP(rec, req)
	return rec
}

func TestTokenRequired(t *testing.T) {
	s := newServer(testToken)
	for _, tok := range []string{"", "Bearer wrong", testToken} {
		req := httptest.NewRequest("GET", "/api-docs/", nil)
		if tok != "" {
			req.Header.Set("Authorization", tok)
		}
		rec := httptest.NewRecorder()
		contracts.Handler(s).ServeHTTP(rec, req)
		if rec.Code != 401 {
			t.Errorf("token %q: %d", tok, rec.Code)
		}
	}
}

func TestManifestConfigHealth(t *testing.T) {
	s := newServer(testToken)
	var m struct {
		Name  string
		Mount string
		UI    struct {
			Entry string
			Nav   any
			Menu  []struct{ Label, Path, Section string }
		}
	}
	if err := json.Unmarshal(call(s, "GET", "/_kigumi/manifest", "").Body.Bytes(), &m); err != nil {
		t.Fatal(err)
	}
	if m.Name != "api-docs" || m.Mount != "/api-docs" || m.UI.Entry != "/" || m.UI.Nav != nil || len(m.UI.Menu) != 1 || m.UI.Menu[0].Section != "help" || m.UI.Menu[0].Path != "/" {
		t.Errorf("manifest = %+v", m)
	}
	if rec := call(s, "GET", "/_kigumi/health", ""); rec.Code != 503 {
		t.Errorf("health before config: %d", rec.Code)
	}
	for _, bad := range []string{"", "[]", `{"x":1}`, "{} {}"} {
		if rec := call(s, "PUT", "/_kigumi/config", bad); rec.Code != 400 {
			t.Errorf("config %q: %d", bad, rec.Code)
		}
	}
	if rec := call(s, "PUT", "/_kigumi/config", "{}"); rec.Code != 204 {
		t.Fatalf("config: %d %s", rec.Code, rec.Body)
	}
	if rec := call(s, "GET", "/_kigumi/health", ""); rec.Code != 200 {
		t.Errorf("health: %d", rec.Code)
	}
}

func TestPage(t *testing.T) {
	s := newServer(testToken)
	rec := call(s, "GET", "/docs/", "", "X-Forwarded-Prefix", "/docs")
	body := rec.Body.String()
	if rec.Code != 200 || !strings.Contains(body, `src="/docs/assets/scalar/standalone.js`) || !strings.Contains(body, "<kigumi-shell>") {
		t.Fatalf("page: %d %s", rec.Code, body)
	}
	csp := rec.Header().Get("Content-Security-Policy")
	for _, want := range []string{"default-src 'none'", "script-src 'self' 'inline-speculation-rules'", "connect-src 'self'"} {
		if !strings.Contains(csp, want) {
			t.Errorf("CSP %q lacks %q", csp, want)
		}
	}
	if strings.Contains(csp, "unsafe-eval") {
		t.Errorf("CSP allows eval: %q", csp)
	}
	if rec := call(s, "GET", "/docs", "", "X-Forwarded-Prefix", "/docs"); rec.Code != 301 || rec.Header().Get("Location") != "/docs/" {
		t.Errorf("no slash: %d %q", rec.Code, rec.Header().Get("Location"))
	}
	// A prefix that could leave the site falls back to the default mount.
	if rec := call(s, "GET", "/api-docs/", "", "X-Forwarded-Prefix", "//evil.example"); !strings.Contains(rec.Body.String(), `src="/api-docs/assets/`) {
		t.Errorf("bad prefix: %s", rec.Body)
	}
	if rec := call(s, "POST", "/api-docs/", ""); rec.Code != 405 {
		t.Errorf("POST: %d", rec.Code)
	}
	for _, p := range []string{"/api-docs/other", "/api-docs/assets/nope.js", "/api-docs/assets/index.html", "/elsewhere/"} {
		if rec := call(s, "GET", p, ""); rec.Code != 404 {
			t.Errorf("%s: %d", p, rec.Code)
		}
	}
}

func TestAssets(t *testing.T) {
	s := newServer(testToken)
	for path, ctype := range map[string]string{
		"/api-docs/assets/api-docs.js":          "text/javascript",
		"/api-docs/assets/api-docs.css":         "text/css",
		"/api-docs/assets/scalar/standalone.js": "text/javascript",
	} {
		rec := call(s, "GET", path, "")
		if rec.Code != 200 || !strings.HasPrefix(rec.Header().Get("Content-Type"), ctype) || rec.Body.Len() == 0 {
			t.Errorf("%s: %d %q", path, rec.Code, rec.Header().Get("Content-Type"))
			continue
		}
		etag := rec.Header().Get("ETag")
		if rec := call(s, "GET", path, "", "If-None-Match", etag); rec.Code != 304 || rec.Body.Len() != 0 {
			t.Errorf("%s revalidation: %d", path, rec.Code)
		}
	}
}
