package main

import (
	"context"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/metrics"
)

// calendarMetrics are what the plugin counts; see initMetrics.
type calendarMetrics struct {
	reg     *metrics.Registry
	asks    *prometheus.CounterVec
	askDur  *prometheus.HistogramVec
	dropped *prometheus.CounterVec
	lookups *prometheus.CounterVec
}

// The results of a cache lookup.
const (
	lookupHit    = "hit"    // a fresh answer kept
	lookupShared = "shared" // waited for the same ask, in flight
	lookupMiss   = "miss"   // asked the source
	lookupBypass = "bypass" // asked, the cache being full of fresh answers
)

// initMetrics makes the plugin's metrics, served at /_kigumi/metrics and
// listed in the README.
func (s *server) initMetrics() {
	r := metrics.New(defaultPluginName)
	m := &calendarMetrics{reg: r,
		asks: r.Counter("source_requests_total", "Asks of a calendar source for its events, the cache missed, by source (this plugin's own Schedules too) and result: ok or error.", "source", "result"),
		askDur: r.Histogram("source_request_duration_seconds", "How long a calendar source takes to answer, by source.",
			[]float64{.005, .01, .025, .05, .1, .25, .5, 1, 2.5, 5, 10}, "source"),
		dropped: r.Counter("source_items_dropped_total", "Layers and events a source answered that calendar-source.v1 does not allow, left out, by source.", "source"),
		lookups: r.Counter("cache_lookups_total", "Lookups of a source's answer, by result: hit, shared (the same ask in flight), miss or bypass (the cache full).", "result"),
	}
	for _, v := range []string{lookupHit, lookupShared, lookupMiss, lookupBypass} {
		m.lookups.WithLabelValues(v)
	}
	s.metrics, s.cache.metrics = m, m
	s.mux.Handle("GET /_kigumi/metrics", r.Handler())
}

// asked counts an ask of source that started at start and failed with
// err, or not, leaving dropped out.
func (m *calendarMetrics) asked(ctx context.Context, source string, start time.Time, err error, dropped int) {
	metrics.Observe(ctx, m.askDur.WithLabelValues(source), time.Since(start).Seconds())
	result := "ok"
	if err != nil {
		result = "error"
	}
	m.asks.WithLabelValues(source, result).Inc()
	if dropped > 0 {
		m.dropped.WithLabelValues(source).Add(float64(dropped))
	}
}

// looked counts a cache lookup; nil counts nothing.
func (m *calendarMetrics) looked(result string) {
	if m != nil {
		m.lookups.WithLabelValues(result).Inc()
	}
}
