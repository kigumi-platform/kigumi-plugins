package main

import (
	"errors"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/metrics"
)

type secretsMetrics struct {
	reg      *metrics.Registry
	stores   *prometheus.GaugeVec
	secrets  *prometheus.GaugeVec
	requests *prometheus.CounterVec
	duration *prometheus.HistogramVec
	told     *prometheus.CounterVec
}

func newMetrics() *secretsMetrics {
	r := metrics.New(defaultPluginName)
	return &secretsMetrics{reg: r,
		stores:   r.Gauge("stores", "SecretStores in the catalog, by connection and how each was when last checked.", "connection", "state"),
		secrets:  r.Gauge("named", "Secrets that entities name, by the store's connection and how each was when last checked.", "connection", "state"),
		requests: r.Counter("store_requests_total", "Calls to the plugins that connect backends, by connection, what they asked and how they ended.", "connection", "operation", "result"),
		duration: r.Histogram("store_request_duration_seconds", "How long those calls took.", []float64{.005, .01, .025, .05, .1, .25, .5, 1, 2.5, 5, 10}, "connection", "operation"),
		told:     r.Counter("notifications_total", "Notifications to the owners of stores, by topic and how they ended.", "topic", "result"),
	}
}

func (m *secretsMetrics) observe(conn, op string, err error, d time.Duration) {
	var nr *notReady
	var le *limited
	var br *badRequest
	res := "failed"
	switch {
	case err == nil:
		res = "ok"
	case errors.As(err, &nr):
		res = "not_ready"
	case errors.As(err, &le):
		res = "limited"
	case errors.As(err, &br):
		res = "refused"
	}
	m.requests.WithLabelValues(conn, op, res).Inc()
	m.duration.WithLabelValues(conn, op).Observe(d.Seconds())
}
