package main

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/metrics"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/secretstore"
)

type vaultMetrics struct {
	reg      *metrics.Registry
	requests *prometheus.CounterVec
	duration *prometheus.HistogramVec
}

func newMetrics() *vaultMetrics {
	r := metrics.New(defaultPluginName)
	return &vaultMetrics{reg: r,
		requests: r.Counter("requests_total", "Calls to Vault, by connection, what they asked and how they ended.", "connection", "operation", "result"),
		duration: r.Histogram("request_duration_seconds", "How long calls to Vault took.", []float64{.005, .01, .025, .05, .1, .25, .5, 1, 2.5, 5, 10}, "connection", "operation"),
	}
}

func (m *vaultMetrics) observe(conn, op string, err error, d time.Duration) {
	m.requests.WithLabelValues(conn, op, result(err)).Inc()
	m.duration.WithLabelValues(conn, op).Observe(d.Seconds())
}

// result is a bounded name for how a call ended.
func result(err error) string {
	var le *secretstore.LimitedError
	switch s := status(err); {
	case err == nil:
		return "ok"
	case errors.As(err, &le):
		return "limited"
	case s == http.StatusNotFound:
		return "not_found"
	case s >= 300 && s < 500:
		return "refused"
	case errors.Is(err, context.Canceled):
		return "canceled"
	}
	return "failed"
}
