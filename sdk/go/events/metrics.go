package events

import (
	"github.com/prometheus/client_golang/prometheus"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/metrics"
)

// The informers' metrics, by the informer's name (InformerOptions.Name).
var (
	informerLists = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "informer_lists_total",
		Help: "Lists of the owner's state, by informer, reason (start, gone: the watch's version left core's window, or resync) and result (success or error).",
	}, []string{"informer", "reason", "result"})
	informerEvents = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "informer_events_total",
		Help: "Events heard on the watch and handed on, by informer.",
	}, []string{"informer"})
	informerWatching = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Name: "informer_watching",
		Help: "1 while the informer's watch stream is open, else 0, by informer.",
	}, []string{"informer"})
	informerSynced = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Name: "informer_last_sync_timestamp_seconds",
		Help: "When the informer last listed the owner's state, as Unix seconds, by informer; how stale its cache can be.",
	}, []string{"informer"})
)

func init() {
	metrics.MustRegisterSDK(informerLists, informerEvents, informerWatching, informerSynced)
}
