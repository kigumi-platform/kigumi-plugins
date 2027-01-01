package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/coretest"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/running"
	"kigumi.sadman.xyz/kigumi/spec/plugintest"
)

func TestOutages(t *testing.T) {
	const solo = "component:default/solo"
	defer func(d time.Duration) { running.AskFor = d }(running.AskFor)
	running.AskFor = time.Second
	wd := newWorld(t)
	wd.s.client.Timeout = time.Second
	wd.deployed[solo] = deployment("3", "2.0", `{"image": "registry.example.com/shop/solo:2.0"}`) // the registry has its digest
	faults, url := coretest.Break(t, contracts, wd.s.core)
	wd.s.connect(url)
	wd.start(t, "")
	wd.project(t, solo) // read once, so each answer is the same
	ask := func() *http.Request {
		r := httptest.NewRequest("GET", "/api/dependencytrack/project?entity="+solo, nil)
		r.Header.Set("X-Kigumi-Identity", alice)
		return r
	}
	fresh := func() { wd.s.permissions().Reset() }
	reread := func() {
		fresh()
		wd.rereadOne(t, "payments-solo")
	}
	same := func(a, b []byte) bool {
		var x, y projectJSON
		if json.Unmarshal(a, &x) != nil || json.Unmarshal(b, &y) != nil {
			return false
		}
		x.ReadAt, y.ReadAt = nil, nil
		return reflect.DeepEqual(x, y)
	}
	coretest.Outages(t, contracts, wd.s, faults, map[string]plugintest.Outage{
		"catalog.v1":        {Request: ask, Before: fresh},
		"permission.v1":     {Request: ask, Before: fresh},
		running.Deployments: {Request: ask, Before: reread, Same: same},
		running.Registry:    {Request: ask, Before: reread, Same: same},
	})
}
