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
	reg := newServer(testToken).metrics
	missing, extra := metrics.Undocumented(reg, string(readme))
	if len(missing)+len(extra) > 0 {
		t.Errorf("README.md: no row for %v; a row but no metric for %v", missing, extra)
	}
}

// TestSearchMetrics: suggest, lookup and queryEntities are timed and their
// items counted; a refused one is not.
func TestSearchMetrics(t *testing.T) {
	s, _ := authzServer(t, pickerFixture, "")
	suggest(t, s, "?q=pay")
	lookup(s, "user:default/asmith", "user:default/nobody")
	queryOK(t, s, "tok", `{"q":"pay"}`)
	query(s, "tok", `{"limit":0}`)
	rec := call(s, "GET", "/_kigumi/metrics", "", testToken)
	for _, want := range []string{
		`catalog_search_duration_seconds_count{op="suggest"} 1`,
		`catalog_search_duration_seconds_count{op="lookup"} 1`,
		`catalog_search_duration_seconds_count{op="query"} 1`,
		`catalog_search_results_sum{op="lookup"} 2`,
		`catalog_search_results_sum{op="query"} 5`,
		`catalog_picker_lookup_values_total{state="shown"} 1`,
		`catalog_picker_lookup_values_total{state="missing"} 1`,
		`catalog_picker_lookup_values_total{state="not_offered"} 0`,
	} {
		if !strings.Contains(rec.Body.String(), "\n"+want+"\n") {
			t.Errorf("metrics lack %s:\n%s", want, rec.Body)
		}
	}
}

// TestCatalogMetrics: what the catalog holds and how its sources answer
// are served; a failing source is down with its last success kept, and
// up again once it answers.
func TestCatalogMetrics(t *testing.T) {
	s, ft := newTestServer(t)
	twoSources(t, s)
	c := coreOf(s)
	scrape := func() string { return call(s, "GET", "/_kigumi/metrics", "", testToken).Body.String() }
	has := func(text string, want ...string) {
		t.Helper()
		for _, w := range want {
			if !strings.Contains(text, "\n"+w) {
				t.Errorf("metrics lack %s:\n%s", w, text)
			}
		}
	}
	// The gauges are set just after the index is published, catalog_complete
	// last.
	eventually(t, "index counted", func() bool { return strings.Contains(scrape(), "\ncatalog_complete 1\n") })
	has(scrape(),
		`catalog_entities{kind="component"} 2`,
		`catalog_entities{kind="group"} 1`,
		`catalog_complete 1`,
		`catalog_search_duration_seconds_count{op="suggest"} 0`, // from 0, before the first search
		`catalog_problems{severity="error"} 0`,
		`catalog_source_up{source="catalog-source-git"} 1`,
		`catalog_source_fetches_total{result="changed",source="catalog-source-git"} 1`,
		`catalog_source_fetch_duration_seconds_count{source="catalog-source-fs"} `,
		`catalog_source_last_success_timestamp_seconds{source="catalog-source-git"} `,
	)
	c.setFail("catalog-source-git", 503)
	ft.tick()
	text := scrape()
	has(text,
		`catalog_source_up{source="catalog-source-git"} 0`,
		`catalog_source_fetches_total{result="error",source="catalog-source-git"} 1`,
		`catalog_source_fetches_total{result="unchanged",source="catalog-source-fs"} 1`,
		`catalog_source_last_success_timestamp_seconds{source="catalog-source-git"} `,
		`catalog_problems{severity="error"} 1`,
	)
	c.setFail("catalog-source-git", 0)
	ft.tick()
	has(scrape(), `catalog_source_up{source="catalog-source-git"} 1`, `catalog_problems{severity="error"} 0`)
}
