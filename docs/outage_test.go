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
	wd.diagrams = true
	wd.files["fs:handbook/receipts"]["README.md"] = "# Receipts\n\n```d2\na -> b\n```\n"
	faults, url := coretest.Break(t, contracts, wd.s.core)
	wd.s.core = url
	page := func(path string) func() *http.Request {
		return func() *http.Request {
			r := httptest.NewRequest("GET", path, nil)
			r.Header.Set("X-Kigumi-Identity", "user-token")
			r.Header.Set("X-Forwarded-Prefix", "/docs")
			return r
		}
	}
	forget := func() {
		wd.s.provs.mu.Lock()
		wd.s.provs.cur = nil
		wd.s.provs.mu.Unlock()
	}
	coretest.Outages(t, contracts, wd.s, faults, map[string]plugintest.Outage{
		"catalog.v1":      {Request: page("/docs/")},
		"docs-source.v1":  {Request: page("/docs/kigumi-system/handbook/")},
		diagramCapability: {Request: page("/docs/default/receipts-runbook/"), Before: forget},
	})
}
