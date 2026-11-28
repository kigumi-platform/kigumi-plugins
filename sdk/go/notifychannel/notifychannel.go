// Package notifychannel holds what every notify-channel.v1 channel counts
// the same way: its deliveries, by result, and how long sending takes, so
// one query covers email, webhooks and any channel to come, told apart by
// core's plugin label.
package notifychannel

import (
	"context"
	"slices"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/metrics"
)

// Result is how a delivery ended, as the channel answered it.
type Result = string

const (
	// Sent: the channel's end took it.
	Sent Result = "sent"
	// Duplicate: sent before, on a try whose answer was lost; not sent again.
	Duplicate Result = "duplicate"
	// RateLimited: over the channel's limit, to be tried again.
	RateLimited Result = "rate_limited"
	// Retry: it could not be sent now, or is being sent already, to be
	// tried again.
	Retry Result = "retry"
	// Rejected: the channel's end refused it, never to be tried again.
	Rejected Result = "rejected"
)

// Results are every result, in this order.
var Results = []Result{Sent, Duplicate, RateLimited, Retry, Rejected}

var (
	deliveries = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "notify_channel_deliveries_total",
		Help: "Deliveries the channel was asked to make, by result: sent, duplicate, rate_limited, retry or rejected.",
	}, []string{"result"})
	sendTime = prometheus.NewHistogramVec(prometheus.HistogramOpts{
		Name:    "notify_channel_send_duration_seconds",
		Help:    "How long sending takes, to the mail server, webhook or other end, by result: sent, rate_limited (the end said 429), retry or rejected.",
		Buckets: []float64{.01, .05, .1, .25, .5, 1, 2.5, 5, 10, 30},
	}, []string{"result"})
)

func init() {
	metrics.MustRegisterSDK(deliveries, sendTime)
	for _, r := range Results {
		deliveries.WithLabelValues(r)
	}
}

// Delivered counts a delivery that ended with r without being sent: a
// duplicate, one rate limited, or one being sent already (Retry).
func Delivered(r Result) {
	if !slices.Contains(Results, r) {
		r = Retry
	}
	deliveries.WithLabelValues(r).Inc()
}

// SendingContext counts a delivery sent to the channel's end from start,
// which ended with r: Sent, RateLimited (the end said so), Retry or
// Rejected. ctx is the delivery request's, whose trace its time carries as
// an exemplar.
func SendingContext(ctx context.Context, start time.Time, r Result) {
	Delivered(r)
	metrics.Observe(ctx, sendTime.WithLabelValues(r), time.Since(start).Seconds())
}

// Sending is SendingContext without the request's trace.
//
// Deprecated: use SendingContext.
func Sending(start time.Time, r Result) { SendingContext(context.Background(), start, r) }
