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
	events := func() *http.Request {
		r := httptest.NewRequest("GET", "/_kigumi/cap/registry.v1/events", nil)
		r.Header.Set("X-Kigumi-Identity", "alice")
		return r
	}
	presence := func() *http.Request {
		r := httptest.NewRequest("GET", "/_kigumi/cap/catalog-entity-ui.v1/presence?entity=repository:default/payments-api", nil)
		r.Header.Set("X-Kigumi-Identity", "alice")
		return r
	}
	g.set(func() {
		g.entities = map[string]any{"/_kigumi/cap/catalog.v1/entities/repository/default/payments-api": map[string]any{"kind": "Repository", "metadata": map[string]any{"namespace": "default", "name": "payments-api"}, "spec": map[string]any{"type": "oci", "url": harborURL}}}
	})
	coretest.Outages(t, contracts, g.s, faults, map[string]plugintest.Outage{
		"catalog.v1":    {Request: presence},
		"permission.v1": {Request: events},
	})
}
