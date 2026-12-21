package workflowruns

import (
	"slices"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/metrics"
)

// Trigger is what started a run, as workflow.v1's RunInfo.trigger says.
type Trigger = string

const (
	TriggerManual   Trigger = "manual"
	TriggerSchedule Trigger = "schedule"
	TriggerRetry    Trigger = "retry"
	TriggerRerun    Trigger = "rerun"
	TriggerAPI      Trigger = "api"
	// TriggerRepository is a run a repository change started, through
	// the Workflow's spec.triggers.
	TriggerRepository Trigger = "repository"
	TriggerOther      Trigger = "other"
)

// Triggers are all of a run's triggers, in the contract's order.
var Triggers = []Trigger{TriggerManual, TriggerSchedule, TriggerRetry, TriggerRerun, TriggerAPI, TriggerRepository, TriggerOther}

// ResultSkipped is the result of a run skipped before it started: the
// contract's cancelled with the statusLabel skipped, counted apart so a
// precondition saying no is not a cancel.
const ResultSkipped = "skipped"

// The runs' metrics, the same in every engine, among the SDK's. They have
// no label for the Workflow, which would make a series for each.
var (
	runsStarted = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "workflow_runs_started_total",
		Help: "Runs the engine started, by trigger: manual, schedule, retry, rerun, api or other.",
	}, []string{"trigger"})
	runsFinished = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "workflow_runs_finished_total",
		Help: "Runs that finished, by result: succeeded, failed, cancelled or skipped.",
	}, []string{"result"})
	runDuration = prometheus.NewHistogramVec(prometheus.HistogramOpts{
		Name:    "workflow_run_duration_seconds",
		Help:    "How long a finished run took, from start to finish, by result; skipped runs are not timed.",
		Buckets: []float64{1, 5, 15, 30, 60, 120, 300, 600, 1200, 1800, 3600, 7200, 21600, 86400},
	}, []string{"result"})
	runsActive = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Name: "workflow_runs_active",
		Help: "Runs not finished now, by status: queued, waiting or running.",
	}, []string{"status"})
)

func init() {
	metrics.MustRegisterSDK(runsStarted, runsFinished, runDuration, runsActive)
	for _, t := range Triggers {
		runsStarted.WithLabelValues(t)
	}
	for _, r := range results {
		runsFinished.WithLabelValues(r)
	}
	for _, s := range active {
		runsActive.WithLabelValues(s)
	}
}

var (
	results = []string{StatusSucceeded, StatusFailed, StatusCancelled, ResultSkipped}
	active  = []Status{StatusQueued, StatusWaiting, StatusRunning}
)

// RunStarted counts a run the engine started, seen once; a trigger not
// the contract's counts as other.
func RunStarted(trigger Trigger) {
	if !slices.Contains(Triggers, trigger) {
		trigger = TriggerOther
	}
	runsStarted.WithLabelValues(trigger).Inc()
}

// RunFinished counts a run that finished, seen once, with status one of
// succeeded, failed or cancelled, skipped when it was, and how long it
// took; took 0 is not timed, nor a skipped run. A status not finished is
// not counted.
func RunFinished(status Status, skipped bool, took time.Duration) {
	result := status
	switch {
	case !slices.Contains(results, status) || status == ResultSkipped:
		return
	case skipped:
		result = ResultSkipped
	}
	runsFinished.WithLabelValues(result).Inc()
	if took > 0 && result != ResultSkipped {
		runDuration.WithLabelValues(result).Observe(took.Seconds())
	}
}

// SetActive sets how many runs are queued, waiting and running now, from
// the statuses of the runs not finished; a status missing is 0.
func SetActive(statuses map[Status]int) {
	for _, s := range active {
		runsActive.WithLabelValues(s).Set(float64(statuses[s]))
	}
}
