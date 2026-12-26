package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/catalog"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/coretest"
	"kigumi.sadman.xyz/kigumi/spec/plugintest"
)

func TestOutages(t *testing.T) {
	g := newRig(t)
	g.core.groups = map[string][]string{"group:default/dev": {"user:default/alice", "user:default/bob"}}
	g.core.perms = map[string]bool{}
	g.core.channels = []fakeChannel{{plugin: "notify-webhook", id: "webhook", address: "destination", destinations: []string{"default/ops"}}}
	faults, url := coretest.Break(t, contracts, g.core.srv.URL)
	s, err := newServer(defaultPluginName, testToken, t.TempDir(), url, "https://kigumi.example.com")
	if err != nil {
		t.Fatal(err)
	}
	s.now = func() time.Time { return g.now }
	s.started = g.now
	g.s = s
	s.status = catalog.NewStatusReporter(url, testToken)
	go s.status.Run(t.Context())
	if rec := g.do("PUT", "/_kigumi/config", `{}`, nil, nil); rec.Code != http.StatusNoContent {
		t.Fatalf("config: %d %s", rec.Code, rec.Body)
	}
	send := func() *http.Request {
		r := httptest.NewRequest("POST", sendPath, strings.NewReader(strings.Replace(expiring, "user:default/alice", "group:default/dev", 1)))
		r.Header.Set("X-Kigumi-Caller", "auth-token")
		return r
	}
	get := func(what string) func() *http.Request {
		return func() *http.Request {
			r := httptest.NewRequest("GET", "/api/notifications/"+what, nil)
			r.Header.Set("X-Kigumi-Identity", g.identity(alice))
			return r
		}
	}
	n := 0
	coretest.Outages(t, contracts, s, faults, map[string]plugintest.Outage{
		"catalog.v1":    {Request: send},
		"permission.v1": {Request: get("preferences"), Before: s.authz.Reset},
		channelCapability: {Request: get("preferences"), Before: func() {
			s.channels.mu.Lock()
			s.channels.fetched = time.Time{}
			s.channels.mu.Unlock()
		}},
		"entity-status.v1": {Request: get("preferences"), Before: func() {
			n++ // something new to report
			s.status.Report(policyKind+":default/dev", catalog.Condition{Type: catalog.ConditionReady, Status: "True", Reason: fmt.Sprintf("Test%d", n)})
		}},
	})
}
