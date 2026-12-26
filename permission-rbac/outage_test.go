package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/catalog"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/coretest"
	"kigumi.sadman.xyz/kigumi/spec/plugintest"
)

func TestOutages(t *testing.T) {
	r := newRig(t)
	r.configure(t, map[string]string{"p.yaml": `apiVersion: rbac.kigumi/v1
kind: Policy
metadata: {name: p}
spec:
  rules:
    - effect: allow
      subjects: ["*"]
      permissions: [catalog.entity.read]
      resources: {types: [catalog-entity]}
`}, "")
	r.core.entities = map[string]string{
		"component/default/pay": `{"apiVersion":"kigumi/v1","kind":"Component","metadata":{"name":"pay","namespace":"default"},"spec":{"owner":"group:default/dev"}}`,
	}
	faults, url := coretest.Break(t, contracts, r.core.srv.URL)
	r.s.core = &coreClient{base: url, token: testToken}
	r.s.status = catalog.NewStatusReporter(url, testToken)
	go r.s.status.Run(t.Context())
	bob := r.token(t, "user:default/bob", "group:default/dev")
	ask := func(check string) func() *http.Request {
		return func() *http.Request {
			q := httptest.NewRequest("POST", "/_kigumi/cap/permission.v1/authorize", strings.NewReader(`{"checks":[`+check+`]}`))
			q.Header.Set("X-Kigumi-Identity", bob)
			q.Header.Set("X-Kigumi-Caller", "app")
			return q
		}
	}
	n := 0
	coretest.Outages(t, contracts, r.s, faults, map[string]plugintest.Outage{
		// A check about an entity is refused, never judged without it, also
		// when no catalog is installed: a rule that denies by what the
		// entity says would not match.
		"catalog.v1": {Request: ask(`{"permission":"catalog.entity.read","resource":{"type":"catalog-entity","ref":"component:default/pay"}}`), Missing: http.StatusServiceUnavailable},
		"entity-status.v1": {Request: ask(`{"permission":"catalog.entity.read"}`), Before: func() {
			n++ // something new to report
			r.s.status.Report("policy.rbac.kigumi:default/p", catalog.Condition{Type: catalog.ConditionReady, Status: "True", Reason: fmt.Sprintf("Test%d", n)})
		}},
	})
}
