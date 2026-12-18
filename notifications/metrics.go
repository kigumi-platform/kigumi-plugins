package main

import (
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/metrics"
)

// The results of a delivery attempt.
const (
	attemptSent   = "sent"
	attemptRetry  = "retry"  // to be tried again
	attemptFailed = "failed" // for good: the channel refused it, or out of attempts
)

// hubMetrics are what the hub counts; see initMetrics.
type hubMetrics struct {
	reg      *metrics.Registry
	received *prometheus.CounterVec
	inbox    *prometheus.CounterVec
	held     *prometheus.CounterVec
	attempts *prometheus.CounterVec
	latency  *prometheus.HistogramVec
	pending  *prometheus.GaugeVec
	oldest   *prometheus.GaugeVec
	// healthNotices counts platform health notices, by state.
	healthNotices *prometheus.CounterVec
}

// initMetrics makes the plugin's metrics, served at /_kigumi/metrics and
// listed in the README.
func (s *server) initMetrics() {
	r := metrics.New(defaultPluginName)
	s.metrics = &hubMetrics{reg: r,
		received: r.Counter("received_total", "Notifications plugins sent through notify.v1, by source plugin and severity.", "source", "severity"),
		inbox:    r.Counter("inbox_items_total", "Inbox items made, one for each person a notification reached in kigumi, by severity.", "severity"),
		held:     r.Counter("deliveries_held_total", "Deliveries a silence or a group's mute held back, by channel and by: silence or mute.", "channel", "by"),
		attempts: r.Counter("delivery_attempts_total", "Tries to hand a delivery to its channel, by channel and result: sent, retry or failed (for good, a delivery that could not be addressed included).", "channel", "result"),
		latency: r.Histogram("delivery_latency_seconds", "From a notification sent to its delivery sent, retries included, by channel.",
			[]float64{.1, .5, 1, 2.5, 5, 10, 30, 60, 300, 900, 3600, 4 * 3600}, "channel"),
		pending:       r.Gauge("deliveries_pending", "Deliveries waiting to be sent or tried again now, by channel.", "channel"),
		oldest:        r.Gauge("delivery_oldest_pending_seconds", "How long the oldest delivery waiting has waited, by channel; 0 with none waiting.", "channel"),
		healthNotices: r.Counter("platform_health_notices_total", "Platform health notices sent, each to the people of one or more routes, by state: problem, reminder or resolved.", "state"),
	}
	s.mux.Handle("GET /_kigumi/metrics", r.Handler())
}

// countQueue sets the waiting deliveries' gauges, each time the worker
// looks for those due.
func (s *server) countQueue(now time.Time) {
	m := s.metrics
	n, oldest := s.deliveries.pending()
	m.pending.Reset()
	m.oldest.Reset()
	for ch, c := range n {
		m.pending.WithLabelValues(ch).Set(float64(c))
		if o, ok := oldest[ch]; ok {
			m.oldest.WithLabelValues(ch).Set(max(0, now.Sub(o).Seconds()))
		} else {
			m.oldest.WithLabelValues(ch).Set(0)
		}
	}
}

// pending answers how many deliveries wait on each channel the record has
// deliveries of, 0 for one with none waiting, and since when the oldest of
// each channel with some has.
func (l *deliveryLog) pending() (map[string]int, map[string]time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	n, oldest := map[string]int{}, map[string]time.Time{}
	for _, d := range l.list {
		if d.Status != statusPending {
			n[d.Channel] += 0
			continue
		}
		n[d.Channel]++
		if o, ok := oldest[d.Channel]; !ok || d.Created.Before(o) {
			oldest[d.Channel] = d.Created
		}
	}
	return n, oldest
}
