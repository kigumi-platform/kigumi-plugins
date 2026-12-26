package main

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/coretest"
	"kigumi.sadman.xyz/kigumi/spec/plugintest"
)

func TestOutages(t *testing.T) {
	g := newRig(t)
	faults, url := coretest.Break(t, contracts, g.core.URL)
	g.core.URL = url
	g.start()
	as := func(path string) func() *http.Request {
		return func() *http.Request {
			r := httptest.NewRequest("GET", path, nil)
			r.Header.Set("X-Kigumi-Identity", "alice")
			return r
		}
	}
	coretest.Outages(t, contracts, g.s, faults, map[string]plugintest.Outage{
		"catalog.v1":    {Request: as("/_kigumi/cap/scm.v1/repositories/default/drone-test-go/branches")},
		"permission.v1": {Request: as("/_kigumi/cap/scm.v1/events")},
	})
}
