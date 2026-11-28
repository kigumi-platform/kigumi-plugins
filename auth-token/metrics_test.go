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
	missing, extra := metrics.Undocumented(newRig(t).s.metrics, string(readme))
	if len(missing)+len(extra) > 0 {
		t.Errorf("README.md: no row for %v; a row but no metric for %v", missing, extra)
	}
}

// TestTokenMetrics: authentications are counted by result, tokens made
// and ended as it happens, and the tokens in force as they change and
// expire.
func TestTokenMetrics(t *testing.T) {
	g := newRig(t)
	tok, id := g.create(alice, `{"name":"ci","expiresInDays":1}`)
	tok2, _ := g.create(alice, `{"name":"deploy","expiresInDays":30}`)
	g.authenticate("Bearer " + tok)
	g.authenticate("Bearer " + badChecksum(tok))
	g.authenticate("Basic abc")
	if rec := g.do("DELETE", "/api/tokens/tokens/"+id, "", &alice, nil); rec.Code != 204 {
		t.Fatalf("revoke: %d", rec.Code)
	}
	g.authenticate("Bearer " + tok)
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
		`auth_token_authentications_total{result="success"} 1`,
		`auth_token_authentications_total{result="ended"} 1`,
		`auth_token_authentications_total{result="none"} 2`,
		`auth_token_tokens_created_total{owner="user"} 2`,
		`auth_token_tokens_ended_total{reason="revoked"} 1`,
		`auth_token_tokens_active{owner="user"} 1`,
	)
	if strings.Contains(scrape(), `reason="expired"`) {
		t.Error("expiring counted as an ending")
	}
	g.now = g.now.Add(31 * 24 * 60 * 60 * 1e9) // tok2 expired
	g.s.store.sweep()
	has(scrape(), `auth_token_tokens_active{owner="user"} 0`)
	_ = tok2
}
