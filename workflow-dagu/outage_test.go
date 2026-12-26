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
	wd := newWorld(t)
	watching(t, wd)
	wd.dag = `{"dag": {"paramDefs": [{"name": "NAME", "type": "string", "required": true}, {"name": "REGION", "type": "string"}, {"name": "KIGUMI_SECRETS", "type": "string"}]}}`
	wd.entity = strings.Replace(workflowEntity, `"engine":`, `"fields": {"REGION": {"picker": {"source": "regions/regions", "params": {"cloud": "aws"}}}}, `+withGit, 1)
	wd.secrets = gitLocation
	wd.regions = map[string]string{"eu-west-1": ""}
	faults, url := coretest.Break(t, contracts, wd.s.core)
	wd.s.core, wd.s.authz.Core, wd.s.catalog.Core, wd.s.pickers.Core = url, url, url, url
	wd.s.status = catalog.NewStatusReporter(url, testToken)
	go wd.s.status.Run(t.Context())
	n := 0
	start := func() *http.Request {
		n++
		r := httptest.NewRequest("POST", startPath, strings.NewReader(fmt.Sprintf(`{"id": "run-%d", "values": {"NAME": "abc", "REGION": "eu-west-1"}}`, n)))
		r.Header.Set("X-Kigumi-Identity", testIdentity)
		return r
	}
	started := func(a, b []byte) bool { return true } // each run has its own id
	coretest.Outages(t, contracts, wd.s, faults, map[string]plugintest.Outage{
		"catalog.v1":        {Request: start, Same: started},
		"permission.v1":     {Request: start, Same: started, Before: wd.s.authz.Reset},
		extensionCapability: {Request: start, Same: started},
		// A value nobody can check is not taken.
		"picker.v1": {Request: start, Same: started, Missing: http.StatusUnprocessableEntity},
		// A run that needs its secrets doesn't start without them.
		"secrets.v1": {Request: start, Same: started, Missing: http.StatusServiceUnavailable},
		"notify.v1": {Request: start, Same: started, Before: func() {
			n++ // a run that finished, to tell of
			wd.runs = runs(run("create-service", fmt.Sprintf("done-%d", n), "failed", "default/alice", -time.Minute))
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			wd.s.watchOnce(ctx)
		}},
		"entity-status.v1": {Request: start, Same: started, Before: func() {
			n++ // something new to report
			wd.s.status.Report("workflow:default/new-service", catalog.Condition{Type: catalog.ConditionReady, Status: "True", Reason: fmt.Sprintf("Test%d", n)})
		}},
	})
}
