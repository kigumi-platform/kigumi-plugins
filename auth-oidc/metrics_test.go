package main

import (
	"net/url"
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
	missing, extra := metrics.Undocumented(newTestEnv(t, nil).s.metrics, string(readme))
	if len(missing)+len(extra) > 0 {
		t.Errorf("README.md: no row for %v; a row but no metric for %v", missing, extra)
	}
}

// TestCallbackAndRefreshMetrics: each callback is counted once by how it
// ended, and each refresh the provider is asked by its result.
func TestCallbackAndRefreshMetrics(t *testing.T) {
	env := newTestEnv(t, map[string]any{"lookup": true})
	env.handle(nil)
	_, state := env.idp.authorize(env.startLogin("L2"), nil, nil)
	env.do("GET", "/oidc/callback?error=access_denied&state="+url.QueryEscape(state), nil)
	env.do("GET", "/oidc/callback?code=x&state=nope", nil)
	env.lookup("user:default/carol")
	env.idp.revokeAll()
	env.lookup("user:default/carol")
	env.lookup("user:default/carol") // no grant left: the provider is not asked
	text := env.do("GET", "/_kigumi/metrics", nil).Body.String()
	for _, want := range []string{
		`auth_oidc_callbacks_total{result="success"} 1`,
		`auth_oidc_callbacks_total{result="denied"} 1`,
		`auth_oidc_callbacks_total{result="idp_error"} 0`,
		`auth_oidc_callbacks_total{result="state_invalid"} 1`,
		`auth_oidc_callbacks_total{result="internal"} 0`,
		`auth_oidc_refreshes_total{result="refreshed"} 1`,
		`auth_oidc_refreshes_total{result="gone"} 1`,
	} {
		if !strings.Contains(text, "\n"+want+"\n") {
			t.Errorf("metrics lack %s:\n%s", want, text)
		}
	}
	if strings.Contains(text, `result="no_grant"`) {
		t.Error("a lookup without a grant counted as a refresh")
	}
}
