package main

import (
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"os"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"
)

// report is what a run found. Durations are milliseconds, memory is bytes.
type report struct {
	mu       sync.Mutex
	Machine  machine              `json:"machine"`
	Company  map[string]int       `json:"company"`
	Entities int64                `json:"entities"`
	Replicas int                  `json:"replicas"`
	Requests []line               `json:"requests"`
	Values   map[string]float64   `json:"values"`
	Series   map[string][]float64 `json:"series,omitempty"`
	Memory   map[string]float64   `json:"memory"` // the most each process took
	Goals    []goal               `json:"goals"`
}

type machine struct {
	CPUs       int    `json:"cpus"`
	ServerCPUs string `json:"serverCpus,omitempty"`
	MemoryMB   int64  `json:"memoryAvailableMB"`
	System     string `json:"system"`
}

// line is how long one kind of request took.
type line struct {
	Key       string             `json:"key"`
	Label     string             `json:"label"`
	Count     int                `json:"count"`
	Failed    int                `json:"failed"`
	Why       map[string]int     `json:"why,omitempty"`
	PerSecond float64            `json:"perSecond"`
	P50       float64            `json:"p50"`
	P95       float64            `json:"p95"`
	P99       float64            `json:"p99"`
	Max       float64            `json:"max"`
	CPU       map[string]float64 `json:"cpu,omitempty"` // CPUs each process kept busy
}

type goal struct {
	What string  `json:"what"`
	Got  float64 `json:"got"`
	Goal float64 `json:"goal"`
	Unit string  `json:"unit"`
	Met  bool    `json:"met"`
}

func newReport(o options, c *company, cpus string) *report {
	free, _ := available()
	return &report{Machine: machine{runtime.NumCPU(), cpus, free >> 20, runtime.GOOS + "/" + runtime.GOARCH}, Company: c.counts, Entities: c.entries, Replicas: o.replicas,
		Values: map[string]float64{}, Series: map[string][]float64{}}
}

func ms(d time.Duration) float64 { return float64(d.Microseconds()) / 1000 }

func (r *report) set(key string, d time.Duration) { r.count(key+"Ms", ms(d)) }
func (r *report) count(key string, v float64)     { r.mu.Lock(); r.Values[key] = v; r.mu.Unlock() }
func (r *report) series(key string, v float64)    { r.Series[key] = append(r.Series[key], v) }
func (r *report) goal(what string, got, g time.Duration) {
	r.Goals = append(r.Goals, goal{what, ms(got), ms(g), "ms", got > 0 && got <= g})
}
func (r *report) none(what string, got int) {
	r.Goals = append(r.Goals, goal{what, float64(got), 0, "", got == 0})
}
func (r *report) ratio(what string, got, most float64) {
	r.Goals = append(r.Goals, goal{what, got, most, "times", got <= most})
}

func (r *report) missed() (n int) {
	for _, g := range r.Goals {
		if !g.Met {
			n++
		}
	}
	return n
}

func (r *report) requests(key, label string, s *samples, over time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	d := sorted(s.took)
	if len(d) == 0 {
		return
	}
	r.Requests = append(r.Requests, line{Key: key, Label: label, Count: len(d), Failed: s.failed, Why: maps.Clone(s.why), PerSecond: float64(len(d)) / over.Seconds(),
		P50: ms(percentile(d, .5)), P95: ms(percentile(d, .95)), P99: ms(percentile(d, .99)), Max: ms(d[len(d)-1])})
}

// busy adds to key's line how many CPUs each process kept busy.
func (r *report) busy(key string, before, after map[string]float64, over time.Duration) {
	used := map[string]float64{}
	for name, v := range after {
		if u := (v - before[name]) / over.Seconds(); u >= 0.01 {
			used[name] = u
		}
	}
	for i := range r.Requests {
		if r.Requests[i].Key == key || r.Requests[i].Key == key+".people" {
			r.Requests[i].CPU = used
		}
	}
}

func (r *report) write(name string) error {
	if name == "" {
		return nil
	}
	b, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(name, append(b, '\n'), 0o644)
}

// top are the largest of m, as "name value".
func top(m map[string]float64, n int, format func(float64) string) string {
	names := slices.SortedFunc(maps.Keys(m), func(a, b string) int {
		if m[a] != m[b] {
			if m[a] > m[b] {
				return -1
			}
			return 1
		}
		return strings.Compare(a, b)
	})
	var out []string
	for _, k := range names[:min(n, len(names))] {
		out = append(out, k+" "+format(m[k]))
	}
	return strings.Join(out, ", ")
}

// amount is v with its unit, as people read it.
func amount(v float64, unit string) string {
	switch {
	case unit == "ms":
		return span(time.Duration(v * float64(time.Millisecond)))
	case unit == "":
		return fmt.Sprintf("%.0f", v)
	}
	return fmt.Sprintf("%.4g %s", v, unit)
}

// span is d as people read it: 1.8 ms, 300 ms, 15.2 s.
func span(d time.Duration) string {
	v, unit := ms(d), "ms"
	if d >= time.Second {
		v, unit = d.Seconds(), "s"
	}
	digits := 0
	if d < 10*time.Millisecond || d >= time.Second {
		digits = 1
	}
	return strings.TrimSuffix(fmt.Sprintf("%.*f", digits, v), ".0") + " " + unit
}

// many is n of a thing: 1 page, 2 pages.
func many(n int, one, more string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %s", n, more)
}

func (r *report) print(w io.Writer) {
	fmt.Fprintf(w, "\n%d entities, on %d CPUs", r.Entities, r.Machine.CPUs)
	if r.Machine.ServerCPUs != "" {
		fmt.Fprintf(w, " of which kigumi and PostgreSQL had %s", r.Machine.ServerCPUs)
	}
	fmt.Fprintf(w, "\n\n%-44s %7s %6s %7s %8s %8s %8s %8s\n", "took (ms)", "count", "failed", "per sec", "half", "95 of 100", "99 of 100", "slowest")
	for _, l := range r.Requests {
		fmt.Fprintf(w, "%-44s %7d %6d %7.0f %8.0f %9.0f %9.0f %8.0f\n", l.Label, l.Count, l.Failed, l.PerSecond, l.P50, l.P95, l.P99, l.Max)
		for why, n := range l.Why {
			if !strings.HasPrefix(l.Label, " ") {
				fmt.Fprintf(w, "    failed %d times: %s\n", n, why)
			}
		}
		if len(l.CPU) > 0 {
			fmt.Fprintf(w, "    CPUs busy: %s\n", top(l.CPU, 5, func(v float64) string { return fmt.Sprintf("%.2f", v) }))
		}
	}
	fmt.Fprintln(w)
	for _, k := range slices.Sorted(maps.Keys(r.Values)) {
		fmt.Fprintf(w, "%-44s %10.0f\n", k, r.Values[k])
	}
	mb := func(v float64) string { return fmt.Sprintf("%.0f MB", v/(1<<20)) }
	total := 0.0
	for _, v := range r.Memory {
		total += v
	}
	fmt.Fprintf(w, "\nmost memory: %s in all; %s\n", mb(total), top(r.Memory, 6, mb))
	for _, k := range slices.Sorted(maps.Keys(r.Series)) {
		first, last := r.Series[k][0], r.Series[k][len(r.Series[k])-1]
		if last > 50<<20 {
			fmt.Fprintf(w, "%-44s %s, then %s\n", k, mb(first), mb(last))
		}
	}
	fmt.Fprintln(w)
	for _, g := range r.Goals {
		mark := "ok    "
		if !g.Met {
			mark = "MISSED"
		}
		fmt.Fprintf(w, "%s %s: %s (goal %s)\n", mark, g.What, amount(g.Got, g.Unit), amount(g.Goal, g.Unit))
	}
	fmt.Fprintf(w, "\n%d of %d goals met\n", len(r.Goals)-r.missed(), len(r.Goals))
}
