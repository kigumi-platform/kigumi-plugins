package route

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestNamed(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/things/{id}", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		Set(w, "GET /things/{id}") // routed by hand
	})
	h := Named(mux)
	for path, want := range map[string]string{"/api/things/42": "GET /api/things/{id}", "/hand/1": "GET /things/{id}"} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest("GET", path, nil))
		if got := rec.Header().Get(Header); got != want {
			t.Errorf("%s: %q, want %q", path, got, want)
		}
	}
}

func TestPaths(t *testing.T) {
	p := NewPaths(map[string][]string{
		"/things": {"get", "post"}, "/things/{id}": {"GET", "DELETE"},
		"/things/mine": {"GET"}, "/things/{id}/parts/{part}": {"PUT"},
	})
	for in, want := range map[string]string{
		"GET /things":           "GET /things",
		"POST /things/":         "POST /things",
		"GET /things/42":        "GET /things/{id}",
		"HEAD /things/42":       "GET /things/{id}",
		"DELETE /things/42":     "DELETE /things/{id}",
		"GET /things/mine":      "GET /things/mine",
		"PUT /things/1/parts/2": "PUT /things/{id}/parts/{part}",
		"PUT /things/42":        "",
		"GET /things//parts/2":  "",
		"GET /other":            "",
		"GET /things/1/2":       "",
	} {
		m, path, _ := strings.Cut(in, " ")
		if got := p.Name(m, path); got != want {
			t.Errorf("%s: %q, want %q", in, got, want)
		}
	}
	rec := httptest.NewRecorder()
	Set(rec, "GET /{page...}")
	SetFrom(rec, p, "GET", "/nope")
	if rec.Header().Get(Header) != "GET /{page...}" {
		t.Error("an unknown path replaced the name")
	}
	SetFrom(rec, p, "GET", "/things")
	if rec.Header().Get(Header) != "GET /things" {
		t.Error("not named")
	}
}

func TestHand(t *testing.T) {
	api := NewPaths(map[string][]string{"/things/{id}": {"GET"}})
	mux := http.NewServeMux()
	mux.HandleFunc("GET /_kigumi/health", func(http.ResponseWriter, *http.Request) {})
	mux.HandleFunc("/", func(http.ResponseWriter, *http.Request) {})
	h := Hand(mux, api, func(*http.Request) string { return "/things" })
	for in, want := range map[string]string{
		"GET /_kigumi/health":          "GET /_kigumi/health",
		"GET /api/things/things/42":    "GET /things/{id}",
		"GET /api/things/openapi.yml":  "GET /openapi.yml",
		"POST /api/things/things/42":   "", // not in the document
		"GET /things/":                 "GET /{page...}",
		"GET /things/team/x":           "GET /{page...}",
		"GET /things/assets/app.js":    "GET /assets/{file...}",
		"HEAD /things/-/assets/app.js": "HEAD /assets/{file...}",
		"BREW /things/":                "",
		"GET /elsewhere":               "",
	} {
		m, path, _ := strings.Cut(in, " ")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(m, path, nil))
		if got := rec.Header().Get(Header); got != want {
			t.Errorf("%s: %q, want %q", in, got, want)
		}
	}
}
