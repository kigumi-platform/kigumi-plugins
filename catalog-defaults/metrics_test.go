package main

import (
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
	missing, extra := metrics.Undocumented(newHarness(t).s.metrics.reg, string(readme))
	if len(missing)+len(extra) > 0 {
		t.Errorf("README.md: no row for %v; a row but no metric for %v", missing, extra)
	}
}

// TestDefaultsMetrics: a request is counted by mode, with its entities and
// the fields filled in.
func TestDefaultsMetrics(t *testing.T) {
	h := newHarness(t)
	r := defaultRule("kigumi-system", "life", []any{"component"}, map[string]any{"spec": map[string]any{"lifecycle": "production"}}, nil)
	h.defaults("check", []map[string]any{r}, comp("default", "a", "service"), comp("default", "b", "service"))
	text := h.call("GET", "/_kigumi/metrics", "").Body.String()
	for _, want := range []string{
		`(?m)^catalog_defaults_requests_total\{mode="check"\} 1$`,
		`(?m)^catalog_defaults_entities_total\{mode="check"\} 2$`,
		`(?m)^catalog_defaults_fields_filled_total\{mode="check"\} 2$`,
		`(?m)^catalog_defaults_when_errors_total\{mode="check"\} 0$`,
		`(?m)^catalog_defaults_request_duration_seconds_count\{mode="check"\} 1$`,
	} {
		if !regexp.MustCompile(want).MatchString(text) {
			t.Errorf("nothing matches %s:\n%s", want, text)
		}
	}
}
