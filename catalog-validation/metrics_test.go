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
	missing, extra := metrics.Undocumented(newHarness(t).s.metrics.reg, string(readme))
	if len(missing)+len(extra) > 0 {
		t.Errorf("README.md: no row for %v; a row but no metric for %v", missing, extra)
	}
}

// TestValidationMetrics: a request is counted by mode with its entities
// and problems, each rule checked by result, and the rules by state.
func TestValidationMetrics(t *testing.T) {
	h := newHarness(t)
	bad := validationRule("kigumi-system", "broken", []any{"component"}, "this is not CEL (", "x", nil)
	h.cat.set(needsEnv, bad)
	h.validate("load", comp("default", "nowhere", "service", ""), comp("default", "lib", "library", ""))
	text := h.call("GET", "/_kigumi/metrics", "").Body.String()
	for _, want := range []string{
		`catalog_validation_validations_total{mode="load"} 1`,
		`catalog_validation_entities_validated_total{mode="load"} 2`,
		`catalog_validation_problems_total{mode="load",severity="error"} 1`,
		`catalog_validation_rule_evaluations_total{result="fail"} 1`,
		`catalog_validation_rules{state="applied"} 1`,
		`catalog_validation_rules{state="invalid"} 1`,
		`catalog_validation_validation_duration_seconds_count{mode="load"} 1`,
	} {
		if !strings.Contains(text, "\n"+want+"\n") {
			t.Errorf("metrics lack %s:\n%s", want, text)
		}
	}
}
