package main

import (
	"context"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/metrics"
)

// cvMetrics are what the plugin counts; see initMetrics.
type cvMetrics struct {
	reg         *metrics.Registry
	validations *prometheus.CounterVec
	duration    *prometheus.HistogramVec
	entities    *prometheus.CounterVec
	problems    *prometheus.CounterVec
	evaluations *prometheus.CounterVec
	rules       *prometheus.GaugeVec
}

// initMetrics makes the plugin's metrics, served at /_kigumi/metrics and
// listed in the README.
func (s *server) initMetrics() {
	r := metrics.New(defaultPluginName)
	m := &cvMetrics{reg: r,
		validations: r.Counter("validations_total", "entity-validator.v1 validate requests, by mode: load (the catalog, as it loads) or check (a proposed change).", "mode"),
		duration: r.Histogram("validation_duration_seconds", "How long a validate request takes, by mode.",
			[]float64{.001, .005, .01, .025, .05, .1, .25, .5, 1, 2.5, 5}, "mode"),
		entities:    r.Counter("entities_validated_total", "Entities sent to be validated, by mode.", "mode"),
		problems:    r.Counter("problems_total", "Problems found, by mode and severity: error or warning.", "mode", "severity"),
		evaluations: r.Counter("rule_evaluations_total", "A rule checked against an entity it applies to, by result: pass, fail, or error (the rule could not tell, and fails closed).", "result"),
		rules:       r.Gauge("rules", "ValidationRules the catalog has, by state: applied, or invalid (not applied until fixed).", "state"),
	}
	for _, mode := range []string{"load", "check"} {
		m.validations.WithLabelValues(mode)
		for _, sev := range []string{"error", "warning"} {
			m.problems.WithLabelValues(mode, sev)
		}
	}
	for _, v := range []string{"pass", "fail", "error"} {
		m.evaluations.WithLabelValues(v)
	}
	s.metrics = m
	s.api.Handle("GET /_kigumi/metrics", r.Handler())
}

// validated counts a validate request in mode of n entities, which started
// at start and found problems ps.
func (m *cvMetrics) validated(ctx context.Context, mode string, start time.Time, n int, ps []problem) {
	m.validations.WithLabelValues(mode).Inc()
	metrics.Observe(ctx, m.duration.WithLabelValues(mode), time.Since(start).Seconds())
	m.entities.WithLabelValues(mode).Add(float64(n))
	for _, p := range ps {
		m.problems.WithLabelValues(mode, p.Severity).Inc()
	}
}

// evaluated counts a rule checked: ok, or not, or err.
func (m *cvMetrics) evaluated(ok bool, err error) {
	if m == nil {
		return
	}
	switch {
	case err != nil:
		m.evaluations.WithLabelValues("error").Inc()
	case ok:
		m.evaluations.WithLabelValues("pass").Inc()
	default:
		m.evaluations.WithLabelValues("fail").Inc()
	}
}
