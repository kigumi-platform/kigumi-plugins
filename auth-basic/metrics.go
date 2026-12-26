package main

import "kigumi.sadman.xyz/kigumi-plugins/sdk/go/metrics"

// The results of a password check: a session follows a success only, which
// core counts in kigumi_auth_signins_total.
const (
	checkSuccess       = "success"
	checkWrongPassword = "wrong_password"
	checkUnknownUser   = "unknown_user"
	checkLocked        = "locked"
	checkUnavailable   = "unavailable"
)

// initMetrics makes the plugin's metrics, served at /_kigumi/metrics and
// listed in the README.
func (s *server) initMetrics() {
	s.metrics = metrics.New(defaultPluginName)
	s.checks = s.metrics.Counter("password_checks_total",
		"Password checks, by result: success, wrong_password, unknown_user, locked (refused unchecked: the user or address is locked out) or unavailable (the users could not be read).", "result")
	locks := s.metrics.Counter("lockouts_total", "Lockouts after too many failed sign-ins, by what is locked: user or address.", "by")
	for _, r := range []string{checkSuccess, checkWrongPassword, checkUnknownUser, checkLocked, checkUnavailable} {
		s.checks.WithLabelValues(r)
	}
	for _, l := range []*limiter{s.users, s.addresses} {
		l.locks = locks.WithLabelValues(l.what)
	}
	s.mux.Handle("GET /_kigumi/metrics", s.metrics.Handler())
}
