package metrics

import (
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	specmetrics "kigumi.sadman.xyz/kigumi/spec/metrics"
)

// TestRegistry: metrics are named after the plugin and served as text.
func TestRegistry(t *testing.T) {
	r := New("workflow-dagu")
	c := r.Counter("gate_answers_total", "Answers.", "reason")
	r.Histogram("call_seconds", "Calls.", nil)
	r.Gauge("queue_depth", "Queued.")
	c.WithLabelValues("Allowed").Inc()
	if got := r.Names(); !slices.Equal(got, []string{"workflow_dagu_call_seconds", "workflow_dagu_gate_answers_total", "workflow_dagu_queue_depth"}) {
		t.Errorf("names %v", got)
	}
	rec := httptest.NewRecorder()
	r.Handler().ServeHTTP(rec, httptest.NewRequest("GET", "/_kigumi/metrics", nil))
	if rec.Code != 200 || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/plain") ||
		!strings.Contains(rec.Body.String(), `workflow_dagu_gate_answers_total{reason="Allowed"} 1`) {
		t.Errorf("%d %s %s", rec.Code, rec.Header().Get("Content-Type"), rec.Body)
	}
}

// TestRefused: what core would drop or rename panics at once.
func TestRefused(t *testing.T) {
	for name, f := range map[string]func(){
		"kigumi plugin": func() { New("kigumi-x") },
		"SDK's names":   func() { New("workflow") },
		"SDK's family":  func() { New("http") },
		"scrape's own":  func() { New("go-proxy") },
		"plugin name":   func() { New("Work_flows") },
		"name":          func() { New("w").Counter("Bad-name", "x") },
		"double _":      func() { New("w").Counter("a__b", "x") },
		"plugin label":  func() { New("w").Counter("a_total", "x", "plugin") },
		"bad label":     func() { New("w").Counter("a_total", "x", "Kind") },
		"twice":         func() { r := New("w"); r.Gauge("a", "x"); r.Gauge("a", "x") },
	} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("%s: no panic", name)
				}
			}()
			f()
		}()
	}
}

// TestUndocumented: a metric without a row, and a row without a metric.
func TestUndocumented(t *testing.T) {
	r := New("workflows")
	r.Counter("gate_answers_total", "x")
	r.Counter("gate_errors_total", "x")
	readme := "| Metric | Type |\n|---|---|\n| `workflows_gate_answers_total` | counter |\n| `workflows_gone_total` | counter |\n| `kigumi_requests_total` | counter |\n"
	missing, extra := Undocumented(r, readme)
	if !slices.Equal(missing, []string{"workflows_gate_errors_total"}) || !slices.Equal(extra, []string{"workflows_gone_total"}) {
		t.Errorf("missing %v, extra %v", missing, extra)
	}
}

// TestNotReserved: plugins whose names only look like the SDK's keep them.
func TestNotReserved(t *testing.T) {
	for _, p := range []string{"workflow-dagu", "workflows", "notify-email", "catalog", "controllers", "gopher"} {
		New(p)
	}
	if got := Prefix("workflow-dagu"); got != "workflow_dagu" {
		t.Errorf("Prefix %q", got)
	}
}

// TestReservedShared: each of the SDK's metrics is in a shared family of
// spec/metrics, which plugins may serve and whose names no plugin's own
// metric can take.
func TestReservedShared(t *testing.T) {
	for _, n := range Reserved {
		if ok, why := specmetrics.Allowed("", n); !ok {
			t.Errorf("%s is in no shared family of spec/metrics (%s)", n, why)
		}
	}
}
