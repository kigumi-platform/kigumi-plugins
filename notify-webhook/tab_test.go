package main

import (
	"net/http/httptest"
	"strings"
	"testing"
)

// The catalog lists the plugin's tab with its ETag, and is answered 304
// while it still has it.
func TestExtensions(t *testing.T) {
	g := newRig(t)
	const path = "/_kigumi/cap/catalog-entity-ui.v1/extensions"
	rec := g.call("GET", path, "")
	etag := rec.Header().Get("ETag")
	if rec.Code != 200 || etag == "" || !strings.Contains(rec.Body.String(), `"`+tabDeliveries+`"`) {
		t.Fatalf("%d %q %s", rec.Code, etag, rec.Body)
	}
	req := httptest.NewRequest("GET", path, nil)
	req.Header.Set("Authorization", "Bearer "+testToken)
	req.Header.Set("If-None-Match", etag)
	rec = httptest.NewRecorder()
	contracts.Handler(g.s).ServeHTTP(rec, req)
	if rec.Code != 304 {
		t.Errorf("unchanged: %d", rec.Code)
	}
}
