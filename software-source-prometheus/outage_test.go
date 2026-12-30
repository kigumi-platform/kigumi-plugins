package main

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/coretest"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/software"
	"kigumi.sadman.xyz/kigumi/spec/plugintest"
)

func TestOutages(t *testing.T) {
	wd := newWorld(t)
	// Answers have when the metrics were read, which goes on.
	wd.mu.Lock()
	wd.stopped = time.Now()
	wd.mu.Unlock()
	srv := wd.s.settings.Load().servers["prod"]
	eventually(t, "a read since", func() bool {
		return !slices.ContainsFunc(srv.queries, func(q *query) bool { return !srv.result(q).at.Equal(wd.s.now()) })
	})
	faults, url := coretest.Break(t, contracts, wd.s.core)
	wd.s.connect(url)
	ask := func() *http.Request {
		r := httptest.NewRequest("POST", "/_kigumi/cap/"+software.Capability+"/software/query", strings.NewReader(`{"entities": ["instance:default/receipts-db"]}`))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-Kigumi-Identity", "user:default/alice")
		return r
	}
	fresh := func() { wd.s.permissions().Reset() }
	coretest.Outages(t, contracts, wd.s, faults, map[string]plugintest.Outage{
		"catalog.v1":    {Request: ask, Before: fresh},
		"permission.v1": {Request: ask, Before: fresh},
	})
}
