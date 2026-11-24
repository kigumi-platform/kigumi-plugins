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

// metricsHave fails unless the plugin's /_kigumi/metrics has every line.
func (wd *world) metricsHave(t *testing.T, lines ...string) {
	t.Helper()
	rec := wd.call("GET", "/_kigumi/metrics", "", "")
	for _, l := range lines {
		if !strings.Contains(rec.Body.String(), "\n"+l+"\n") {
			t.Errorf("metrics lack %s:\n%s", l, rec.Body)
		}
	}
}
