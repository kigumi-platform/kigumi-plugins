package main

import (
	"errors"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/metrics"
)

// gitMetrics count the clones and fetches; see initMetrics.
type gitMetrics struct {
	reg      *metrics.Registry
	fetches  *prometheus.CounterVec
	duration prometheus.Observer
	clones   prometheus.Gauge
}

// fetchResults are a fetch's results: success, or the contract's error it
// answers (classify), or error for anything else, such as the disk.
var fetchResults = []string{"success", "source_not_found", "source_unreachable", "error"}

// initMetrics makes the plugin's metrics, served at /_kigumi/metrics and
// listed in the README.
func (s *server) initMetrics() {
	r := metrics.New(defaultPluginName)
	m := &gitMetrics{reg: r,
		fetches: r.Counter("fetches_total", "Clones and fetches of a repository, by result: success, source_not_found, source_unreachable or error.", "result"),
		duration: r.Histogram("fetch_duration_seconds", "How long a clone or fetch takes, failed ones included.",
			[]float64{.1, .25, .5, 1, 2.5, 5, 10, 30, 60, 120}).WithLabelValues(),
		clones: r.Gauge("clones", "Repositories and refs kept cloned now; at most 100, the least used dropped past it.").WithLabelValues(),
	}
	for _, v := range fetchResults {
		m.fetches.WithLabelValues(v)
	}
	s.metrics, s.repos.metrics = m, m
	s.api.Handle("GET /_kigumi/metrics", r.Handler())
}

// fetched counts a clone or fetch that started at start and failed with
// err, or not.
func (m *gitMetrics) fetched(start time.Time, err error) {
	if m == nil {
		return
	}
	m.duration.Observe(time.Since(start).Seconds())
	result := "success"
	var se *srcError
	switch {
	case errors.As(err, &se):
		result = se.code
	case err != nil:
		result = "error"
	}
	m.fetches.WithLabelValues(result).Inc()
}
