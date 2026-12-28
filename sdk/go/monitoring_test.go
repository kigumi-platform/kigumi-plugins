package sdk

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// metricRow is a row of a README's metrics table: `name` | type | labels.
var metricRow = regexp.MustCompile("(?m)^\\| `([a-z][a-z0-9_]*)` \\| [a-z]+ \\| ([^|]*)\\|")

// TestMonitoringReadsPlugins: what kigumi's Prometheus rules and Grafana
// dashboard (core's monitoring/) read of the plugins' metrics is a metric
// a plugin's README or the SDK's lists, with the labels they match on.
// Core's own are checked in core.
func TestMonitoringReadsPlugins(t *testing.T) {
	out, err := exec.Command("go", "list", "-m", "-f", "{{.Dir}}", "kigumi.sadman.xyz/kigumi/spec").Output()
	if err != nil {
		t.Fatalf("finding core: %v", err)
	}
	b, err := os.ReadFile(filepath.Join(strings.TrimSpace(string(out)), "..", "monitoring", "reads.json"))
	if os.IsNotExist(err) { // a release takes spec alone, from Go's module cache
		b, err = os.ReadFile("../../../kigumi/monitoring/reads.json")
	}
	if err != nil {
		t.Fatal(err)
	}
	var reads []struct {
		Metric   string   `json:"metric"`
		Labels   []string `json:"labels"`
		External string   `json:"external"`
		Where    []string `json:"where"`
	}
	if err := json.Unmarshal(b, &reads); err != nil {
		t.Fatal(err)
	}
	readmes, _ := filepath.Glob("../../*/README.md")
	labels := map[string][]string{}
	for _, f := range append(readmes, "../README.md") {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range metricRow.FindAllStringSubmatch(string(b), -1) {
			cell := regexp.MustCompile(`\([^)]*\)`).ReplaceAllString(m[2], "")
			for _, l := range regexp.MustCompile("`([a-z_]+)`").FindAllStringSubmatch(cell, -1) {
				labels[m[1]] = append(labels[m[1]], l[1])
			}
			if _, ok := labels[m[1]]; !ok {
				labels[m[1]] = []string{}
			}
		}
	}
	if len(labels) < 50 {
		t.Fatalf("only %d metrics in the READMEs", len(labels))
	}
	for _, r := range reads {
		n := r.Metric
		if strings.HasPrefix(n, "kigumi_") || strings.HasPrefix(n, "process_") || n == "ALERTS" || r.External != "" {
			continue // core's, its process's, Prometheus's own, and the platform's, such as cAdvisor's
		}
		base, extra := n, []string{"plugin", "job", "instance"}
		if m := regexp.MustCompile(`^(.+)_(bucket|count|sum)$`).FindStringSubmatch(n); m != nil {
			if _, ok := labels[n]; !ok {
				base = m[1]
				extra = append(extra, "le")
			}
		}
		have, ok := labels[base]
		if !ok {
			t.Errorf("%s reads %s, which no plugin's README or the SDK's lists", r.Where[0], n)
			continue
		}
		for _, l := range r.Labels {
			if !slices.Contains(have, l) && !slices.Contains(extra, l) {
				t.Errorf("%s matches %s on %s, which it does not have (%v)", r.Where[0], n, l, have)
			}
		}
	}
}
