// Package metrics serves a plugin's Prometheus metrics at GET
// /_kigumi/metrics, which core adds to its own, labelled with the plugin's
// name, when the plugin's manifest says metrics: true. A plugin keeps one
// Registry, named after it, makes its metrics with it and serves it:
//
//	s.metrics = metrics.New("workflows")
//	s.gateAnswers = s.metrics.Counter("gate_answers_total", "Run gate answers, by reason.", "reason")
//	s.mux.Handle("GET /_kigumi/metrics", s.metrics.Handler())
//
// Names start with the plugin's default name, as workflows_gate_answers_total,
// never kigumi_, which is core's; one binary running as several plugins
// keeps its names, and core's plugin label tells them apart. Keep labels
// bounded, such as a reason, never a user, an entity or a run. List every
// metric in the plugin's README and tie it with Undocumented in a test.
package metrics

import (
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

var (
	nameRE   = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)
	pluginRE = regexp.MustCompile(`^[a-z][a-z0-9-]*$`)
)

// Registry is a plugin's metrics. Its methods panic on a name or label
// core would drop or rename, as they are fixed in the code; it is safe for
// concurrent use.
type Registry struct {
	prefix string
	reg    *prometheus.Registry

	mu    sync.Mutex
	names []string
}

// New returns the registry of the plugin with this default name, such as
// workflows or workflow-dagu, whose metrics are named workflows_... and
// workflow_dagu_....
func New(plugin string) *Registry {
	if !pluginRE.MatchString(plugin) {
		panic(fmt.Sprintf("metrics: plugin name %q is not lower-case words joined by -", plugin))
	}
	prefix := strings.ReplaceAll(plugin, "-", "_") + "_"
	if strings.HasPrefix(prefix, "kigumi_") {
		panic(fmt.Sprintf("metrics: names starting kigumi_ are core's, so plugin %q cannot use its name", plugin))
	}
	return &Registry{prefix: prefix, reg: prometheus.NewRegistry()}
}

// Name is the full name of the plugin's metric name: the plugin's name, _
// and name.
func (r *Registry) Name(name string) string {
	if !nameRE.MatchString(name) || strings.Contains(name, "__") {
		panic(fmt.Sprintf("metrics: name %q is not lower-case words joined by _", name))
	}
	return r.prefix + name
}

// Counter registers a counter, with these labels, named after the plugin.
func (r *Registry) Counter(name, help string, labels ...string) *prometheus.CounterVec {
	c := prometheus.NewCounterVec(prometheus.CounterOpts{Name: r.add(name, labels), Help: help}, labels)
	r.reg.MustRegister(c)
	return c
}

// Gauge registers a gauge, with these labels, named after the plugin.
func (r *Registry) Gauge(name, help string, labels ...string) *prometheus.GaugeVec {
	g := prometheus.NewGaugeVec(prometheus.GaugeOpts{Name: r.add(name, labels), Help: help}, labels)
	r.reg.MustRegister(g)
	return g
}

// Histogram registers a histogram, with these buckets (nil for
// prometheus.DefBuckets) and labels, named after the plugin.
func (r *Registry) Histogram(name, help string, buckets []float64, labels ...string) *prometheus.HistogramVec {
	h := prometheus.NewHistogramVec(prometheus.HistogramOpts{Name: r.add(name, labels), Help: help, Buckets: buckets}, labels)
	r.reg.MustRegister(h)
	return h
}

// add checks a metric's name and labels and keeps its full name.
func (r *Registry) add(name string, labels []string) string {
	full := r.Name(name)
	for _, l := range labels {
		if !nameRE.MatchString(l) || l == "plugin" || l == "exported_plugin" {
			panic(fmt.Sprintf("metrics: %s: label %q is not lower-case words joined by _, or is core's", full, l))
		}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.names = append(r.names, full)
	return full
}

// Names are the full names of the metrics registered, sorted.
func (r *Registry) Names() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Sorted(slices.Values(r.names))
}

// Handler serves the metrics in the Prometheus text format, for GET
// /_kigumi/metrics. Core reads it at most 2 seconds, so the metrics hold
// what is counted already, never what has to be worked out then.
func (r *Registry) Handler() http.Handler {
	return promhttp.HandlerFor(r.reg, promhttp.HandlerOpts{})
}

// rowRE is a row of a README's metrics table.
var rowRE = regexp.MustCompile("(?m)^\\| `([a-z][a-z0-9_]*)` \\|")

// Undocumented compares the metrics registered with the rows of a README's
// tables that start with a metric's name in backticks: missing are
// metrics without a row, extra rows of the plugin's prefix without a
// metric. A test of the plugin fails on either, so the README lists what
// the plugin serves.
func Undocumented(r *Registry, readme string) (missing, extra []string) {
	rows := map[string]bool{}
	for _, m := range rowRE.FindAllStringSubmatch(readme, -1) {
		if strings.HasPrefix(m[1], r.prefix) {
			rows[m[1]] = true
		}
	}
	for _, n := range r.Names() {
		if !rows[n] {
			missing = append(missing, n)
		}
		delete(rows, n)
	}
	for n := range rows {
		extra = append(extra, n)
	}
	slices.Sort(extra)
	return missing, extra
}
