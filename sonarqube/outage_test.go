package main

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/coretest"
	"kigumi.sadman.xyz/kigumi/spec/plugintest"
)

func TestOutages(t *testing.T) {
	wd := newWorld(t)
	faults, url := coretest.Break(t, contracts, wd.s.core)
	wd.s.connect(url)
	wd.quality(t, "component:default/checkout") // read once, so each answer is the same
	ask := func() *http.Request {
		r := httptest.NewRequest("GET", "/api/sonarqube/quality?entity=component:default/checkout", nil)
		r.Header.Set("X-Kigumi-Identity", "user:default/alice")
		return r
	}
	fresh := func() { wd.s.permissions().Reset() }
	coretest.Outages(t, contracts, wd.s, faults, map[string]plugintest.Outage{
		"catalog.v1":    {Request: ask, Before: fresh},
		"permission.v1": {Request: ask, Before: fresh},
	})
}
