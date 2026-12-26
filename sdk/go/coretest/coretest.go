// Package coretest checks, in a plugin's own tests, that the plugin does
// what its manifest's whenDown says while a capability it needs is missing,
// down, slow or answers what cannot be read, and is back to normal after:
//
//	func TestOutages(t *testing.T) {
//		wd := newWorld(t) // the plugin and its fake core
//		faults, url := coretest.Break(t, contracts, wd.coreURL)
//		wd.s.core = url
//		coretest.Outages(t, contracts, wd.s, faults, map[string]plugintest.Outage{
//			"catalog.v1": {Request: func() *http.Request { ... }},
//		})
//	}
//
// It is plugintest's Outages (kigumi/spec) with this SDK's part: the plugin
// is served with logs.Middleware, as main serves it, so its calls to core
// keep to the time it has. Tests that use it do not run in parallel.
package coretest

import (
	"net/http"
	"testing"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/logs"
	"kigumi.sadman.xyz/kigumi/spec/plugintest"
)

// Break starts a core in front of the fake one at url, for the plugin to
// call instead, and answers what breaks its capabilities and its address.
func Break(t *testing.T, contracts *plugintest.Suite, url string) (*plugintest.Faults, string) {
	t.Helper()
	faults, front := contracts.Break(t, url)
	logs.Propagate(front)
	return faults, front
}

// Outages breaks each capability in turn (see plugintest.Suite.Outages).
func Outages(t *testing.T, contracts *plugintest.Suite, plugin http.Handler, faults *plugintest.Faults, outages map[string]plugintest.Outage) {
	t.Helper()
	contracts.Outages(t, logs.Middleware(plugin), faults, outages)
}
