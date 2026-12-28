package main

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/coretest"
	"kigumi.sadman.xyz/kigumi/spec/plugintest"
)

func TestOutages(t *testing.T) {
	get := func(path string) func() *http.Request {
		return func() *http.Request {
			r := httptest.NewRequest("GET", path, nil)
			r.Header.Set(userHdr, "tok.en.sig")
			return r
		}
	}

	// What an index is made of, read in the background.
	s, ticks := newTestServer(t)
	c := coreOf(s)
	c.setDefaulter("defs", &testDefaulter{kinds: []string{"defaultrule.defaults.kigumi"}, fill: envFill})
	c.setValidator("rules", &testValidator{kinds: []string{"component"}, check: func(string, map[string]any) []map[string]string {
		return []map[string]string{{"severity": "warning", "message": "no"}}
	}})
	root := t.TempDir()
	writeFile(t, root, "all.yaml", defaultsFixture)
	faults, url := coretest.Break(t, contracts, s.sourceCore)
	s.sourceCore = url
	configure(t, s, root, defaultsConfig(t))
	var polling atomic.Bool
	poll := func() {
		if polling.CompareAndSwap(false, true) {
			done := make(chan struct{})
			go func() { ticks.tick(); polling.Store(false); close(done) }()
			select { // a slow one goes on while the pages are read
			case <-done:
			case <-time.After(time.Second):
			}
		}
	}
	entity := func() *http.Request {
		r := get("/_kigumi/cap/catalog.v1/entities/component/default/c1")()
		r.Header.Set(plugintest.NoPermissionProvider, "true") // the server has no core to ask
		return r
	}
	coretest.Outages(t, contracts, s, faults, map[string]plugintest.Outage{
		"catalog-source.v1":   {Request: entity, Before: poll},
		"entity-defaults.v1":  {Request: entity, Before: poll},
		"entity-validator.v1": {Request: entity, Before: func() { kickValidation(s.kick) }},
	})

	// What a page asks for the person who reads it.
	s, _ = authzServer(t, authzFixture, "")
	faults, url = coretest.Break(t, contracts, s.core)
	s.core = url
	s.permissions().Core = url // made with the address before
	coretest.Outages(t, contracts, s, faults, map[string]plugintest.Outage{
		"permission.v1": {Request: get("/_kigumi/cap/catalog.v1/entities"), Before: s.permissions().Reset},
	})
	s, _ = extServer(t)
	faults, url = coretest.Break(t, contracts, s.core)
	s.core = url
	coretest.Outages(t, contracts, s, faults, map[string]plugintest.Outage{
		// While it is down its tab stays, marked as unavailable.
		extensionCapability: {Request: get("/catalog/component/default/payments"), Same: func(a, b []byte) bool {
			tab := []byte(">Deployments")
			return bytes.Contains(a, tab) == bytes.Contains(b, tab)
		}, Before: func() {
			for _, p := range []string{"argo", "docs"} {
				e := s.extensions.entry(p)
				e.mu.Lock()
				e.fetched = time.Time{}
				e.mu.Unlock()
			}
		}},
	})
}
