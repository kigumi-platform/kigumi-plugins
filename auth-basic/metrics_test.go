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
	missing, extra := metrics.Undocumented(newTestEnv(t).s.metrics, string(readme))
	if len(missing)+len(extra) > 0 {
		t.Errorf("README.md: no row for %v; a row but no metric for %v", missing, extra)
	}
}

// TestPasswordMetrics: each check is counted by result, a lockout by what
// it locks, and a locked sign-in is not checked.
func TestPasswordMetrics(t *testing.T) {
	env := newTestEnv(t)
	env.fakeCore()
	for range 5 {
		env.login("alice", "wrong-password", "L1", nil)
	}
	env.login("alice", "wonderland1", "L1", nil)
	env.login("nobody", "whatever1", "L1", nil)
	text := env.do("GET", "/_kigumi/metrics", "", nil).Body.String()
	for _, want := range []string{
		`auth_basic_password_checks_total{result="wrong_password"} 5`,
		`auth_basic_password_checks_total{result="locked"} 1`,
		`auth_basic_password_checks_total{result="unknown_user"} 1`,
		`auth_basic_password_checks_total{result="success"} 0`,
		`auth_basic_lockouts_total{by="user"} 1`,
	} {
		if !strings.Contains(text, "\n"+want+"\n") {
			t.Errorf("metrics lack %s:\n%s", want, text)
		}
	}
}
