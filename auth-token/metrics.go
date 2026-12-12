package main

import (
	"slices"

	"github.com/prometheus/client_golang/prometheus"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/metrics"
)

// The results of an authentication: what core asked of a request's
// Authorization headers.
const (
	authSuccess = "success"
	authEnded   = "ended"   // a token of this plugin's, ended
	authUnknown = "unknown" // well formed, but no token of this plugin's
	authNone    = "none"    // no Bearer token of this plugin's form
)

// countedEnds are the reasons a token is ended by something that happened,
// each counted when it does; a token that expires ends by time, and shows
// as one fewer active.
var countedEnds = slices.DeleteFunc(slices.Clone(endReasons), func(r string) bool { return r == endExpired })

// storeMetrics are what the store counts as it changes; nil counts
// nothing.
type storeMetrics struct {
	created *prometheus.CounterVec
	ended   *prometheus.CounterVec
	active  *prometheus.GaugeVec
}

// ownerKind is the owner label of a token: user or service_account.
func ownerKind(r *record) string {
	if isAccount(r.Owner.Sub) {
		return "service_account"
	}
	return "user"
}

// initMetrics makes the plugin's metrics, served at /_kigumi/metrics and
// listed in the README.
func (s *server) initMetrics() {
	s.metrics = metrics.New(defaultPluginName)
	s.auths = s.metrics.Counter("authentications_total",
		"Requests core asked about, by result: success, ended (an ended token of this plugin's), unknown (of its form, but none of its tokens) or none (no Bearer token of its form).", "result")
	for _, r := range []string{authSuccess, authEnded, authUnknown, authNone} {
		s.auths.WithLabelValues(r)
	}
	s.exchanges = s.metrics.Counter("exchanges_total",
		"Token exchanges (token-exchange.v1), by issuer, as federation.issuers names it (unknown for a token of none), and result: ok, invalid_token, untrusted_issuer, issuer_claims, replay, no_rule, no_account, too_many, unavailable or bad_request.", "issuer", "result")
	m := &storeMetrics{
		created: s.metrics.Counter("tokens_created_total", "Tokens made, by owner: user or service_account.", "owner"),
		ended:   s.metrics.Counter("tokens_ended_total", "Tokens ended by something that happened, by reason: revoked, leaked, unused, removed, replaced or signed-out; expiring is not counted.", "reason"),
		active:  s.metrics.Gauge("tokens_active", "Tokens in force now, by owner: user or service_account.", "owner"),
	}
	for _, o := range []string{"user", "service_account"} {
		m.created.WithLabelValues(o)
		m.active.WithLabelValues(o)
	}
	for _, r := range countedEnds {
		m.ended.WithLabelValues(r)
	}
	s.store.setMetrics(m)
	s.mux.Handle("GET /_kigumi/metrics", s.metrics.Handler())
}

// setMetrics has s count into m, starting with the tokens in force now.
func (s *store) setMetrics(m *storeMetrics) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.metrics = m
	s.countActive()
}

// countActive sets the active gauge from the tokens; s.mu is held.
func (s *store) countActive() {
	if s.metrics == nil {
		return
	}
	now := s.now()
	n := map[string]int{"user": 0, "service_account": 0}
	for _, r := range s.byID {
		if _, ended := r.end(now, s.maxIdle); !ended {
			n[ownerKind(r)]++
		}
	}
	for o, c := range n {
		s.metrics.active.WithLabelValues(o).Set(float64(c))
	}
}

// countEnded counts rs ended for reason; s.mu is held.
func (s *store) countEnded(reason string, n int) {
	if s.metrics != nil && n > 0 {
		s.metrics.ended.WithLabelValues(reason).Add(float64(n))
	}
}
