package main

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
)

func rel(typ, target string) map[string]string {
	return map[string]string{"type": typ, "targetRef": target}
}

// apisServer is a server with the APIs tab on components and a catalog
// holding a component with APIs, one without, and the APIs.
func apisServer(t *testing.T) *server {
	s := newServer(testToken)
	if err := s.applyConfig([]byte(`{"entityTab": {"match": {"kinds": ["component"]}}}`)); err != nil {
		t.Fatal(err)
	}
	fakeCatalog(t, s, map[string]any{
		"component/default/pay": map[string]any{"kind": "Component", "spec": map[string]any{"type": "service"}, "relations": []any{
			rel("providesApi", "api:default/pets"),
			rel("dependsOn", "component:default/db"),
			rel("consumesApi", "api:default/b"),
			rel("providesApi", "api:default/gone"), // deleted since
			rel("consumesApi", "api:default/pets"),
			rel("hasPart", "component:default/part"),
		}},
		"component/default/lonely": map[string]any{"kind": "Component", "relations": []any{rel("dependsOn", "component:default/pay")}},
		"component/default/broken": map[string]any{"kind": "Component", "relations": []any{rel("providesApi", "api:default/fails")}},
		"api/default/pets":         map[string]any{"kind": "API", "metadata": map[string]any{"name": "pets", "title": "Pets"}, "spec": map[string]any{"type": "openapi", "definition": petstore}},
		"api/default/b":            map[string]any{"kind": "API", "metadata": map[string]any{"name": "b"}, "spec": map[string]any{"type": "grpc", "definition": "service B {}"}},
		"api/default/empty":        map[string]any{"kind": "API", "spec": map[string]any{"type": "openapi"}},
		"api/default/fails":        500,
	})
	return s
}

var user = []string{"X-Kigumi-Identity", "user-token"}

func TestPresence(t *testing.T) {
	s := apisServer(t)
	for _, tt := range []struct {
		entity string
		hdr    []string
		status int
		want   string
	}{
		{"api:default/pets", user, 200, `{"items":{"definition":{"present":true},"summary":{"present":true}}}`},
		{"api:default/empty", user, 200, `{"items":{"definition":{"present":false},"summary":{"present":false}}}`},
		{"api:default/b", user, 200, `{"items":{}}`}, // not OpenAPI
		{"component:default/pay", user, 200, `{"items":{"apis":{"present":true}}}`},
		{"component:default/lonely", user, 200, `{"items":{"apis":{"present":false}}}`},
		{"component:default/missing", user, 404, ""},
		{"api:default/fails", user, 502, ""},
		{"pay", user, 400, ""},
		{"component:default/pay", nil, 503, ""},
	} {
		rec := call(s, "GET", "/_kigumi/cap/catalog-entity-ui.v1/presence?entity="+tt.entity, "", tt.hdr...)
		if rec.Code != tt.status || tt.want != "" && strings.TrimSpace(rec.Body.String()) != tt.want {
			t.Errorf("%s: %d %s", tt.entity, rec.Code, rec.Body)
		}
	}
}

func get(s *server, path string, hdr ...string) *httptest.ResponseRecorder {
	return call(s, "GET", "/api/catalog-api-docs"+path, "", append([]string{"X-Forwarded-Prefix", "/catalog-api-docs"}, hdr...)...)
}

func TestAPIsAPI(t *testing.T) {
	s := apisServer(t)
	rec := get(s, "/apis?ref=component:default/pay", user...)
	var out struct{ Items []apiItem }
	if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &out) != nil {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	b, _ := json.Marshal(out.Items)
	if want := `[{"ref":"api:default/pets","title":"Pets","type":"openapi","relations":["providesApi","consumesApi"]},` +
		`{"ref":"api:default/b","title":"b","type":"grpc","relations":["consumesApi"]}]`; string(b) != want {
		t.Errorf("got  %s\nwant %s", b, want)
	}
	if rec := get(s, "/apis?ref=component:default/lonely", user...); rec.Code != 200 || strings.TrimSpace(rec.Body.String()) != `{"items":[]}` {
		t.Errorf("no APIs: %d %s", rec.Code, rec.Body)
	}
	for _, tt := range []struct {
		ref    string
		hdr    []string
		status int
	}{
		{"component:default/pay", nil, 401},
		{"pay", user, 400},
		{"component:default/missing", user, 404},
		{"api:default/pets", user, 404}, // no APIs tab
		{"component:default/broken", user, 502},
	} {
		if rec := get(s, "/apis?ref="+tt.ref, tt.hdr...); rec.Code != tt.status {
			t.Errorf("%s: %d %s", tt.ref, rec.Code, rec.Body)
		}
	}
	if rec := call(s, "POST", "/api/catalog-api-docs/apis?ref=component:default/pay", "", user...); rec.Code != 405 {
		t.Errorf("POST: %d", rec.Code)
	}
}

func TestDefinitionAPI(t *testing.T) {
	s := apisServer(t)
	var out struct{ Type, Definition string }
	rec := get(s, "/definition?ref=api:default/b", user...)
	if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &out) != nil || out.Type != "grpc" || out.Definition != "service B {}" {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	for _, tt := range []struct {
		ref    string
		hdr    []string
		status int
	}{
		{"api:default/pets", user, 200},
		{"api:default/pets", nil, 401},
		{"api", user, 400},
		{"component:default/pay", user, 404}, // not an API
		{"api:default/missing", user, 404},
		{"api:default/empty", user, 422},
		{"api:default/fails", user, 502},
	} {
		if rec := get(s, "/definition?ref="+tt.ref, tt.hdr...); rec.Code != tt.status {
			t.Errorf("%s: %d %s", tt.ref, rec.Code, rec.Body)
		}
	}
}
