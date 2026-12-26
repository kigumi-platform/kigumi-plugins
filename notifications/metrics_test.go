package main

import (
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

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

// TestHubMetrics: what is sent, reaches inboxes, waits and is tried is
// counted, by channel and result.
func TestHubMetrics(t *testing.T) {
	g := newRig(t)
	g.core.channels = []fakeChannel{{plugin: "notify-email", id: "email", address: "email"}}
	g.core.emails = map[string]string{alice.sub: "alice@example.com"}
	g.put("/api/notifications/preferences", `{"topics":{"auth-token/token-expiring":{"email":true}}}`, alice)
	g.core.channelStatus = http.StatusServiceUnavailable
	g.send("auth-token", expiringTo(`"user:default/alice"`))
	g.now = g.now.Add(time.Minute)
	g.s.countQueue(t.Context(), g.now)
	scrape := func() string { return g.do("GET", "/_kigumi/metrics", "", nil, nil).Body.String() }
	has := func(text string, want ...string) {
		t.Helper()
		for _, w := range want {
			if !strings.Contains(text, "\n"+w+"\n") {
				t.Errorf("metrics lack %s:\n%s", w, text)
			}
		}
	}
	has(scrape(),
		`notifications_received_total{severity="warning",source="auth-token"} 1`,
		`notifications_inbox_items_total{severity="warning"} 1`,
		`notifications_deliveries_pending{channel="email"} 1`,
		`notifications_delivery_oldest_pending_seconds{channel="email"} 60`,
	)
	g.work()
	g.core.channelStatus = 0
	g.now = g.now.Add(time.Hour)
	g.work()
	g.s.countQueue(t.Context(), g.now)
	text := scrape()
	has(text,
		`notifications_delivery_attempts_total{channel="email",result="retry"} 1`,
		`notifications_delivery_attempts_total{channel="email",result="sent"} 1`,
		`notifications_delivery_latency_seconds_count{channel="email"} 1`,
	)
	// None waits: 0, not gone, so dashboards and alerts read 0.
	has(text,
		`notifications_deliveries_pending{channel="email"} 0`,
		`notifications_delivery_oldest_pending_seconds{channel="email"} 0`,
	)
}
