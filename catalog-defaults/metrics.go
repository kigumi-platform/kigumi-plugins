package main

import (
	"context"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/metrics"
)

// defaultsMetrics are what the plugin counts; see initMetrics.
type defaultsMetrics struct {
	reg      *metrics.Registry
	requests *prometheus.CounterVec
	duration *prometheus.HistogramVec
	entities *prometheus.CounterVec
	filled   *prometheus.CounterVec
	whenErrs *prometheus.CounterVec
	problems *prometheus.CounterVec
}

// initMetrics makes the plugin's metrics, served at /_kigumi/metrics and
// listed in the README.
func (s *server) initMetrics() {
	r := metrics.New(defaultPluginName)
	m := &defaultsMetrics{reg: r,
		requests: r.Counter("requests_total", "entity-defaults.v1 defaults requests, by mode: load (the catalog, as it loads) or check (a proposed change).", "mode"),
		duration: r.Histogram("request_duration_seconds", "How long a defaults request takes, by mode.",
			[]float64{.001, .005, .01, .025, .05, .1, .25, .5, 1, 2.5}, "mode"),
		entities: r.Counter("entities_total", "Entities sent to be filled in, by mode.", "mode"),
		filled:   r.Counter("fields_filled_total", "Fields the rules filled in, by mode.", "mode"),
		whenErrs: r.Counter("when_errors_total", "Rules whose when could not be told on an entity of a request, each counted once a request, by mode; such a rule fills nothing in there.", "mode"),
		problems: r.Counter("problems_total", "Problems answered, such as a rule not applied or a field another rule fills first, by mode.", "mode"),
	}
	for _, mode := range []string{"load", "check"} {
		m.requests.WithLabelValues(mode)
	}
	s.metrics = m
	s.api.Handle("GET /_kigumi/metrics", r.Handler())
}

// answered counts a request in mode that started at start, for n
// entities, answering items and problems with d's when errors.
func (m *defaultsMetrics) answered(ctx context.Context, mode string, start time.Time, n int, items []item, problems []problem, d *defaulting) {
	m.requests.WithLabelValues(mode).Inc()
	metrics.Observe(ctx, m.duration.WithLabelValues(mode), time.Since(start).Seconds())
	m.entities.WithLabelValues(mode).Add(float64(n))
	fields := 0
	for _, it := range items {
		fields += len(it.Set)
	}
	m.filled.WithLabelValues(mode).Add(float64(fields))
	m.whenErrs.WithLabelValues(mode).Add(float64(len(d.whenErrs)))
	m.problems.WithLabelValues(mode).Add(float64(len(problems)))
}
