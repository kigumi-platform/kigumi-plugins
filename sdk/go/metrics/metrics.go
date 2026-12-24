// Package metrics serves a plugin's Prometheus metrics at GET
// /_kigumi/metrics, which core adds to its own, labelled with the plugin's
// name, when the plugin's manifest has telemetry.metrics. A plugin keeps one
// Registry, named after it, makes its metrics with it and serves it:
//
//	s.metrics = metrics.New("workflows")
//	s.gateAnswers = s.metrics.Counter("gate_answers_total", "Run gate answers, by reason.", "reason")
//	s.mux.Handle("GET /_kigumi/metrics", s.metrics.Handler())
//	// and in the manifest:
//	"telemetry": map[string]any{"metrics": map[string]any{"prefix": metrics.Prefix("workflows")}}
//
// Names start with the plugin's default name, as workflows_gate_answers_total,
// never kigumi_, which is core's; one binary running as several plugins
// keeps its names, and core's plugin label tells them apart. Keep labels
// bounded, such as a reason, never a user, an entity or a run. List every
// metric in the plugin's README and tie it with Undocumented in a test.
//
// The SDK's own packages keep metrics of their own: the
// controller's (controller_*, workqueue_*), the informer's (informer_*),
// the HTTP client's (http_client_*) and tracing's (tracing_*). They are
// named the same in every plugin, with no prefix, so one query covers every
// plugin by core's plugin label, and they are listed once, in the SDK's
// README. Every Handler serves them; a plugin with no metrics of its own
// serves Handler. They are listed in Reserved, each in a shared family of
// core's spec/metrics, and New refuses a plugin name whose metrics could
// be named as one of those families' or a reserved family's, such as
// kigumi_ or go_.
//
// The manifest says Prefix of the plugin's default name in
// telemetry.metrics.prefix, which plugintest checks: core drops a metric
// that does not start with it and is in no shared family.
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

	specmetrics "kigumi.sadman.xyz/kigumi/spec/metrics"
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
	return &Registry{prefix: Prefix(plugin) + "_", reg: prometheus.NewRegistry()}
}

// Prefix is what starts the names of the registry New(plugin) makes,
// before _, for the manifest's telemetry.metrics.prefix: so the plugin keeps its
// names when it runs under another, as core checks the names it serves
// against it. It panics as New does on a name that cannot have one.
func Prefix(plugin string) string {
	if !pluginRE.MatchString(plugin) {
		panic(fmt.Sprintf("metrics: plugin name %q is not lower-case words joined by -", plugin))
	}
	prefix := specmetrics.Prefix(plugin, "")
	if err := specmetrics.CheckPrefix(prefix); err != nil {
		panic(fmt.Sprintf("metrics: plugin %q: %v", plugin, err))
	}
	return prefix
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

// GaugeFunc registers a gauge, without labels, whose value fn answers each
// time the metrics are read: for what is kept elsewhere, such as a queue's
// depth. fn must be quick and safe to call from any goroutine.
func (r *Registry) GaugeFunc(name, help string, fn func() float64) {
	r.reg.MustRegister(prometheus.NewGaugeFunc(prometheus.GaugeOpts{Name: r.add(name, nil), Help: help}, fn))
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

// Handler serves the metrics in the Prometheus text format, the SDK's
// with them, for GET /_kigumi/metrics. Core reads it at most 2 seconds, so
// the metrics hold what is counted already, never what has to be worked
// out then.
func (r *Registry) Handler() http.Handler {
	return promhttp.HandlerFor(prometheus.Gatherers{r.reg, sdk}, promhttp.HandlerOpts{})
}

// sdk holds the SDK's own metrics.
var sdk = prometheus.NewRegistry()

// SDKNames are the names of the SDK's metrics, sorted, for the SDK's
// README test.
func SDKNames() []string {
	collectors.Lock()
	defer collectors.Unlock()
	return namesOf(collectors.list)
}

// namesOf are the sorted names of the metrics cs describe.
func namesOf(cs []prometheus.Collector) []string {
	ch := make(chan *prometheus.Desc)
	go func() {
		for _, c := range cs {
			c.Describe(ch)
		}
		close(ch)
	}()
	var names []string
	for d := range ch {
		if m := descName.FindStringSubmatch(d.String()); m != nil {
			names = append(names, m[1])
		}
	}
	slices.Sort(names)
	return slices.Compact(names)
}

var descName = regexp.MustCompile(`fqName: "([^"]+)"`)

// collectors are what MustRegisterSDK registered, for SDKNames.
var collectors struct {
	sync.Mutex
	list []prometheus.Collector
}

// MustRegisterSDK registers cs among the SDK's metrics, for the SDK's own
// packages.
func MustRegisterSDK(cs ...prometheus.Collector) {
	for _, n := range namesOf(cs) {
		mustBeReserved(n)
	}
	sdk.MustRegister(cs...)
	collectors.Lock()
	collectors.list = append(collectors.list, cs...)
	collectors.Unlock()
}

// Handler serves the SDK's metrics alone, for a plugin with none of its
// own.
func Handler() http.Handler { return promhttp.HandlerFor(sdk, promhttp.HandlerOpts{}) }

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
