package metrics

import (
	"fmt"
	"slices"
)

// Reserved are the names of the SDK's own metrics, which every plugin may
// serve, sorted. Each is in one of the shared families of core's
// spec/metrics, whose prefixes New refuses, so no plugin's own metric is
// ever one of them: the plugin workflow would make
// workflow_runs_started_total, which workflowruns serves. MustRegisterSDK
// refuses a name not listed here, and the SDK's README test ties this list
// to what the packages register.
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
	"store_lease_held",
	"store_operation_duration_seconds",
	"store_operation_failures_total",
	"store_schema_version",
	"store_up",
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

// mustBeReserved panics unless name is in Reserved: an SDK metric is
// listed there before it is registered.
func mustBeReserved(name string) {
	if _, ok := slices.BinarySearch(Reserved, name); !ok {
		panic(fmt.Sprintf("metrics: the SDK's metric %s is not in metrics.Reserved", name))
	}
}
