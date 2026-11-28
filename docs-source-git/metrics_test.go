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
	f := newForge(t)
	missing, extra := metrics.Undocumented(newTestServer(t, f, `{"allowed": [{"host": "*"}]}`).metrics.reg, string(readme))
	if len(missing)+len(extra) > 0 {
		t.Errorf("README.md: no row for %v; a row but no metric for %v", missing, extra)
	}
}

// TestFetchMetrics: a clone is counted a success, a repository not there
// by the contract's error, and the clones kept are served.
func TestFetchMetrics(t *testing.T) {
	f := newForge(t)
	f.repo("org/docs", docsFiles)
	s := newTestServer(t, f, `{"allowed": [{"host": `+jsonString(f.host)+`}]}`)
	tree(t, s, f.source("org/docs", "site"))
	tree(t, s, f.source("org/missing", ""))
	rec := httptest.NewRecorder()
	s.metrics.reg.Handler().ServeHTTP(rec, httptest.NewRequest("GET", "/", nil))
	for _, want := range []string{
		`docs_source_git_fetches_total{result="success"} 1`,
		`docs_source_git_fetches_total{result="source_not_found"} 1`,
		`docs_source_git_fetch_duration_seconds_count 2`,
		`docs_source_git_clones 2`,
	} {
		if !strings.Contains(rec.Body.String(), "\n"+want+"\n") {
			t.Errorf("metrics lack %s:\n%s", want, rec.Body)
		}
	}
}
