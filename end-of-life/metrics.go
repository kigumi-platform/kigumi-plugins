package main

import (
	"slices"

	"github.com/prometheus/client_golang/prometheus"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/metrics"
)

// eolMetrics are what the plugin counts; see initMetrics.
type eolMetrics struct {
	reg         *metrics.Registry
	dateReads   *prometheus.CounterVec
	checked     prometheus.Gauge
	software    prometheus.Gauge
	rules       *prometheus.GaugeVec
	validations *prometheus.CounterVec
	problems    *prometheus.CounterVec
}

// initMetrics makes the plugin's metrics, served at /_kigumi/metrics and
// listed in the README.
func (s *server) initMetrics() {
	r := metrics.New(defaultPluginName)
	m := &eolMetrics{
		reg:         r,
		dateReads:   r.Counter("date_reads_total", "Reads of the public dates from their source, by result: new, unchanged, refused (they look incomplete) or error.", "result"),
		checked:     r.Gauge("dates_checked_timestamp_seconds", "When the source of the public dates last answered that these are the newest.").WithLabelValues(),
		software:    r.Gauge("dates_software", "Kinds of software the public dates have.").WithLabelValues(),
		rules:       r.Gauge("software_supports", "SoftwareSupport entities the catalog has, by state: applied, or invalid (not applied until fixed).", "state"),
		validations: r.Counter("validations_total", "entity-validator.v1 validate requests with a SoftwareSupport, by mode: load (the catalog, as it loads) or check (a proposed change).", "mode"),
		problems:    r.Counter("problems_total", "Problems found, by mode and severity: error or warning.", "mode", "severity"),
	}
	for _, x := range []string{"new", "unchanged", "refused", "error"} {
		m.dateReads.WithLabelValues(x)
	}
	for _, mode := range []string{"load", "check"} {
		m.validations.WithLabelValues(mode)
		for _, sev := range []string{"error", "warning"} {
			m.problems.WithLabelValues(mode, sev)
		}
	}
	s.metrics = m
	s.api.Handle("GET /_kigumi/metrics", r.Handler())
}

func (m *eolMetrics) dates(r *datesRow) {
	m.checked.Set(float64(r.checked))
	m.software.Set(float64(r.products))
}

// read counts what the catalog has.
func (m *eolMetrics) read(rs *rules) {
	invalid := 0
	for _, fs := range rs.findings {
		if slices.ContainsFunc(fs, func(f finding) bool { return !f.warning }) {
			invalid++
		}
	}
	m.rules.WithLabelValues("applied").Set(float64(len(rs.inOrder)))
	m.rules.WithLabelValues("invalid").Set(float64(invalid))
}

func (m *eolMetrics) validated(mode string, ps []problem) {
	m.validations.WithLabelValues(mode).Inc()
	for _, p := range ps {
		m.problems.WithLabelValues(mode, p.Severity).Inc()
	}
}
