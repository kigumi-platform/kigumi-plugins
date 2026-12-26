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
	wd.s.core = url
	list := func() *http.Request {
		r := httptest.NewRequest("GET", "/api"+defaultPrefix+"/deployments?ref=component:default/receipts", nil)
		r.Header.Set("X-Kigumi-Identity", "alice")
		return r
	}
	coretest.Outages(t, contracts, wd.s, faults, map[string]plugintest.Outage{
		"catalog.v1":     {Request: list},
		sourceCapability: {Request: list},
	})
}
