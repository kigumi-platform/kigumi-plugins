package main

import (
	"context"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/metrics"
)

// The results of a render.
const (
	renderSuccess   = "success"
	renderBadSource = "bad_source" // the diagram does not parse
	renderTimeout   = "timeout"    // killed at the deadline
	renderTooLarge  = "too_large"  // over the SVG limit
	renderFailed    = "failed"     // the child crashed or could not run
	renderBusy      = "busy"       // no slot freed before the deadline; not drawn
)

// d2Metrics are what the plugin counts; see initMetrics.
type d2Metrics struct {
	reg      *metrics.Registry
	renders  *prometheus.CounterVec
	duration *prometheus.HistogramVec
	busy     prometheus.Gauge
}

// initMetrics makes the plugin's metrics, served at /_kigumi/metrics and
// listed in the README.
func (s *server) initMetrics() {
	r := metrics.New(defaultPluginName)
	m := &d2Metrics{reg: r,
		renders: r.Counter("renders_total", "Diagrams asked to be drawn, by result: success, bad_source, timeout, too_large, failed or busy (no slot was free in time).", "result"),
		duration: r.Histogram("render_duration_seconds", "How long drawing a diagram takes, in its own process, by result; busy is not timed.",
			[]float64{.05, .1, .25, .5, 1, 2.5, 5, 10, 30, 60}, "result"),
		busy: r.Gauge("render_slots_busy", "Diagrams being drawn now, of render_slots at once.").WithLabelValues(),
	}
	r.Gauge("render_slots", "Diagrams that can be drawn at once: half the CPUs, at least one.").WithLabelValues().Set(float64(cap(s.slots)))
	for _, v := range []string{renderSuccess, renderBadSource, renderTimeout, renderTooLarge, renderFailed, renderBusy} {
		m.renders.WithLabelValues(v)
	}
	s.metrics = m
	s.api.Handle("GET /_kigumi/metrics", r.Handler())
}

// rendered counts a render that started at start and ended with result.
func (m *d2Metrics) rendered(ctx context.Context, result string, start time.Time) {
	m.renders.WithLabelValues(result).Inc()
	if result != renderBusy {
		metrics.Observe(ctx, m.duration.WithLabelValues(result), time.Since(start).Seconds())
	}
}
