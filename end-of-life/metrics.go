package main

import (
	"slices"

	"github.com/prometheus/client_golang/prometheus"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/metrics"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/software"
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
	looks       *prometheus.CounterVec
	reads       *prometheus.CounterVec
	standing    *prometheus.GaugeVec
	images      *prometheus.GaugeVec
	waiting     *prometheus.GaugeVec
	told        *prometheus.CounterVec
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
		looks:       r.Counter("entity_looks_total", "Looks at which images a component, instance or resource runs, by result: deployed, newest (only the newest image in its registry is known), none or error.", "result"),
		reads:       r.Counter("image_reads_total", "Times a source was asked what software an image contains, by result: ok, or the source's reason.", "result"),
		standing:    r.Gauge("entities", "Components and resources by how the software they run is supported: supported, securityOnly, endingSoon, ended, noEndAnnounced or unknown. Only the replica that does the work has it.", "state"),
		images:      r.Gauge("images", "Images that run, by whether their software is known: true or false. Only the replica that does the work has it.", "known"),
		waiting:     r.Gauge("waiting", "What is due but has to wait for the next step, by what: entities or images.", "what"),
		told:        r.Counter("notifications_total", "Notifications to teams, by topic and result: sent, refused, failed (tried again) or not_installed (no notify.v1).", "topic", "result"),
	}
	for _, x := range []string{howDeployed, howNewest, "none", "error"} {
		m.looks.WithLabelValues(x)
	}
	for _, topic := range topics {
		for _, x := range []string{"sent", "refused", "failed", "not_installed"} {
			m.told.WithLabelValues(topic["id"].(string), x)
		}
	}
	m.reads.WithLabelValues("ok")
	for x := range software.Reasons {
		m.reads.WithLabelValues(string(x))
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

func (m *eolMetrics) results(v *view) {
	n := map[string]int{stateSupported: 0, stateSecurity: 0, stateSoon: 0, stateEnded: 0, stateNoEnd: 0, stateUnknown: 0}
	for _, st := range v.entities {
		if st.parent == "" {
			n[st.state]++
		}
	}
	for state, c := range n {
		m.standing.WithLabelValues(state).Set(float64(c))
	}
	m.images.WithLabelValues("true").Set(float64(v.knownImages))
	m.images.WithLabelValues("false").Set(float64(v.unknownImages))
}
