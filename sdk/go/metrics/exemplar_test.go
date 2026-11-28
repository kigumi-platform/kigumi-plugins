package metrics

import (
	"context"
	"testing"

	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/internal/traceparent"
)

// TestObserve: a value observed in a sampled trace carries its trace_id as
// an exemplar; one in a trace not sampled, or in none, carries none.
func TestObserve(t *testing.T) {
	const trace = "4bf92f3577b34da6a3ce929d0e0e4736"
	for name, tc := range map[string]struct {
		tp   string
		want string
	}{
		"sampled":     {"00-" + trace + "-00f067aa0ba902b7-01", trace},
		"not sampled": {"00-" + trace + "-00f067aa0ba902b7-00", ""},
		"none":        {"", ""},
	} {
		h := prometheus.NewHistogram(prometheus.HistogramOpts{Name: "x_seconds", Buckets: []float64{1}})
		Observe(traceparent.With(context.Background(), tc.tp), h, 0.5)
		var m dto.Metric
		if err := h.Write(&m); err != nil {
			t.Fatal(err)
		}
		got := ""
		if ex := m.GetHistogram().GetBucket()[0].GetExemplar(); ex != nil {
			for _, l := range ex.GetLabel() {
				if l.GetName() == "trace_id" {
					got = l.GetValue()
				}
			}
		}
		if got != tc.want || m.GetHistogram().GetSampleCount() != 1 {
			t.Errorf("%s: exemplar %q, count %d; want %q, 1", name, got, m.GetHistogram().GetSampleCount(), tc.want)
		}
	}
}
