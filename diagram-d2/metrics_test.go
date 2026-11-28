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
	missing, extra := metrics.Undocumented(testServer(t).metrics.reg, string(readme))
	if len(missing)+len(extra) > 0 {
		t.Errorf("README.md: no row for %v; a row but no metric for %v", missing, extra)
	}
}

// TestRenderMetrics: renders are counted and timed by result, and the
// slots in use go back to 0.
func TestRenderMetrics(t *testing.T) {
	s := testServer(t)
	call(s, "POST", "/_kigumi/cap/diagram.v1/render", `{"language": "d2", "source": "a -> b"}`)
	call(s, "POST", "/_kigumi/cap/diagram.v1/render", `{"language": "d2", "source": "a -> {"}`)
	text := call(s, "GET", "/_kigumi/metrics", "").Body.String()
	for _, want := range []string{
		`diagram_d2_renders_total{result="success"} 1`,
		`diagram_d2_renders_total{result="bad_source"} 1`,
		`diagram_d2_render_duration_seconds_count{result="success"} 1`,
		`diagram_d2_render_slots_busy 0`,
	} {
		if !strings.Contains(text, "\n"+want+"\n") {
			t.Errorf("metrics lack %s:\n%s", want, text)
		}
	}
}
