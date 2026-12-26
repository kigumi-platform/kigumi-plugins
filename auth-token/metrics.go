package main

import (
	"context"
	"log/slog"
	"net/http"
	"slices"

	"github.com/prometheus/client_golang/prometheus"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/metrics"
	records "kigumi.sadman.xyz/kigumi-plugins/sdk/go/store"
)

// The results of an authentication: what core asked of a request's
// Authorization headers.
const (
	authSuccess = "success"
	authEnded   = "ended"       // a token of this plugin's, ended
	authUnknown = "unknown"     // well formed, but no token of this plugin's
	authNone    = "none"        // no Bearer token of this plugin's form
	authFailed  = "unavailable" // the tokens could not be read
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
	// exchanged is the exchanged tokens in force, by issuer: apart from
	// created and active, which count the tokens people make, since a busy
	// pipeline makes one each run.
	exchanged *prometheus.GaugeVec
}

// ownerKind is the owner label of a token: user or service_account.
func ownerKind(sub string) string {
	if isAccount(sub) {
		return "service_account"
	}
	return "user"
}

// initMetrics makes the plugin's metrics, served at /_kigumi/metrics and
// listed in the README.
func (s *server) initMetrics() {
	s.metrics = metrics.New(defaultPluginName)
	s.auths = s.metrics.Counter("authentications_total",
		"Requests core asked about, by result: success, ended (an ended token of this plugin's), unknown (of its form, but none of its tokens), unavailable (its tokens could not be read) or none (no Bearer token of its form).", "result")
	for _, r := range []string{authSuccess, authEnded, authUnknown, authNone, authFailed} {
		s.auths.WithLabelValues(r)
	}
	s.exchanges = s.metrics.Counter("exchanges_total",
		"Token exchanges (token-exchange.v1), by issuer, as federation.issuers names it (unknown for a token of none), and result: ok, invalid_token, untrusted_issuer, issuer_claims, replay, no_rule, no_account, too_many, unavailable or bad_request.", "issuer", "result")
	m := &storeMetrics{
		created: s.metrics.Counter("tokens_created_total", "Tokens made, by owner: user or service_account.", "owner"),
		ended:   s.metrics.Counter("tokens_ended_total", "Tokens ended by something that happened, by reason: revoked, leaked, unused, removed, replaced or signed-out; expiring is not counted.", "reason"),
		active:  s.metrics.Gauge("tokens_active", "Tokens people made in force now, by owner: user or service_account; exchanged tokens are counted apart.", "owner"),
		exchanged: s.metrics.Gauge("exchanged_tokens_active",
			"Exchanged tokens (token-exchange.v1) in force now, by issuer, as federation.issuers names it.", "issuer"),
	}
	for _, o := range []string{"user", "service_account"} {
		m.created.WithLabelValues(o)
		m.active.WithLabelValues(o)
	}
	for _, r := range countedEnds {
		m.ended.WithLabelValues(r)
	}
	s.store.metrics = m
	h := s.metrics.Handler()
	s.mux.HandleFunc("GET /_kigumi/metrics", func(w http.ResponseWriter, r *http.Request) {
		// Counted as they are asked for, so each replica answers the same.
		if err := s.store.countActive(r.Context()); err != nil {
			slog.WarnContext(r.Context(), "cannot count the tokens in force; the last count stands", "err", err)
		}
		h.ServeHTTP(w, r)
	})
}

// countActive sets the active gauges from the tokens.
func (s *store) countActive(ctx context.Context) error {
	s.mu.Lock()
	maxIdle, issuers := s.maxIdle, s.issuers
	s.mu.Unlock()
	now := s.now()
	q, args := `SELECT owner, issuer, count(*) FROM tokens WHERE ended = 0 AND expires > ?`, []any{records.Nanos(now)}
	if maxIdle > 0 {
		cut := records.Nanos(now.Add(-maxIdle))
		q, args = q+` AND (used > ? OR created > ?)`, append(args, cut, cut)
	}
	n := map[string]int{"user": 0, "service_account": 0}
	fed := map[string]int{}
	for _, iss := range issuers {
		fed[iss] = 0
	}
	err := s.db.Each(ctx, q+` GROUP BY owner, issuer`, args, func(scan func(...any) error) error {
		var owner, issuer string
		var c int
		if err := scan(&owner, &issuer, &c); err != nil {
			return err
		}
		if issuer != "" {
			fed[issuer] += c
		} else {
			n[ownerKind(owner)] += c
		}
		return nil
	})
	if err != nil {
		return err
	}
	for o, c := range n {
		s.metrics.active.WithLabelValues(o).Set(float64(c))
	}
	// Reset drops an issuer no longer listed once its tokens have ended.
	s.metrics.exchanged.Reset()
	for iss, c := range fed {
		s.metrics.exchanged.WithLabelValues(iss).Set(float64(c))
	}
	return nil
}

// countEnded counts rs ended for reason.
func (s *store) countEnded(reason string, n int) {
	if s.metrics != nil && n > 0 {
		s.metrics.ended.WithLabelValues(reason).Add(float64(n))
	}
}
