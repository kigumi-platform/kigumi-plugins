package main

import (
	"github.com/prometheus/client_golang/prometheus"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/metrics"
)

// rbacMetrics are what the plugin counts; see initMetrics. A loader counts
// into the server's, so they hold across configs.
type rbacMetrics struct {
	reg       *metrics.Registry
	decisions *prometheus.CounterVec
	plugins   *prometheus.CounterVec
	// entityReads are the catalog entities read for checks, by result.
	entityReads *prometheus.CounterVec
	authorize   prometheus.Observer
	reloads     *prometheus.CounterVec
	objects     *prometheus.GaugeVec
	problems    prometheus.Gauge
	loaded      prometheus.Gauge
}

// initMetrics makes the plugin's metrics, served at /_kigumi/metrics and
// listed in the README.
func (s *server) initMetrics() {
	r := metrics.New(defaultPluginName)
	m := &rbacMetrics{reg: r,
		decisions: r.Counter("decisions_total", "Permission checks answered, by result: allow or deny.", "result"),
		plugins: r.Counter("plugin_decisions_total", "Permission checks answered for plugins acting for no user (plugin:default/<name>), by plugin, permission and result, to see what each plugin needs.",
			"caller", "permission", "result"),
		entityReads: r.Counter("entity_reads_total", "Catalog entities read for checks from callers outside the trust root, by result: found, missing (judged by ref alone) or error (the request answered 503).", "result"),
		authorize: r.Histogram("authorize_duration_seconds", "How long a permission.v1 authorize request takes to decide all its checks.",
			[]float64{.0001, .00025, .0005, .001, .0025, .005, .01, .025, .05, .1, .25}).WithLabelValues(),
		reloads:  r.Counter("reloads_total", "Policy reloads that found a change, by result: applied (in force now) or rejected (a problem kept the set in force before).", "result"),
		objects:  r.Gauge("policy_objects", "Policy objects in force now, by kind: role, rolebinding or policy.", "kind"),
		problems: r.Gauge("policy_problems", "Problems of the last reload; while a reload is rejected for them the set before stays in force.").WithLabelValues(),
		loaded:   r.Gauge("last_reload_success_timestamp_seconds", "When the set in force was loaded, as Unix seconds; 0 before the first.").WithLabelValues(),
	}
	for _, v := range []string{"allow", "deny"} {
		m.decisions.WithLabelValues(v)
	}
	for _, v := range []string{"found", "missing", "error"} {
		m.entityReads.WithLabelValues(v)
	}
	for _, v := range []string{"applied", "rejected"} {
		m.reloads.WithLabelValues(v)
	}
	s.metrics = m
	s.api.Handle("GET /_kigumi/metrics", r.Handler())
}

// stored counts a snapshot the loader published: applied when it holds a
// new set, rejected when it keeps the one before for its problems.
func (m *rbacMetrics) stored(snap *snapshot, applied bool) {
	if m == nil {
		return
	}
	result := "rejected"
	if applied {
		result = "applied"
	}
	m.reloads.WithLabelValues(result).Inc()
	m.problems.Set(float64(len(snap.problems)))
	if snap.set == nil {
		return
	}
	m.objects.WithLabelValues("role").Set(float64(len(snap.set.Roles)))
	m.objects.WithLabelValues("rolebinding").Set(float64(len(snap.set.Bindings)))
	m.objects.WithLabelValues("policy").Set(float64(len(snap.set.Policies)))
	m.loaded.Set(float64(snap.loadedAt.UnixNano()) / 1e9)
}
