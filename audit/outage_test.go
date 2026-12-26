package main

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/coretest"
	"kigumi.sadman.xyz/kigumi/spec/plugintest"
)

// The audit log is for those who may read it, so nobody reads it while
// that can't be checked.
func TestOutages(t *testing.T) {
	wd := newWorld(t)
	faults, url := coretest.Break(t, contracts, wd.core.srv.URL)
	wd.s.connect(url)
	coretest.Outages(t, contracts, wd.s, faults, map[string]plugintest.Outage{
		"permission.v1": {Request: func() *http.Request {
			r := httptest.NewRequest("GET", "/api"+defaultPrefix+"/events", nil)
			r.Header.Set("X-Kigumi-Identity", wd.core.identity("user:default/alice", false))
			return r
		}},
	})
}
