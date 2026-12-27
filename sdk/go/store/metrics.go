package store

import (
	"github.com/prometheus/client_golang/prometheus"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/metrics"
)

var (
	up = prometheus.NewGauge(prometheus.GaugeOpts{
		Name: "store_up",
		Help: "1 while the plugin's database can be used, 0 while it can't or the plugin has none.",
	})
	schemaVersion = prometheus.NewGauge(prometheus.GaugeOpts{
		Name: "store_schema_version",
		Help: "The number of the last schema change in the plugin's database.",
	})
	duration = prometheus.NewHistogramVec(prometheus.HistogramOpts{
		Name:    "store_operation_duration_seconds",
		Help:    "How long a call to the plugin's database takes, the wait for a connection included, by operation.",
		Buckets: []float64{.0005, .001, .0025, .005, .01, .025, .05, .1, .25, .5, 1, 2.5, 5, 15},
	}, []string{"operation"})
	leaseHeld = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Name: "store_lease_held",
		Help: "1 while this replica does the job only one replica does at a time, else 0, by the job's lease. Over all replicas the most is 1.",
	}, []string{"lease"})
	failures = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "store_operation_failures_total",
		Help: "Calls to the plugin's database that failed, by operation.",
	}, []string{"operation"})
)

func init() { metrics.MustRegisterSDK(up, schemaVersion, duration, failures, leaseHeld) }
