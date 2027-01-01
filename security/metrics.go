package main

import (
	"slices"

	"github.com/prometheus/client_golang/prometheus"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/findings"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/metrics"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/running"
)

// securityMetrics are what the plugin counts; see initMetrics.
type securityMetrics struct {
	reg         *metrics.Registry
	listReads   *prometheus.CounterVec
	checked     *prometheus.GaugeVec
	entries     *prometheus.GaugeVec
	looks       *prometheus.CounterVec
	sourceReads *prometheus.CounterVec
	open        *prometheus.GaugeVec
	late        *prometheus.GaugeVec
	images      *prometheus.GaugeVec
	waiting     *prometheus.GaugeVec
	decided     *prometheus.GaugeVec
	applied     *prometheus.GaugeVec
	validations *prometheus.CounterVec
	told        *prometheus.CounterVec
}

// initMetrics makes the plugin's metrics, served at /_kigumi/metrics and
// listed in the README.
func (s *server) initMetrics() {
	r := metrics.New(defaultPluginName)
	m := &securityMetrics{
		reg:         r,
		listReads:   r.Counter("list_reads_total", "Reads of a public list from its source, by list (kev or epss) and result: new, unchanged, refused (it looks incomplete) or error.", "list", "result"),
		checked:     r.Gauge("list_checked_timestamp_seconds", "When the source of a public list last answered that this is the newest.", "list"),
		entries:     r.Gauge("list_entries", "Vulnerabilities a public list has.", "list"),
		looks:       r.Counter("entity_looks_total", "Looks at which images a component, instance or resource runs, by result: deployed, newest (only the newest image in its registry is known), none or error.", "result"),
		sourceReads: r.Counter("source_reads_total", "Images and entities a source was asked about, by source and result: ok, or the source's reason.", "source", "result"),
		open:        r.Gauge("open_problems", "Open problems of all components, resources and repositories, by level: fixNow, fixSoon, plan or later. One that several have counts for each. Only the replica that does the work has it.", "level"),
		late:        r.Gauge("late_problems", "Those of them past their due date. Only the replica that does the work has it."),
		images:      r.Gauge("images", "Images that run, by whether a source has a scan of them: true or false. Only the replica that does the work has it.", "scanned"),
		decided:     r.Gauge("decided_problems", "Problems that don't count because somebody decided so, by where: acceptance (a RiskAcceptance) or tool. Only the replica that does the work has it.", "by"),
		applied:     r.Gauge("acceptances", "RiskAcceptances that are applied. Only the replica that does the work has it."),
		validations: r.Counter("validations_total", "entity-validator.v1 validate requests with a RiskAcceptance, by mode: load (the catalog, as it loads) or check (a proposed change).", "mode"),
		told:        r.Counter("notifications_total", "Notifications to teams, by topic and result: sent, refused, failed (tried again) or not_installed (no notify.v1).", "topic", "result"),
		waiting:     r.Gauge("waiting", "What is due but has to wait for the next step, by what: entities, subjects (images and entities to ask sources about), places (whose dates to bring up to date) or standings.", "what"),
	}
	for _, x := range []string{running.Deployed, running.Newest, "none", "error"} {
		m.looks.WithLabelValues(x)
	}
	for _, mode := range []string{"load", "check"} {
		m.validations.WithLabelValues(mode)
	}
	for _, topic := range topics {
		for _, x := range []string{"sent", "refused", "failed", "not_installed"} {
			m.told.WithLabelValues(topic["id"].(string), x)
		}
	}
	for _, name := range listNames {
		for _, x := range []string{"new", "unchanged", "refused", "error"} {
			m.listReads.WithLabelValues(name, x)
		}
	}
	s.metrics = m
	s.api.Handle("GET /_kigumi/metrics", r.Handler())
}

// forget drops what only the replica that works has.
func (m *securityMetrics) forget() {
	for _, g := range []*prometheus.GaugeVec{m.open, m.late, m.images, m.waiting, m.decided, m.applied} {
		g.Reset()
	}
}

func (m *securityMetrics) results(have records, today day) {
	var n counts
	late := 0
	images := map[string]bool{}
	for _, k := range have.entities {
		for _, u := range k.uses {
			if p := u.Pinned(); p != "" {
				images[p] = false
				if s := have.subjects[p]; s != nil {
					for _, a := range s.answers {
						for _, sc := range a.Scans {
							images[p] = images[p] || slices.Contains(sc.Kinds, findings.Vulnerability)
						}
					}
				}
			}
		}
		if k.standing == nil || k.parent != "" {
			continue
		}
		n.FixNow += k.standing.FixNow
		n.FixSoon += k.standing.FixSoon
		n.Plan += k.standing.Plan
		n.Later += k.standing.Later
		n.Accepted += k.standing.Accepted
		n.InTools += k.standing.InTools
		l, _ := k.standing.late(today)
		late += l
	}
	for l, c := range map[level]int{fixNow: n.FixNow, fixSoon: n.FixSoon, plan: n.Plan, later: n.Later} {
		m.open.WithLabelValues(l.String()).Set(float64(c))
	}
	m.decided.WithLabelValues("acceptance").Set(float64(n.Accepted))
	m.decided.WithLabelValues("tool").Set(float64(n.InTools))
	m.late.WithLabelValues().Set(float64(late))
	scanned := 0
	for _, ok := range images {
		if ok {
			scanned++
		}
	}
	m.images.WithLabelValues("true").Set(float64(scanned))
	m.images.WithLabelValues("false").Set(float64(len(images) - scanned))
}
