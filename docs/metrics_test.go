package main

import (
	"net/http/httptest"
	"os"
	"regexp"
	"testing"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/metrics"
)

// TestMetricsDocumented: every metric the plugin serves has a row in the
// README, and every row a metric.
func TestMetricsDocumented(t *testing.T) {
	readme, err := os.ReadFile("README.md")
	if err != nil {
		t.Fatal(err)
	}
	missing, extra := metrics.Undocumented(newWorld(t).s.metrics.reg, string(readme))
	if len(missing)+len(extra) > 0 {
		t.Errorf("README.md: no row for %v; a row but no metric for %v", missing, extra)
	}
}

// TestDocsMetrics: a sweep asks the sources and indexes the docs, a
// second finds them unchanged, and searches are timed.
func TestDocsMetrics(t *testing.T) {
	wd := newWorld(t)
	for range 2 {
		if _, err := wd.s.sweep(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	wd.get("/api/docs/search?q=onboarding")
	rec := httptest.NewRecorder()
	wd.s.metrics.reg.Handler().ServeHTTP(rec, httptest.NewRequest("GET", "/", nil))
	for _, want := range []string{
		`(?m)^docs_source_requests_total\{op="tree",provider="[^"]+",result="ok"\} [1-9]`,
		`(?m)^docs_source_requests_total\{op="tree",provider="[^"]+",result="unchanged"\} [1-9]`,
		`(?m)^docs_source_requests_total\{op="file",provider="[^"]+",result="ok"\} [1-9]`,
		`(?m)^docs_index_runs_total\{result="indexed"\} [1-9]`,
		`(?m)^docs_index_runs_total\{result="unchanged"\} [1-9]`,
		`(?m)^docs_index\{what="docs"\} [1-9]`,
		`(?m)^docs_index\{what="full"\} 0$`,
		`(?m)^docs_search_duration_seconds_count 1$`,
		`(?m)^docs_search_results_sum [1-9]`,
	} {
		if !regexp.MustCompile(want).MatchString(rec.Body.String()) {
			t.Errorf("nothing matches %s:\n%s", want, rec.Body)
		}
	}
}
