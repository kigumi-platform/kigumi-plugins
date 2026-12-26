package main

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/coretest"
	"kigumi.sadman.xyz/kigumi/spec/plugintest"
)

// The API tab asks the catalog itself, in the browser.
func TestOutages(t *testing.T) {
	s := newServer(testToken)
	if rec := call(s, "PUT", "/_kigumi/config", "{}"); rec.Code != http.StatusNoContent {
		t.Fatalf("config: %d %s", rec.Code, rec.Body)
	}
	faults, _ := coretest.Break(t, contracts, "http://127.0.0.1:1")
	coretest.Outages(t, contracts, s, faults, map[string]plugintest.Outage{
		"catalog.v1": {Pages: true, Request: func() *http.Request {
			return httptest.NewRequest("GET", "/catalog-api-docs/assets/definition.js", nil)
		}},
	})
}
