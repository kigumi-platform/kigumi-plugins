package main

import (
	"context"
	"slices"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/metrics"
)

// scMetrics are what the plugin counts; see initMetrics.
type scMetrics struct {
	reg         *metrics.Registry
	validations *prometheus.CounterVec
	duration    *prometheus.HistogramVec
	problems    *prometheus.CounterVec
	entities    *prometheus.GaugeVec
	factReads   *prometheus.CounterVec
}

// kindLabels are the plugin's kinds as metrics name them.
var kindLabels = map[string]string{cardKind: "scorecard", scaleKind: "ratingscale", exemptionKind: "scorecardexemption"}

// initMetrics makes the plugin's metrics, served at /_kigumi/metrics and
// listed in the README.
func (s *server) initMetrics() {
	r := metrics.New(defaultPluginName)
	m := &scMetrics{reg: r,
		validations: r.Counter("validations_total", "entity-validator.v1 validate requests with scorecards, scales or exemptions, by mode: load (the catalog, as it loads) or check (a proposed change).", "mode"),
		duration: r.Histogram("validation_duration_seconds", "How long a validate request takes, by mode; check includes trying a changed scorecard on the catalog.",
			[]float64{.001, .005, .01, .05, .1, .25, .5, 1, 2.5, 5, 10}, "mode"),
		problems:  r.Counter("problems_total", "Problems found, by mode and severity: error or warning.", "mode", "severity"),
		entities:  r.Gauge("entities", "Scorecards, scales and exemptions the catalog has, by kind and state: applied, or invalid (not applied until fixed).", "kind", "state"),
		factReads: r.Counter("fact_reads_total", "Asks of a fact-source.v1 provider for facts, by source (the plugin) and result: success or error.", "source", "result"),
	}
	for _, mode := range []string{"load", "check"} {
		m.validations.WithLabelValues(mode)
		for _, sev := range []string{"error", "warning"} {
			m.problems.WithLabelValues(mode, sev)
		}
	}
	s.metrics = m
	s.api.Handle("GET /_kigumi/metrics", r.Handler())
}

func (m *scMetrics) validated(ctx context.Context, mode string, start time.Time, ps []problem) {
	m.validations.WithLabelValues(mode).Inc()
	metrics.Observe(ctx, m.duration.WithLabelValues(mode), time.Since(start).Seconds())
	for _, p := range ps {
		m.problems.WithLabelValues(mode, p.Severity).Inc()
	}
}

// read counts what the catalog has.
func (m *scMetrics) read(s *set) {
	n := map[[2]string]int{}
	for ref, e := range s.ents {
		state := "applied"
		if slices.ContainsFunc(s.findings[ref], func(f finding) bool { return f.stops }) {
			state = "invalid"
		}
		n[[2]string{e.kindRef(), state}]++
	}
	for _, k := range ownKinds {
		for _, state := range []string{"applied", "invalid"} {
			m.entities.WithLabelValues(kindLabels[k], state).Set(float64(n[[2]string{k, state}]))
		}
	}
}

func (m *scMetrics) asked(plugin string, err error) {
	result := "success"
	if err != nil {
		result = "error"
	}
	m.factReads.WithLabelValues(plugin, result).Inc()
}
