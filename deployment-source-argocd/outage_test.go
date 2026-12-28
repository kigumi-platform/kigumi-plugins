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
	list := func() *http.Request {
		r := httptest.NewRequest("GET", "/_kigumi/cap/deployment-source.v1/deployments?entity=instance:default/receipts-prod", nil)
		r.Header.Set(identityHeader, "alice")
		return r
	}
	fresh := func() { wd.s.permissions().Reset() }
	coretest.Outages(t, contracts, wd.s, faults, map[string]plugintest.Outage{
		"catalog.v1":    {Request: list, Before: fresh},
		"permission.v1": {Request: list, Before: fresh},
	})
}
