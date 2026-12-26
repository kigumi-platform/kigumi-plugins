package main

import (
	"bytes"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/catalog"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/coretest"
	"kigumi.sadman.xyz/kigumi/spec/plugintest"
)

func TestOutages(t *testing.T) {
	g := hookRig(t, githubHook("github", `{"type": "hmac", "hmac": {"secret": "gh"}}`, `[]`))
	faults, url := coretest.Break(t, contracts, g.core.URL)
	g.s.catalog.Core, g.s.authz.Core = url, url
	n := 0
	// A delivery is a new one each time: one sent again is not taken twice.
	deliver := func() *http.Request {
		n++
		body := workflowRun("success")
		r := httptest.NewRequest("POST", hookPath, bytes.NewReader([]byte(body)))
		r.Header = http.Header{"X-Github-Event": {"workflow_run"}, "X-Github-Delivery": {fmt.Sprintf("d%d", n)}, "X-Hub-Signature-256": {ghSign(ghSecret, body)},
			"Content-Type": {"application/json"}, "X-Forwarded-For": {"192.0.2.10"}}
		return r
	}
	g.s.status = catalog.NewStatusReporter(url, testToken)
	go g.s.status.Run(t.Context())
	taken := func(a, b []byte) bool { return true } // each answer has its event's id
	coretest.Outages(t, contracts, g.s, faults, map[string]plugintest.Outage{
		"catalog.v1":    {Request: deliver, Same: taken},
		"permission.v1": {Request: deliver, Same: taken},
		"entity-status.v1": {Request: deliver, Same: taken, Before: func() {
			// Something new to report.
			n++
			g.s.status.Report(ghRef, catalog.Condition{Type: "Receiving", Status: "True", Reason: fmt.Sprintf("Test%d", n)})
		}},
	})
}
