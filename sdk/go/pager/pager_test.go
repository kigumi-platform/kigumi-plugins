package pager

import (
	"encoding/json"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// The pager's words and pages are pager.js's: node answers for pager.js,
// over every page of lists up to 40 pages long and ranges across the
// thousands, and Go must answer the same.
func TestSameAsPagerJS(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	src, err := os.ReadFile("../../../ui-shell/web/pager.js")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "pager.mjs"), src, 0o600); err != nil {
		t.Fatal(err)
	}
	type itemsCase struct {
		Page, Pages int
		More        bool
	}
	type rangeCase struct {
		Start, Count, Total int
		Capped              bool
	}
	var items []itemsCase
	for pages := 1; pages <= 40; pages++ {
		for page := 1; page <= pages; page++ {
			items = append(items, itemsCase{page, pages, false}, itemsCase{page, pages, true})
		}
	}
	var ranges []rangeCase
	for _, start := range []int{0, 50, 999, 1000, 123456} {
		for _, count := range []int{0, 1, 25, 200} {
			for _, total := range []int{-1, 0, 30, 1234, 10000, 1234567} {
				ranges = append(ranges, rangeCase{start, count, total, false}, rangeCase{start, count, total, true})
			}
		}
	}
	in, _ := json.Marshal(map[string]any{"items": items, "ranges": ranges})
	script := `
import { pageItems, rangeText, SIZES } from "./pager.mjs";
const input = JSON.parse(process.argv[2]);
console.log(JSON.stringify({
  sizes: SIZES,
  items: input.items.map((c) => pageItems(c.Page, c.Pages, c.More).map((x) => (x === "gap" ? 0 : x))),
  ranges: input.ranges.map((c) => rangeText({ start: c.Start, count: c.Count, total: c.Total < 0 ? undefined : c.Total, capped: c.Capped })),
}));
`
	if err := os.WriteFile(filepath.Join(dir, "t.mjs"), []byte(script), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(node, "t.mjs", string(in))
	cmd.Dir = dir
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("node: %v", err)
	}
	var js struct {
		Sizes  []int
		Items  [][]int
		Ranges []string
	}
	if err := json.Unmarshal(out, &js); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(js.Sizes, Sizes) {
		t.Errorf("Sizes %v, pager.js SIZES %v", Sizes, js.Sizes)
	}
	for i, c := range items {
		if got := Items(c.Page, c.Pages, c.More); !slices.Equal(got, js.Items[i]) {
			t.Errorf("Items(%d, %d, %v) = %v, pager.js %v", c.Page, c.Pages, c.More, got, js.Items[i])
		}
	}
	for i, c := range ranges {
		if got := RangeText(c.Start, c.Count, c.Total, c.Capped); got != js.Ranges[i] {
			t.Errorf("RangeText(%+v) = %q, pager.js %q", c, got, js.Ranges[i])
		}
	}
}

func TestParse(t *testing.T) {
	for q, want := range map[string][2]int{
		"":                  {1, 50},
		"page=3":            {3, 50},
		"page=0":            {1, 50},
		"page=x&limit=100":  {1, 100},
		"page=2&limit=7":    {2, 50},
		"page=-4&limit=200": {1, 200},
	} {
		v, _ := url.ParseQuery(q)
		if p, s := Parse(v, 50); p != want[0] || s != want[1] {
			t.Errorf("Parse(%q) = %d, %d; want %v", q, p, s, want)
		}
	}
}

// Links keep the filters, leave out the defaults, and the markup holds
// what pager.js draws: the range, the pages, the current one marked, ‹ off
// on the first page.
func TestHTML(t *testing.T) {
	q := url.Values{"kind": {"Component"}, "page": {"9"}, "limit": {"100"}, "q": {"a&b"}}
	p := Pager{Page: 1, Size: 50, DefaultSize: 50, Total: 307, Count: 50, Query: q, Path: "/catalog/", Label: "Pages of entities"}
	if got := p.Href(1); got != "/catalog/?kind=Component&q=a%26b" {
		t.Errorf("Href(1) = %s", got)
	}
	if got := p.Href(3); got != "/catalog/?kind=Component&page=3&q=a%26b" {
		t.Errorf("Href(3) = %s", got)
	}
	p.Size = 100
	if got := p.Href(2); got != "/catalog/?kind=Component&limit=100&page=2&q=a%26b" {
		t.Errorf("Href(2) with size 100 = %s", got)
	}
	p.Size = 50
	h := string(p.HTML())
	for _, want := range []string{
		`<nav class="k-pager" aria-label="Pages of entities">`,
		`Showing 1–50 of 307`,
		`<span class="k-pager-link" aria-disabled="true" aria-label="Previous page"`,
		`aria-current="page" aria-label="Page 1">1</a>`,
		`href="/catalog/?kind=Component&amp;page=7&amp;q=a%26b" aria-label="Page 7"`,
		`href="/catalog/?kind=Component&amp;page=2&amp;q=a%26b" rel="next" aria-label="Next page"`,
		`<input type="hidden" name="q" value="a&amp;b">`,
		`<option value="50" selected>50</option>`,
		`<noscript><button type="submit"`,
	} {
		if !strings.Contains(h, want) {
			t.Errorf("HTML lacks %s:\n%s", want, h)
		}
	}
	if strings.Contains(h, `name="page"`) || strings.Contains(h, `name="limit" value`) {
		t.Errorf("the Rows form keeps page or limit: %s", h)
	}
	p.Page, p.Count = 7, 7
	h = string(p.HTML())
	if !strings.Contains(h, "Showing 301–307 of 307") || !strings.Contains(h, `<span class="k-pager-link" aria-disabled="true" aria-label="Next page"`) {
		t.Errorf("last page: %s", h)
	}
	p.NoSize = true
	if strings.Contains(string(p.HTML()), "<form") {
		t.Error("NoSize still offers Rows")
	}
}
