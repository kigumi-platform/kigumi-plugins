package controller

import (
	"github.com/prometheus/client_golang/prometheus"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/metrics"
)

// The controllers' and queues' metrics, named as Kubernetes' are, so
// their dashboards read them: the controller's name is controller, a
// queue's name.
var (
	reconciles = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "controller_reconcile_total",
		Help: "Reconciles, by controller and result: success, requeue (a success to come again after RequeueAfter) or error (a panic included).",
	}, []string{"controller", "result"})
	reconcilePanics = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "controller_reconcile_panics_total",
		Help: "Reconciles that panicked, by controller; they count as errors too.",
	}, []string{"controller"})
	reconcileTime = prometheus.NewHistogramVec(prometheus.HistogramOpts{
		Name:    "controller_reconcile_duration_seconds",
		Help:    "How long a reconcile takes, by controller.",
		Buckets: []float64{.005, .01, .025, .05, .1, .25, .5, 1, 2.5, 5, 10, 30, 60},
	}, []string{"controller"})
	queueDepth = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Name: "workqueue_depth",
		Help: "Keys waiting in a queue now, not counting those due later, by queue.",
	}, []string{"name"})
	queueAdds = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "workqueue_adds_total",
		Help: "Keys queued, by queue; a key added while it waits counts once.",
	}, []string{"name"})
	queueRetries = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "workqueue_retries_total",
		Help: "Keys queued again after a failure, with backoff, by queue.",
	}, []string{"name"})
	queueWait = prometheus.NewHistogramVec(prometheus.HistogramOpts{
		Name:    "workqueue_queue_duration_seconds",
		Help:    "How long a key waits in a queue before a worker takes it, by queue.",
		Buckets: []float64{.001, .005, .01, .05, .1, .5, 1, 5, 10, 60, 300},
	}, []string{"name"})
)

func init() {
	metrics.MustRegisterSDK(reconciles, reconcilePanics, reconcileTime, queueDepth, queueAdds, queueRetries, queueWait)
}
