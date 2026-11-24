package main

import (
	"context"
	"os"
	"strings"
	"testing"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/metrics"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/tracing"
)

// TestMetricsDocumented: every metric the plugin serves has a row in the
// README, and every row a metric.
func TestMetricsDocumented(t *testing.T) {
	readme, err := os.ReadFile("README.md")
	if err != nil {
		t.Fatal(err)
	}
	reg := newServer(testToken).metrics
	// What main's tracing.Setup adds to it, also while tracing is off.
	shutdown, err := tracing.Setup(context.Background(), tracing.Options{Metrics: reg, Getenv: func(string) string { return "" }})
	if err != nil {
		t.Fatal(err)
	}
	defer shutdown(context.Background())
	missing, extra := metrics.Undocumented(reg, string(readme))
	if len(missing)+len(extra) > 0 {
		t.Errorf("README.md: no row for %v; a row but no metric for %v", missing, extra)
	}
}

// TestSearchMetrics: suggest, lookup and queryEntities are timed and their
// items counted; a refused one is not.
func TestSearchMetrics(t *testing.T) {
	s, _ := authzServer(t, pickerFixture, "")
	suggest(t, s, "?q=pay")
	lookup(s, "user:default/asmith", "user:default/nobody")
	queryOK(t, s, "tok", `{"q":"pay"}`)
	query(s, "tok", `{"limit":0}`)
	rec := call(s, "GET", "/_kigumi/metrics", "", testToken)
	for _, want := range []string{
		`catalog_search_duration_seconds_count{op="suggest"} 1`,
		`catalog_search_duration_seconds_count{op="lookup"} 1`,
		`catalog_search_duration_seconds_count{op="query"} 1`,
		`catalog_search_results_sum{op="lookup"} 2`,
		`catalog_search_results_sum{op="query"} 5`,
	} {
		if !strings.Contains(rec.Body.String(), "\n"+want+"\n") {
			t.Errorf("metrics lack %s:\n%s", want, rec.Body)
		}
	}
}
