package main

import (
	"encoding/json"
	"net/http/httptest"
	"regexp"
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
	for _, path := range []string{"/catalog-api-docs/assets/definition.js", "/_kigumi/cap/catalog-entity-ui.v1/extensions"} {
		for _, tok := range []string{"", "Bearer wrong"} {
			req := httptest.NewRequest("GET", path, nil)
			if tok != "" {
				req.Header.Set("Authorization", tok)
			}
			rec := httptest.NewRecorder()
			contracts.Handler(s).ServeHTTP(rec, req)
			if rec.Code != 401 {
				t.Errorf("%s token %q: %d", path, tok, rec.Code)
			}
		}
	}
}

func TestManifestConfigHealth(t *testing.T) {
	s := newServer(testToken)
	var m struct {
		Name, Mount                string
		Provides, Requires, Public []string
		UI                         any
	}
	if err := json.Unmarshal(call(s, "GET", "/_kigumi/manifest", "").Body.Bytes(), &m); err != nil {
		t.Fatal(err)
	}
	if m.Name != "catalog-api-docs" || m.Mount != "/catalog-api-docs" || m.UI != nil ||
		len(m.Provides) != 1 || m.Provides[0] != "catalog-entity-ui.v1" || len(m.Requires) != 1 || m.Requires[0] != "catalog.v1" ||
		len(m.Public) != 1 || m.Public[0] != "/assets/" {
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
		t.Fatalf("config: %d", rec.Code)
	}
	if rec := call(s, "GET", "/_kigumi/health", ""); rec.Code != 200 {
		t.Errorf("health: %d", rec.Code)
	}
}

func TestExtensions(t *testing.T) {
	s := newServer(testToken)
	rec := call(s, "GET", "/_kigumi/cap/catalog-entity-ui.v1/extensions", "")
	if rec.Code != 200 || rec.Header().Get("Content-Type") != "application/json" {
		t.Fatalf("%d %s", rec.Code, rec.Header().Get("Content-Type"))
	}
	var out struct {
		Items []struct {
			ID, Title, Placement, Module, Element string
			Match                                 struct{ Kinds, Types []string }
			Kit                                   bool
		}
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || len(out.Items) != 2 {
		t.Fatal(err, rec.Body)
	}
	if c := out.Items[0]; c.ID != "summary" || c.Placement != "card" || c.Element != "catalog-api-docs-summary" || !c.Kit {
		t.Errorf("%+v", c)
	}
	x := out.Items[1]
	if x.ID != "definition" || x.Placement != "tab" || x.Element != "catalog-api-docs-definition" || x.Kit ||
		!regexp.MustCompile(`^catalog-api-docs-`).MatchString(x.Element) ||
		strings.Join(x.Match.Kinds, ",") != "api" || strings.Join(x.Match.Types, ",") != "openapi" {
		t.Errorf("%+v", x)
	}
	if _, ok := assets[strings.TrimPrefix(x.Module, "/assets/")]; !ok {
		t.Errorf("module %s is not an asset", x.Module)
	}
	etag := rec.Header().Get("ETag")
	if etag == "" {
		t.Fatal("no ETag")
	}
	if rec := call(s, "GET", "/_kigumi/cap/catalog-entity-ui.v1/extensions", "", "If-None-Match", etag); rec.Code != 304 {
		t.Errorf("If-None-Match: %d", rec.Code)
	}
	if rec := call(s, "GET", "/_kigumi/cap/catalog-entity-ui.v1/other", ""); rec.Code != 404 {
		t.Errorf("unknown operation: %d", rec.Code)
	}
}

func TestAssets(t *testing.T) {
	s := newServer(testToken)
	for path, ctype := range map[string]string{
		"/catalog-api-docs/assets/definition.js":        "text/javascript",
		"/catalog-api-docs/assets/definition.css":       "text/css",
		"/catalog-api-docs/assets/scalar/standalone.js": "text/javascript",
		"/tools/api-defs/assets/definition.js":          "text/javascript", // under another mount
	} {
		hdr := []string{}
		if strings.HasPrefix(path, "/tools/") {
			hdr = []string{"X-Forwarded-Prefix", "/tools/api-defs"}
		}
		rec := call(s, "GET", path, "", hdr...)
		if rec.Code != 200 || !strings.HasPrefix(rec.Header().Get("Content-Type"), ctype) || rec.Header().Get("X-Content-Type-Options") != "nosniff" {
			t.Errorf("%s: %d %s", path, rec.Code, rec.Header().Get("Content-Type"))
			continue
		}
		if rec := call(s, "GET", path, "", append(hdr, "If-None-Match", rec.Header().Get("ETag"))...); rec.Code != 304 {
			t.Errorf("%s revalidated: %d", path, rec.Code)
		}
	}
	for _, path := range []string{"/catalog-api-docs/", "/catalog-api-docs/assets/nope.js", "/elsewhere/assets/definition.js"} {
		if rec := call(s, "GET", path, ""); rec.Code != 404 {
			t.Errorf("%s: %d", path, rec.Code)
		}
	}
	if rec := call(s, "POST", "/catalog-api-docs/assets/definition.js", ""); rec.Code != 405 {
		t.Errorf("POST: %d", rec.Code)
	}
}
