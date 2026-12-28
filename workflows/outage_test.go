package main

import (
	"context"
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
	ask := func(method, path, body string) func() *http.Request {
		return func() *http.Request {
			r := httptest.NewRequest(method, path, strings.NewReader(body))
			r.Header.Set("X-Kigumi-Identity", "user-token")
			r.Header.Set("X-Forwarded-Prefix", "/workflows")
			if body != "" {
				r.Header.Set("Content-Type", "application/json")
			}
			return r
		}
	}

	// What a person asks for: a Workflow's form, and its check as it loads.
	wd := newWorld(t)
	wd.providers = `{"items": [{"name": "workflow-dagu", "title": "Dagu", "status": "ready"}]}`
	faults, url := coretest.Break(t, contracts, wd.s.core)
	wd.s.core, wd.s.authz.Core = url, url
	withPicker := strings.Replace(workflowEntity, `"engine":`, `"fields": {"NAME": {"picker": {"source": "regions/regions"}}}, "engine":`, 1)
	form := ask("GET", apiPath+"/default/new-service", "")
	coretest.Outages(t, contracts, wd.s, faults, map[string]plugintest.Outage{
		"catalog.v1":  {Request: form},
		"workflow.v1": {Request: form},
		"picker.v1":   {Request: ask("POST", "/_kigumi/cap/entity-validator.v1/validate", `{"mode": "check", "entities": [`+withPicker+`]}`)},
	})

	// Whether an engine may start a run now.
	gw := newGateWorld(t)
	gw.secrets = gateLocations
	faults, url = coretest.Break(t, contracts, gw.s.core)
	gw.s.core, gw.s.authz.Core = url, url
	coretest.Outages(t, contracts, gw.s, faults, map[string]plugintest.Outage{
		"permission.v1": {Request: ask("GET", apiPath+"/default/new-service/gate?trigger=schedule", ""), Before: gw.s.authz.Reset},
		// A run that needs its secrets doesn't go on without them.
		"secrets.v1": {Request: ask("GET", apiPath+"/default/new-service/gate?trigger=schedule&secrets=true", ""), Missing: http.StatusServiceUnavailable},
	})

	// What triggers read and tell of in the background: the pages work.
	tw := newDeliveryWorld(t, verifyDeploy)
	tw.images = []string{}
	faults, url = coretest.Break(t, contracts, tw.s.core)
	tw.s.core, tw.s.authz.Core = url, url
	tw.s.status = catalog.NewStatusReporter(url, testToken)
	go tw.s.status.Run(t.Context())
	activity := ask("GET", apiPath+"/default/build/triggers/activity", "")
	within := func(f func(context.Context)) func() {
		return func() {
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			f(ctx)
		}
	}
	catchUp := func(ctx context.Context) { tw.ev.catchUp(ctx) }
	n := 0
	coretest.Outages(t, contracts, tw.s, faults, map[string]plugintest.Outage{
		"scm.v1":      {Request: activity, Before: within(catchUp)},
		"registry.v1": {Request: activity, Before: within(catchUp)},
		"cdevents.v1": {Request: activity, Before: within(catchUp)},
		"notify.v1": {Request: activity, Before: within(func(ctx context.Context) {
			tw.s.notifyApproval(ctx, approval{ID: "a", Workflow: "workflow:default/build", Trigger: "verify", Owners: []string{"group:default/dev"}}, "Build")
		})},
		"entity-status.v1": {Request: activity, Before: func() {
			n++ // something new to report
			tw.s.status.Report("workflow:default/build", catalog.Condition{Type: "Triggers", Status: "True", Reason: fmt.Sprintf("Test%d", n)})
		}},
	})
}
