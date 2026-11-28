package main

import (
	"os"
	"strings"
	"testing"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/metrics"
)

// TestMetricsDocumented: every metric the plugin serves has a row in the
// README, and every row a metric.
func TestMetricsDocumented(t *testing.T) {
	readme, err := os.ReadFile("README.md")
	if err != nil {
		t.Fatal(err)
	}
	missing, extra := metrics.Undocumented(newRig(t).s.metrics.reg, string(readme))
	if len(missing)+len(extra) > 0 {
		t.Errorf("README.md: no row for %v; a row but no metric for %v", missing, extra)
	}
}

// TestRBACMetrics: decisions are counted by result, a set applied counts
// its objects, and one rejected keeps them with its problems counted.
func TestRBACMetrics(t *testing.T) {
	r := newRig(t)
	dir := r.configure(t, map[string]string{"p.yaml": roleDoc("one") + "---\n" + roleDoc("two")}, "")
	scrape := func() string { return call(r.s, "GET", "/_kigumi/metrics", "", testToken).Body.String() }
	has := func(text string, want ...string) {
		t.Helper()
		for _, w := range want {
			if !strings.Contains(text, "\n"+w+"\n") {
				t.Errorf("metrics lack %s:\n%s", w, text)
			}
		}
	}
	authorize(r, r.token(t, "user:default/bob"), `{"checks":[{"permission":"a.b"},{"permission":"c.d"}]}`)
	has(scrape(),
		`permission_rbac_decisions_total{result="deny"} 2`,
		`permission_rbac_authorize_duration_seconds_count 1`,
		`permission_rbac_reloads_total{result="applied"} 1`,
		`permission_rbac_policy_objects{kind="role"} 2`,
		`permission_rbac_policy_problems 0`,
	)
	write(t, dir+"/p.yaml", "kind: Nope\n")
	r.s.current().loader.Reload(t.Context())
	has(scrape(),
		`permission_rbac_reloads_total{result="rejected"} 1`,
		`permission_rbac_policy_objects{kind="role"} 2`,
		`permission_rbac_policy_problems 3`, // no apiVersion, no metadata, an unknown kind
	)
	if strings.Contains(scrape(), "last_reload_success_timestamp_seconds 0\n") {
		t.Error("no load time")
	}
}
