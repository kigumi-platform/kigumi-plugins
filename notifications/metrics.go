package main

import (
	"context"
	"log/slog"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/metrics"
	records "kigumi.sadman.xyz/kigumi-plugins/sdk/go/store"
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

// countQueue sets the waiting deliveries' gauges.
func (s *server) countQueue(ctx context.Context, now time.Time) {
	m := s.metrics
	n, oldest, err := s.deliveries.pending(ctx)
	if err != nil {
		if ctx.Err() == nil {
			slog.Warn("cannot count the deliveries that wait", "err", err)
		}
		return
	}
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
func (l *deliveryLog) pending(ctx context.Context) (map[string]int, map[string]time.Time, error) {
	n, oldest := map[string]int{}, map[string]time.Time{}
	err := l.db.Each(ctx, `SELECT channel, sum(CASE WHEN status = 'pending' THEN 1 ELSE 0 END), coalesce(min(CASE WHEN status = 'pending' THEN created END), 0)
		FROM deliveries GROUP BY channel`, nil, func(scan func(...any) error) error {
		var (
			ch    string
			c     int
			since int64
		)
		if err := scan(&ch, &c, &since); err != nil {
			return err
		}
		if n[ch] = c; c > 0 {
			oldest[ch] = records.Time(since)
		}
		return nil
	})
	return n, oldest, err
}
