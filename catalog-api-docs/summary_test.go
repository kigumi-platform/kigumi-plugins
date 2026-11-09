package main

import (
	"cmp"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

const petstore = `openapi: 3.1.0
info: {title: Pets, version: 2.0.0}
servers: [{url: https://a.example}, {url: https://b.example}]
paths:
  /pets:
    parameters: []
    get: {responses: {"200": {description: ok}}}
    post: {responses: {"201": {description: ok}}}
  /pets/{id}:
    delete: {responses: {"204": {description: ok}}}
`

func TestSummarize(t *testing.T) {
	s, err := summarize(petstore)
	if err != nil {
		t.Fatal(err)
	}
	if s.Title != "Pets" || s.Version != "2.0.0" || s.OpenAPI != "3.1.0" || s.Operations != 3 || strings.Join(s.Servers, ",") != "https://a.example,https://b.example" {
		t.Errorf("%+v", s)
	}
	if s, err := summarize(`{"swagger": "2.0", "info": {"title": "Old"}, "paths": {}}`); err != nil || s.OpenAPI != "Swagger 2.0" {
		t.Errorf("%+v %v", s, err)
	}
	for _, bad := range []string{"title: not openapi", "[1, 2", "openapi: 3.0.0\npaths: [1]"} {
		if _, err := summarize(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

// fakeCatalog answers catalog.v1 entity reads: with an entity, or, for an
// int, that status.
func fakeCatalog(t *testing.T, s *server, entities map[string]any) *[]http.Header {
	t.Helper()
	var (
		mu   sync.Mutex
		seen []http.Header
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, r.Header.Clone())
		mu.Unlock()
		e, ok := entities[strings.TrimPrefix(r.URL.Path, "/_kigumi/cap/catalog.v1/entities/")]
		if code, isCode := e.(int); !ok || isCode {
			w.WriteHeader(cmp.Or(code, 404))
			return
		}
		json.NewEncoder(w).Encode(e)
	}))
	t.Cleanup(srv.Close)
	s.core = srv.URL
	return &seen
}

func TestSummaryAPI(t *testing.T) {
	s := newServer(testToken)
	seen := fakeCatalog(t, s, map[string]any{
		"api/default/pets":  map[string]any{"kind": "API", "spec": map[string]any{"type": "openapi", "definition": petstore}},
		"api/default/empty": map[string]any{"kind": "API", "spec": map[string]any{"type": "openapi"}},
		"api/default/junk":  map[string]any{"kind": "API", "spec": map[string]any{"type": "openapi", "definition": "just text"}},
	})
	get := func(ref string, hdr ...string) *httptest.ResponseRecorder {
		return call(s, "GET", "/api/catalog-api-docs/summary?ref="+ref, "", append([]string{"X-Forwarded-Prefix", "/catalog-api-docs"}, hdr...)...)
	}
	user := []string{"X-Kigumi-Identity", "user-token"}

	rec := get("api:default/pets", user...)
	var sum summary
	if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &sum) != nil || sum.Operations != 3 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if h := (*seen)[0]; h.Get("X-Kigumi-Identity") != "user-token" || h.Get("Authorization") != "Bearer "+testToken {
		t.Errorf("catalog call headers %v", h)
	}
	for _, tt := range []struct {
		ref    string
		hdr    []string
		status int
	}{
		{"api:default/pets", nil, 401},
		{"pets", user, 400},
		{"api:default/../x", user, 400},
		{"api:default/missing", user, 404},
		{"api:default/empty", user, 422},
		{"api:default/junk", user, 422},
	} {
		if rec := get(tt.ref, tt.hdr...); rec.Code != tt.status {
			t.Errorf("%s: %d %s", tt.ref, rec.Code, rec.Body)
		}
	}
	if rec := call(s, "POST", "/api/catalog-api-docs/summary?ref=api:default/pets", "", user...); rec.Code != 405 {
		t.Errorf("POST: %d", rec.Code)
	}
}
