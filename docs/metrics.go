package main

import (
	"context"
	"errors"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/metrics"
)

// docsMetrics are what the plugin counts; see initMetrics.
type docsMetrics struct {
	reg       *metrics.Registry
	sources   *prometheus.CounterVec
	sourceDur *prometheus.HistogramVec
	indexed   *prometheus.CounterVec
	search    prometheus.Observer
	results   prometheus.Observer
	index     *prometheus.GaugeVec
	pages     *prometheus.GaugeVec
}

// initMetrics makes the plugin's metrics, served at /_kigumi/metrics and
// listed in the README.
func (s *server) initMetrics() {
	r := metrics.New(defaultPluginName)
	m := &docsMetrics{reg: r,
		sources: r.Counter("source_requests_total", "Asks of a docs-source.v1 provider, by provider, op (tree or file) and result: ok, unchanged (304) or the contract's error code, such as source_unreachable.", "provider", "op", "result"),
		sourceDur: r.Histogram("source_request_duration_seconds", "How long a docs source takes to answer, by provider and op.",
			[]float64{.005, .01, .025, .05, .1, .25, .5, 1, 2.5, 5, 10, 30}, "provider", "op"),
		indexed: r.Counter("index_runs_total", "Docs looked at for search, by result: indexed, unchanged (the source said so) or error.", "result"),
		search: r.Histogram("search_duration_seconds", "How long a search takes, permission checks not included.",
			[]float64{.0005, .001, .0025, .005, .01, .025, .05, .1, .25, .5, 1}).WithLabelValues(),
		results: r.Histogram("search_results", "How many pages a search finds.", []float64{0, 1, 5, 10, 20, 50}).WithLabelValues(),
		index:   r.Gauge("index", "The search index now, by what: docs (searchable), bytes (of at most index.maxSize) or full (docs left out, the index being full).", "what"),
		pages:   r.Gauge("pages", "The rendered docs kept in memory, by what: docs or bytes (of at most pages.maxSize, or one doc larger than that).", "what"),
	}
	for _, v := range []string{"indexed", "unchanged", "error"} {
		m.indexed.WithLabelValues(v)
	}
	s.metrics, s.index.metrics, s.sites.metrics = m, m, m
	s.sites.setMax(defaultPagesMax) // the gauges, from the start
	s.index.mu.Lock()
	s.index.count()
	s.index.mu.Unlock()
	s.mux.Handle("GET /_kigumi/metrics", r.Handler())
}

// sourceCodes are the error codes a source's answer is counted by; any
// other, from a provider that strays, is error, so the label stays bounded.
var sourceCodes = map[string]bool{"source_not_found": true, "source_unreachable": true, "source_unavailable": true, "capability_not_found": true}

// asked counts an ask of provider's op that started at start and ended
// unchanged or with err.
func (m *docsMetrics) asked(ctx context.Context, provider, op string, start time.Time, unchanged bool, err error) {
	metrics.Observe(ctx, m.sourceDur.WithLabelValues(provider, op), time.Since(start).Seconds())
	result := "ok"
	var se *sourceError
	switch {
	case errors.As(err, &se) && sourceCodes[se.errCode]:
		result = se.errCode
	case err != nil:
		result = "error"
	case unchanged:
		result = "unchanged"
	}
	m.sources.WithLabelValues(provider, op, result).Inc()
}

// count sets the index gauges; x.mu is held.
func (x *searchIndex) count() {
	if x.metrics == nil {
		return
	}
	x.metrics.index.WithLabelValues("docs").Set(float64(len(x.docs)))
	x.metrics.index.WithLabelValues("bytes").Set(float64(x.size))
	x.metrics.index.WithLabelValues("full").Set(float64(len(x.full)))
}
