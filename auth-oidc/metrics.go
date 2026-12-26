package main

import "kigumi.sadman.xyz/kigumi-plugins/sdk/go/metrics"

// callbackResults are the results of a callback from the provider, each
// way out of handleCallback; a session follows success only, which core
// counts in kigumi_auth_signins_total.
var callbackResults = []string{"success", "state_invalid", "denied", "idp_error", "idp_unreachable", "exchange_failed",
	"token_invalid", "not_admitted", "reauth_refused", "no_username", "subject_conflict", "login_expired", "core_unavailable", "store_unavailable", "internal"}

// refreshResults name refreshUser's results in its metric.
var refreshResults = map[refreshResult]string{refreshed: "refreshed", gone: "gone", refreshFailed: "error", noGrant: "no_grant"}

// initMetrics makes the plugin's metrics, served at /_kigumi/metrics and
// listed in the README.
func (s *server) initMetrics() {
	s.metrics = metrics.New(defaultPluginName)
	s.callbacks = s.metrics.Counter("callbacks_total",
		"Callbacks from the provider ending a sign-in, by result: success, or why it failed.", "result")
	s.refreshes = s.metrics.Counter("refreshes_total",
		"Refresh tokens redeemed at the provider to learn who a user is now (lookup), by result: refreshed, gone (the provider no longer vouches for them) or error.", "result")
	for _, r := range callbackResults {
		s.callbacks.WithLabelValues(r)
	}
	for _, r := range []refreshResult{refreshed, gone, refreshFailed} {
		s.refreshes.WithLabelValues(refreshResults[r])
	}
	s.mux.Handle("GET /_kigumi/metrics", s.metrics.Handler())
}
