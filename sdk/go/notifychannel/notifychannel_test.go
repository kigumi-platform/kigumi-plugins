package notifychannel

import (
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"
)

// TestCounted: each result is counted, a send timed, and an unknown result
// is a retry.
func TestCounted(t *testing.T) {
	n := func(r Result) float64 { return testutil.ToFloat64(deliveries.WithLabelValues(r)) }
	sent, retry := n(Sent), n(Retry)
	Sending(time.Now(), Sent)
	Delivered("nonsense")
	if n(Sent) != sent+1 || n(Retry) != retry+1 {
		t.Errorf("sent %v, retry %v", n(Sent)-sent, n(Retry)-retry)
	}
	if testutil.CollectAndCount(sendTime) != 1 {
		t.Error("the send is not timed, or more than it")
	}
	if testutil.CollectAndCount(deliveries) != len(Results) {
		t.Error("a result not in Results was made")
	}
}
