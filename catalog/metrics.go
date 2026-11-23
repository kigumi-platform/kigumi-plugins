package main

import (
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/metrics"
)

// The searches the metrics tell apart: picker.v1's suggest and lookup, and
// catalog.v1's queryEntities.
const (
	searchSuggest = "suggest"
	searchLookup  = "lookup"
	searchQuery   = "query"
)

// initMetrics makes the plugin's metrics, served at /_kigumi/metrics and
// listed in the README.
func (s *server) initMetrics() {
	s.metrics = metrics.New(defaultPluginName)
	s.searchSeconds = s.metrics.Histogram("search_duration_seconds",
		"How long a search takes to answer, permission checks included, by op: suggest, lookup (picker.v1) or query (catalog.v1 queryEntities).",
		[]float64{.001, .0025, .005, .01, .025, .05, .1, .25, .5, 1, 2.5}, "op")
	s.searchResults = s.metrics.Histogram("search_results", "How many items a search answers, by op.",
		[]float64{0, 1, 5, 10, 25, 50, 100}, "op")
	s.api.Handle("GET /_kigumi/metrics", s.metrics.Handler())
}

// searched counts a search answered with items, which took since start.
func (s *server) searched(op string, start time.Time, items int) {
	s.searchSeconds.WithLabelValues(op).Observe(time.Since(start).Seconds())
	s.searchResults.WithLabelValues(op).Observe(float64(items))
}
