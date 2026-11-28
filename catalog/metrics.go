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
	s.entities = s.metrics.Gauge("entities", "Entities in the catalog now, by kind ref, such as component or policy.rbac.kigumi.", "kind")
	s.problemCount = s.metrics.Gauge("problems", "Problems the catalog shows now, its own and its validators', by severity: error or warning.", "severity")
	s.complete = s.metrics.Gauge("complete", "1 once every source and defaults provider has answered, so consumers that act on an entity being absent act; else 0.")
	s.fetches = s.metrics.Counter("source_fetches_total", "Asks of a catalog-source.v1 provider for its documents, by source and result: changed, unchanged (304) or error.", "source", "result")
	s.fetchSeconds = s.metrics.Histogram("source_fetch_duration_seconds", "How long a source takes to answer, by source.",
		[]float64{.01, .05, .1, .25, .5, 1, 2.5, 5, 10, 30}, "source")
	s.sourceUp = s.metrics.Gauge("source_up", "1 when a source's last answer was good, else 0, by source; while 0 the catalog keeps its last good documents.", "source")
	s.sourceSynced = s.metrics.Gauge("source_last_success_timestamp_seconds", "When a source last answered well, as Unix seconds, by source; how stale its documents can be.", "source")
	s.validatorRuns = s.metrics.Counter("validator_runs_total", "Asks of an entity-validator.v1 provider about every entity of its kinds, by validator and result: success or error.", "validator", "result")
	s.complete.WithLabelValues().Set(0)
	s.api.Handle("GET /_kigumi/metrics", s.metrics.Handler())
}

// searched counts a search answered with items, which took since start.
func (s *server) searched(op string, start time.Time, items int) {
	s.searchSeconds.WithLabelValues(op).Observe(time.Since(start).Seconds())
	s.searchResults.WithLabelValues(op).Observe(float64(items))
}

// countIndex sets the gauges of what x holds, with its validators'
// problems: after each index is published and each validation.
func (s *server) countIndex(x *index) {
	if x == nil {
		return
	}
	kinds := map[string]int{}
	for _, e := range x.entities {
		kinds[e.KindRef()]++
	}
	s.entities.Reset() // a kind gone is not served at its last count
	for k, n := range kinds {
		s.entities.WithLabelValues(k).Set(float64(n))
	}
	sev := map[string]int{"error": 0, "warning": 0}
	for _, p := range s.problems(x) {
		sev[p.Severity]++
	}
	for k, n := range sev {
		s.problemCount.WithLabelValues(k).Set(float64(n))
	}
	complete := 0.0
	if x.complete {
		complete = 1
	}
	s.complete.WithLabelValues().Set(complete)
}

// countSources sets the gauges of the sources core lists now, after each
// round; a source no longer listed is not served.
func (s *server) countSources(sources []*sourceState) {
	s.sourceUp.Reset()
	s.sourceSynced.Reset()
	for _, src := range sources {
		up := 0.0
		if src.err == "" && src.answered {
			up = 1
		}
		s.sourceUp.WithLabelValues(src.name).Set(up)
		if !src.lastOK.IsZero() {
			s.sourceSynced.WithLabelValues(src.name).Set(float64(src.lastOK.UnixNano()) / 1e9)
		}
	}
}
