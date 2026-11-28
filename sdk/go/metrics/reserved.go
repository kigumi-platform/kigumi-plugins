package metrics

import (
	"fmt"
	"slices"
	"strings"
)

// Reserved are the names of the SDK's own metrics, which every plugin may
// serve, sorted. A plugin's prefix that starts any of them could make one
// of its metrics a name the SDK's packages serve, so New refuses it: the
// plugin workflow would make workflow_runs_started_total, which
// workflowruns serves. MustRegisterSDK refuses a name not listed here, and
// the SDK's README test ties this list to what the packages register.
var Reserved = []string{
	"controller_reconcile_duration_seconds",
	"controller_reconcile_panics_total",
	"controller_reconcile_total",
	"http_client_request_duration_seconds",
	"informer_events_total",
	"informer_last_sync_timestamp_seconds",
	"informer_lists_total",
	"informer_watching",
	"notify_channel_deliveries_total",
	"notify_channel_send_duration_seconds",
	"tracing_spans_exported_total",
	"tracing_spans_failed_total",
	"workflow_run_duration_seconds",
	"workflow_runs_active",
	"workflow_runs_finished_total",
	"workflow_runs_started_total",
	"workqueue_adds_total",
	"workqueue_depth",
	"workqueue_queue_duration_seconds",
	"workqueue_retries_total",
}

// reservedPrefixes are whole families that are not the SDK's but that a
// scrape carries anyway: core's own Go runtime and process metrics, the
// Prometheus client's and the scraper's.
var reservedPrefixes = []string{"go_", "process_", "promhttp_", "scrape_"}

// reservedBy answers the reserved name or family prefix starts, if any.
func reservedBy(prefix string) (string, bool) {
	for _, p := range reservedPrefixes {
		if strings.HasPrefix(prefix, p) {
			return p + "*", true
		}
	}
	for _, n := range Reserved {
		if strings.HasPrefix(n, prefix) {
			return n, true
		}
	}
	return "", false
}

// mustBeReserved panics unless name is in Reserved: an SDK metric is
// listed there before it is registered.
func mustBeReserved(name string) {
	if _, ok := slices.BinarySearch(Reserved, name); !ok {
		panic(fmt.Sprintf("metrics: the SDK's metric %s is not in metrics.Reserved", name))
	}
}
