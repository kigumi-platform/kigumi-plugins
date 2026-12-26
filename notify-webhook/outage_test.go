package main

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/catalog"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/coretest"
	"kigumi.sadman.xyz/kigumi/spec/plugintest"
)

func TestOutages(t *testing.T) {
	g := newRig(t)
	const sub = subscriptionKind + ":default/deploys"
	// The rig's core has the webhooks; this one has a subscription to read
	// and the permission too.
	hooks := g.s.catalog.Core
	core := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/_kigumi/cap/catalog.v1/entities/" + subscriptionKind + "/default/deploys":
			w.Write([]byte(`{"kind": "EventSubscription", "metadata": {"name": "deploys", "namespace": "default"}, "spec": {}}`))
		case "/_kigumi/cap/permission.v1/authorize":
			w.Write([]byte(`{"results": [{"allow": true}]}`))
		case "/_kigumi/cap/catalog.v1/entities":
			req, _ := http.NewRequestWithContext(r.Context(), r.Method, hooks+r.URL.RequestURI(), nil)
			req.Header = r.Header
			res, err := http.DefaultClient.Do(req)
			if err != nil {
				w.WriteHeader(http.StatusBadGateway)
				return
			}
			defer res.Body.Close()
			w.WriteHeader(res.StatusCode)
			io.Copy(w, res.Body)
		default:
			w.WriteHeader(http.StatusNoContent) // entity-status.v1
		}
	}))
	t.Cleanup(core.Close)
	faults, url := coretest.Break(t, contracts, core.URL)
	g.s.catalog.Core, g.s.authz.Core = url, url
	g.s.status = catalog.NewStatusReporter(url, testToken)
	go g.s.status.Run(t.Context())
	get := func(path string) func() *http.Request {
		return func() *http.Request {
			r := httptest.NewRequest("GET", path, nil)
			r.Header.Set("X-Kigumi-Identity", "alice")
			return r
		}
	}
	channel := get("/_kigumi/cap/notify-channel.v1/channel")
	n := 0
	coretest.Outages(t, contracts, g.s, faults, map[string]plugintest.Outage{
		"catalog.v1":    {Request: channel, Before: g.s.hooks.Invalidate},
		"permission.v1": {Request: get("/_kigumi/cap/catalog-entity-ui.v1/presence?entity=" + sub), Before: g.s.authz.Reset},
		"entity-status.v1": {Request: channel, Before: func() {
			n++ // something new to report
			g.s.status.Report("outgoingwebhook.notify.kigumi:default/ops", catalog.Condition{Type: "Delivering", Status: "True", Reason: fmt.Sprintf("Test%d", n)})
		}},
	})
}
