package controller

import (
	"net/http/httptest"
	"strings"
	"testing"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/metrics"
)

// TestMetricsFromZero: a controller's series are there at 0 before it
// reconciles, so an increase() alert sees the first error.
func TestMetricsFromZero(t *testing.T) {
	New("zero-test", nil, Options{})
	rec := httptest.NewRecorder()
	metrics.Handler().ServeHTTP(rec, httptest.NewRequest("GET", "/_kigumi/metrics", nil))
	for _, want := range []string{
		`controller_reconcile_total{controller="zero-test",result="error"} 0`,
		`controller_reconcile_panics_total{controller="zero-test"} 0`,
		`workqueue_retries_total{name="zero-test"} 0`,
		`workqueue_depth{name="zero-test"} 0`,
	} {
		if !strings.Contains(rec.Body.String(), want) {
			t.Errorf("no %s", want)
		}
	}
}
