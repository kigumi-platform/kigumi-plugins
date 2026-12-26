package main

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/coretest"
	"kigumi.sadman.xyz/kigumi/spec/plugintest"
)

func TestOutages(t *testing.T) {
	g := newRig(t, "")
	faults, url := coretest.Break(t, contracts, g.core.srv.URL)
	s, err := newServer(defaultPluginName, testToken, t.TempDir(), url)
	if err != nil {
		t.Fatal(err)
	}
	g.s = s
	if rec := g.do("PUT", "/_kigumi/config", `{"cacheTTL": "0s"}`, nil, nil); rec.Code != http.StatusNoContent {
		t.Fatalf("config: %d %s", rec.Code, rec.Body)
	}
	events := func() *http.Request {
		r := httptest.NewRequest("GET", "/api/calendar/events?"+jan, nil)
		r.Header.Set("X-Kigumi-Identity", g.identity(alice))
		return r
	}
	coretest.Outages(t, contracts, g.s, faults, map[string]plugintest.Outage{
		"catalog.v1":     {Request: events},
		sourceCapability: {Request: events},
	})
}
