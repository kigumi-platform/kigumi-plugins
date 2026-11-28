package main

import (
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
	s, _ := newTestServer(t)
	missing, extra := metrics.Undocumented(s.metrics.reg, string(readme))
	if len(missing)+len(extra) > 0 {
		t.Errorf("README.md: no row for %v; a row but no metric for %v", missing, extra)
	}
}

// TestFetchMetrics: a clone and a failed fetch are counted and timed, and
// the last success stays the clone's.
func TestFetchMetrics(t *testing.T) {
	dir, url := newRemote(t, map[string]string{"a.yaml": group("one")})
	s, ft := newTestServer(t)
	configure(t, s, url, "")
	os.RemoveAll(dir)
	ft.tick()
	text := call(s, "GET", "/_kigumi/metrics", "", testToken).Body.String()
	for _, want := range []string{
		`catalog_source_git_fetches_total{result="success"} 1`,
		`catalog_source_git_fetches_total{result="error"} 1`,
		`catalog_source_git_fetch_duration_seconds_count 2`,
	} {
		if !strings.Contains(text, "\n"+want+"\n") {
			t.Errorf("metrics lack %s:\n%s", want, text)
		}
	}
	if strings.Contains(text, "\ncatalog_source_git_last_fetch_success_timestamp_seconds 0\n") {
		t.Error("no last success after a clone")
	}
}
