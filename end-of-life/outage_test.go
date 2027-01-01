package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/coretest"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/running"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/software"
	"kigumi.sadman.xyz/kigumi/spec/plugintest"
)

// The checks need the catalog. How services stand is answered from what is
// kept, whatever is down.
func TestOutages(t *testing.T) {
	defer func(d time.Duration) { running.AskFor = d }(running.AskFor)
	running.AskFor = time.Second
	w := newWorld(t, webAndInstances()...)
	w.live[prod] = deployedAs("1", "1.0", img("ghcr.io/acme/web:1.0", "")) // so that its tag is looked up
	w.digests["ghcr.io/acme/web:1.0"] = digest("a")
	w.contents[digest("a")] = php("7.4.33")
	newPeople(w).can = true
	w.step()
	faults, url := coretest.Break(t, contracts, w.s.catalog.Core)
	w.s.setCore(url)
	body, _ := json.Marshal(map[string]any{"mode": "load", "entities": []any{softwareSupport("x", map[string]any{"software": "php", "versions": versions("7.4")})}})
	stands := plugintest.Outage{
		Request: func() *http.Request {
			return httptest.NewRequest("POST", "/_kigumi/cap/fact-source.v1/facts/query", strings.NewReader(`{"entities": ["`+web+`"], "facts": ["endOfLife.ended", "endOfLife.softwareKnown"]}`))
		},
		Before: func() {
			w.live[prod]["id"] = w.live[prod]["id"].(string) + "1" // a new deployment
			w.s.pending.Run(prod)
			w.s.pending.Image("ghcr.io/acme/web@" + digest("a"))
			w.e.work(t.Context()) // it reports what it can't do in the health
		},
	}
	coretest.Outages(t, contracts, w.s, faults, map[string]plugintest.Outage{
		"catalog.v1": {
			Request: func() *http.Request {
				return httptest.NewRequest("POST", "/_kigumi/cap/entity-validator.v1/validate", strings.NewReader(string(body)))
			},
			Before: w.s.support.Invalidate,
		},
		"permission.v1": {
			Request: func() *http.Request {
				r := httptest.NewRequest("GET", "/api/end-of-life/software?ref="+web+"&digest="+digest("a"), nil)
				r.Header.Set("X-Kigumi-Identity", "bob")
				return r
			},
			Before: w.s.authz.Reset,
		},
		notifyCapability: {Request: stands.Request, Before: func() {
			(&teller{s: w.s}).send(t.Context(), message{to: "group:default/shop", topic: topicEnded, title: "x", severity: "info", dedupe: "x"})
		}},
		deploymentCapability: stands, registryCapability: stands, software.Capability: stands,
	})
}
