package openapi

import (
	"net/http"
	"strings"
	"testing"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/route"
)

func TestPaths(t *testing.T) {
	p := MustPaths([]byte(`
openapi: 3.1.0
paths:
  /things/{id}:
    parameters: []
    get: {}
    delete: {}
`))
	for in, want := range map[[2]string]string{
		{"GET", "/things/1"}:    "GET /things/{id}",
		{"DELETE", "/things/1"}: "DELETE /things/{id}",
		{"PUT", "/things/1"}:    "",
	} {
		if got := p.Name(in[0], in[1]); got != want {
			t.Errorf("%v: %q, want %q", in, got, want)
		}
	}
	if _, err := Paths([]byte("paths: [")); err == nil {
		t.Error("a broken document read")
	}
}

func TestCheck(t *testing.T) {
	doc := []byte("paths:\n  /things/{id}:\n    get: {}\n    delete: {}\n")
	api := MustPaths(doc)
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer t" {
			return
		}
		if r.Method == "GET" { // DELETE routed somewhere unnamed
			route.Page(w, r, "/things", api)
		}
	})
	got, err := Check(h, doc, "/api/things", http.Header{"Authorization": {"Bearer t"}})
	if err != nil || len(got) != 1 || !strings.Contains(got[0], "DELETE /api/things/things/x") {
		t.Errorf("%q %v", got, err)
	}
}
