package workflowruns

import (
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"
)

// TestRunMetrics: runs are counted by the contract's words, a skipped run
// apart and untimed, an unknown trigger as other, an unfinished status not
// at all.
func TestRunMetrics(t *testing.T) {
	before := func(v string) float64 { return testutil.ToFloat64(runsFinished.WithLabelValues(v)) }
	ok, skipped, cancelled := before("succeeded"), before("skipped"), before("cancelled")
	RunFinished(StatusSucceeded, false, 3*time.Second)
	RunFinished(StatusCancelled, true, time.Second)
	RunFinished(StatusRunning, false, time.Second)
	if before("succeeded") != ok+1 || before("skipped") != skipped+1 || before("cancelled") != cancelled {
		t.Errorf("finished: succeeded %v, skipped %v, cancelled %v", before("succeeded")-ok, before("skipped")-skipped, before("cancelled")-cancelled)
	}
	// Only the results' series, made at init; only succeeded timed.
	if n := testutil.CollectAndCount(runsFinished); n != len(results) {
		t.Errorf("%d finished series, want %d: an unfinished status was counted", n, len(results))
	}
	if n := testutil.CollectAndCount(runDuration); n != 1 {
		t.Errorf("%d duration series, want succeeded's only", n)
	}
	other := testutil.ToFloat64(runsStarted.WithLabelValues(TriggerOther))
	RunStarted("cron")
	if testutil.ToFloat64(runsStarted.WithLabelValues(TriggerOther)) != other+1 {
		t.Error("an unknown trigger is not other")
	}
	SetActive(map[Status]int{StatusRunning: 2})
	if testutil.ToFloat64(runsActive.WithLabelValues(StatusRunning)) != 2 || testutil.ToFloat64(runsActive.WithLabelValues(StatusQueued)) != 0 {
		t.Error("active")
	}
}
