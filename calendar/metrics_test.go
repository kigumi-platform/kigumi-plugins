package main

import (
	"net/http/httptest"
	"os"
	"strings"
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
	missing, extra := metrics.Undocumented(newRig(t, "").s.metrics.reg, string(readme))
	if len(missing)+len(extra) > 0 {
		t.Errorf("README.md: no row for %v; a row but no metric for %v", missing, extra)
	}
}

// TestCalendarMetrics: asks of each source are counted by result, the
// cache by hit or miss.
func TestCalendarMetrics(t *testing.T) {
	g := newRig(t, "")
	g.withSchedules()
	g.core.sources = []*fakeSource{{name: "ops", answer: opsAnswer}, {name: "junk", answer: `not json`}}
	g.events(alice, jan)
	g.events(alice, jan)
	rec := httptest.NewRecorder()
	g.s.metrics.reg.Handler().ServeHTTP(rec, httptest.NewRequest("GET", "/", nil))
	for _, want := range []string{
		`calendar_source_requests_total{result="ok",source="ops"} 1`,
		`calendar_source_requests_total{result="ok",source="calendar"} 1`,
		`calendar_source_requests_total{result="error",source="junk"} 1`,
		`calendar_source_request_duration_seconds_count{source="ops"} 1`,
		`calendar_cache_lookups_total{result="miss"} 3`,
		`calendar_cache_lookups_total{result="hit"} 3`, // a failed answer is kept a while too
	} {
		if !strings.Contains(rec.Body.String(), "\n"+want+"\n") {
			t.Errorf("metrics lack %s:\n%s", want, rec.Body)
		}
	}
}
