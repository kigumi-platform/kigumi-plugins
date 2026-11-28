package main

import (
	"context"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/metrics"
)

// gitMetrics count the clones and fetches of the repository, across
// configs; see initMetrics.
type gitMetrics struct {
	reg      *metrics.Registry
	fetches  *prometheus.CounterVec
	duration prometheus.Observer
	lastOK   prometheus.Gauge
}

// initMetrics makes the plugin's metrics, served at /_kigumi/metrics and
// listed in the README.
func (s *server) initMetrics() {
	r := metrics.New(defaultPluginName)
	s.metrics = &gitMetrics{reg: r,
		fetches: r.Counter("fetches_total", "Clones and fetches of the repository, by result: success or error.", "result"),
		duration: r.Histogram("fetch_duration_seconds", "How long a clone or fetch takes, failed ones included.",
			[]float64{.1, .25, .5, 1, 2.5, 5, 10, 30, 60, 120}).WithLabelValues(),
		lastOK: r.Gauge("last_fetch_success_timestamp_seconds", "When the repository was last cloned or fetched well, as Unix seconds; 0 before; how stale the catalog's documents from it can be.").WithLabelValues(),
	}
	for _, v := range []string{"success", "error"} {
		s.metrics.fetches.WithLabelValues(v)
	}
	s.api.Handle("GET /_kigumi/metrics", r.Handler())
}

// fetched counts a clone or fetch that started at start and failed with
// err, or not.
func (m *gitMetrics) fetched(ctx context.Context, start time.Time, err error) {
	if m == nil {
		return
	}
	metrics.Observe(ctx, m.duration, time.Since(start).Seconds())
	if err != nil {
		m.fetches.WithLabelValues("error").Inc()
		return
	}
	m.fetches.WithLabelValues("success").Inc()
	m.lastOK.SetToCurrentTime()
}
