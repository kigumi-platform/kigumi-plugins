package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/coretest"
	"kigumi.sadman.xyz/kigumi/spec/plugintest"
)

func TestOutages(t *testing.T) {
	g := newIssuerRig(t, "")
	g.core.mu.Lock()
	g.core.perms = map[string]bool{alice.sub + " auth-token.tokens.create": true, alice.sub + " auth-token.service-account-tokens.create": true}
	g.core.mu.Unlock()
	faults, url := coretest.Break(t, contracts, g.core.srv.URL)
	g.s.core, g.s.authz.Core = url, url
	n := 0
	// A token for a service account: its team is told.
	create := func() *http.Request {
		n++
		r := httptest.NewRequest("POST", "/api/tokens/tokens", strings.NewReader(fmt.Sprintf(`{"name":"t%d","account":%q}`, n, botSub)))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-Kigumi-Identity", g.identity(alice))
		return r
	}
	exchange := func() *http.Request {
		b, _ := json.Marshal(map[string]string{"serviceAccount": botSub, "subjectToken": g.subject(nil)})
		r := httptest.NewRequest("POST", exchangePath, strings.NewReader(string(b)))
		r.Header.Set("X-Forwarded-For", "192.0.2.9")
		return r
	}
	made := func(a, b []byte) bool { return true } // each answer has its own token
	coretest.Outages(t, contracts, g.s, faults, map[string]plugintest.Outage{
		"permission.v1": {Request: create, Same: made, Before: g.s.authz.Reset},
		"notify.v1":     {Request: create, Same: made, Before: g.s.authz.Reset},
		// Without a catalog there is nothing that says who to trust.
		"catalog.v1": {Request: exchange, Same: made, Missing: http.StatusServiceUnavailable},
	})
}
