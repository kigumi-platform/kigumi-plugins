package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/coretest"
	"kigumi.sadman.xyz/kigumi/spec/plugintest"
)

func TestOutages(t *testing.T) {
	h := newHarness(t)
	h.cat.set(needsEnv)
	faults, url := coretest.Break(t, contracts, h.s.catalog.Core)
	h.s.catalog.Core = url
	body, _ := json.Marshal(map[string]any{"mode": "check", "entities": []any{comp("default", "c", "Service", "")}})
	coretest.Outages(t, contracts, h.s, faults, map[string]plugintest.Outage{
		"catalog.v1": {
			Request: func() *http.Request {
				return httptest.NewRequest("POST", "/_kigumi/cap/entity-validator.v1/validate", strings.NewReader(string(body)))
			},
			Before: h.s.rules.Invalidate,
		},
	})
}
