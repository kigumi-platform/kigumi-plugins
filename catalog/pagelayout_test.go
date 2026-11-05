package main

import (
	"encoding/json"
	"strings"
	"testing"
)

func pageRefs(items []item) string {
	var out []string
	for _, it := range items {
		switch {
		case it.Heading != "":
			out = append(out, "#"+it.Heading)
		case it.Size != "":
			out = append(out, it.Ref+":"+it.Size)
		default:
			out = append(out, it.Ref)
		}
	}
	return strings.Join(out, " ")
}

func TestLayoutConfig(t *testing.T) {
	ok := `{"entityPage": {"layouts": [
	  {"name": "apis", "match": {"kinds": ["api"]},
	   "tabs": ["docs/definition", {"ref": "catalog/relations", "title": "Consumers"}],
	   "cards": ["catalog/metadata", {"heading": "Operations"}, {"ref": "argo/*", "size": "full"}],
	   "others": "hide", "hide": ["argo/old"]},
	  {"name": "default", "cards": ["catalog/*"], "hide": ["catalog/dependencies"]}
	]}}`
	c, err := parseConfig([]byte(ok))
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Layouts) != 2 || c.Layouts[0].Tabs[1].Title != "Consumers" || c.Layouts[0].Cards[1].Heading != "Operations" {
		t.Fatalf("%+v", c.Layouts)
	}

	for name, tt := range map[string]struct{ layouts, want string }{
		"no name":            {`[{"cards": []}]`, "layouts[0].name"},
		"name twice":         {`[{"name": "a", "match": {"kinds": ["api"]}}, {"name": "a"}]`, "used twice"},
		"unreachable":        {`[{"name": "a"}, {"name": "b"}]`, "layout b: can never be used, layout a before it"},
		"others":             {`[{"name": "a", "others": "show"}]`, "must be append or hide"},
		"bad ref":            {`[{"name": "a", "cards": ["argo"]}]`, "want <plugin>/<id>"},
		"unknown catalog":    {`[{"name": "a", "cards": ["catalog/nope"]}]`, "not one of the catalog's (catalog/metadata"},
		"catalog tab card":   {`[{"name": "a", "cards": ["catalog/relations"]}]`, "not one of the catalog's"},
		"twice":              {`[{"name": "a", "cards": ["argo/x", "argo/x"]}]`, "listed twice"},
		"size":               {`[{"name": "a", "cards": [{"ref": "argo/x", "size": "huge"}]}]`, "size must be small"},
		"tab size":           {`[{"name": "a", "tabs": [{"ref": "argo/x", "size": "full"}]}]`, "tabs have no size"},
		"tab heading":        {`[{"name": "a", "tabs": [{"heading": "X"}]}]`, "tabs have no headings"},
		"heading and ref":    {`[{"name": "a", "cards": [{"heading": "X", "ref": "argo/x"}]}]`, "only a heading"},
		"wildcard title":     {`[{"name": "a", "cards": [{"ref": "argo/*", "title": "X"}]}]`, "names one tab or card"},
		"long title":         {`[{"name": "a", "cards": [{"ref": "argo/x", "title": "` + strings.Repeat("x", 41) + `"}]}]`, "longer than 40"},
		"unknown item field": {`[{"name": "a", "cards": [{"ref": "argo/x", "width": 3}]}]`, "unknown field"},
		"bad hide":           {`[{"name": "a", "hide": ["catalog/nope"]}]`, "hide: catalog/nope"},
	} {
		_, err := parseConfig([]byte(`{"entityPage": {"layouts": ` + tt.layouts + `}}`))
		if err == nil || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("%s: %v, want %q", name, err, tt.want)
		}
	}
}

func TestArrange(t *testing.T) {
	avail := []item{
		{Ref: "catalog/metadata", Size: "medium"},
		{Ref: "argo/status", Size: "medium"},
		{Ref: "argo/history", Size: "small"},
		{Ref: "docs/summary", Size: "large"},
		{Ref: "catalog/spec", Size: "full"},
	}
	entries := func(s string) []layoutItem {
		var out []layoutItem
		if err := json.Unmarshal([]byte(s), &out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	for name, tt := range map[string]struct {
		entries, others string
		hide            []string
		want            string
	}{
		"nothing listed keeps the default": {`[]`, "", nil,
			"catalog/metadata:medium argo/status:medium argo/history:small docs/summary:large catalog/spec:full"},
		"listed first, others after": {`["docs/summary", {"ref": "catalog/metadata", "size": "small"}]`, "", nil,
			"docs/summary:large catalog/metadata:small argo/status:medium argo/history:small catalog/spec:full"},
		"others hidden": {`["argo/history", "catalog/spec"]`, "hide", nil,
			"argo/history:small catalog/spec:full"},
		"wildcard, an explicit ref keeps its place": {`[{"ref": "argo/*", "size": "full"}, "docs/summary", {"ref": "argo/history", "size": "small"}]`, "hide", nil,
			"argo/status:full docs/summary:large argo/history:small"},
		"hidden never shows": {`["argo/status"]`, "", []string{"argo/status", "catalog/*"},
			"argo/history:small docs/summary:large"},
		"missing refs are skipped": {`["ghost/x", "docs/summary"]`, "hide", nil, "docs/summary:large"},
		"headings without cards dropped": {`[{"heading": "A"}, {"heading": "B"}, "argo/status", {"heading": "C"}, "ghost/x"]`, "hide", nil,
			"#B argo/status:medium"},
	} {
		if got := pageRefs(arrange(avail, entries(tt.entries), tt.others, tt.hide)); got != tt.want {
			t.Errorf("%s:\n got %s\nwant %s", name, got, tt.want)
		}
	}
}

func TestDefaultItems(t *testing.T) {
	tabs, cards := defaultItems([]*extension{
		{Plugin: "argo", ID: "status", Placement: "card"},
		{Plugin: "docs", ID: "definition", Placement: "tab"},
		{Plugin: "docs", ID: "summary", Placement: "card", Size: "full"},
	})
	if got := pageRefs(tabs); got != "catalog/relations catalog/dependencies docs/definition" {
		t.Errorf("tabs %s", got)
	}
	if got := pageRefs(cards); got != "catalog/metadata:medium argo/status:medium docs/summary:full catalog/related:full catalog/spec:full" {
		t.Errorf("cards %s", got)
	}
}

func TestEntityPageLayout(t *testing.T) {
	s, c := extServer(t)
	c.set(func(c *extCore) {
		c.answers["argo"] = strings.Replace(argoExtensions, `"kit": true}`, `"kit": true, "size": "small"}`, 1)
	})
	cfg, err := parseConfig([]byte(`{"entityPage": {"layouts": [
	  {"name": "apis", "match": {"kinds": ["api"]},
	   "tabs": [{"ref": "docs/definition", "title": "API"}, "catalog/relations"], "hide": ["catalog/dependencies"]},
	  {"name": "components", "match": {"kinds": ["component"]},
	   "cards": [{"heading": "Operations"}, {"ref": "argo/status", "title": "Deploy state"}, {"heading": "About"}, "catalog/metadata"],
	   "others": "hide"}
	]}}`))
	if err != nil {
		t.Fatal(err)
	}
	s.layouts.Store(&cfg.Layouts)
	body := func(t *testing.T, path string, code int) string {
		t.Helper()
		rec := get(s, path, "X-Kigumi-Identity", "user-token")
		if rec.Code != code {
			t.Fatalf("%s: %d", path, rec.Code)
		}
		return rec.Body.String()
	}

	t.Run("tabs in the layout's order, with its titles", func(t *testing.T) {
		b := body(t, "/catalog/api/ext/bank-api", 200)
		api := strings.Index(b, `<a href="/catalog/api/ext/bank-api/-/docs/definition">API</a>`)
		rel := strings.Index(b, `<a href="/catalog/api/ext/bank-api/relations">Relations</a>`)
		if api < 0 || rel < api || strings.Contains(b, "/dependencies") {
			t.Errorf("tabs: definition %d, relations %d\n%s", api, rel, b)
		}
	})
	t.Run("a hidden tab is not found", func(t *testing.T) {
		body(t, "/catalog/api/ext/bank-api/dependencies", 404)
		body(t, "/catalog/api/ext/bank-api/relations", 200)
		b := body(t, "/catalog/api/ext/bank-api/-/docs/definition", 200)
		if !strings.Contains(b, `aria-current="page">API</a>`) || !strings.Contains(b, `data-title="API"`) {
			t.Error("renamed tab")
		}
	})
	t.Run("cards in the layout's order, sizes and headings", func(t *testing.T) {
		b := body(t, "/catalog/component/default/payments", 200)
		want := []string{
			`<h2 class="cards-heading">Operations</h2>`,
			`<section class="card card-small" aria-label="Deploy state">`,
			`<h2>Deploy state</h2>`,
			`data-title="Deploy state"`,
			`<h2 class="cards-heading">About</h2>`,
			`<section class="card card-medium" aria-label="Metadata">`,
		}
		at := 0
		for _, w := range want {
			i := strings.Index(b[at:], w)
			if i < 0 {
				t.Fatalf("missing %q after %d", w, at)
			}
			at += i
		}
		if strings.Contains(b, "<h2>Spec</h2>") || strings.Contains(b, "<h2>Relations</h2>") {
			t.Error("others shown")
		}
	})
	t.Run("entities no layout matches get the default", func(t *testing.T) {
		s.layouts.Store(&[]pageLayout{})
		b := body(t, "/catalog/component/default/payments", 200)
		at := 0
		for _, w := range []string{`aria-label="Metadata"`, `<section class="card card-small" aria-label="Argo status">`, `aria-label="Relations"`, `aria-label="Spec"`} {
			i := strings.Index(b[at:], w)
			if i < 0 {
				t.Fatalf("missing %q after %d", w, at)
			}
			at += i
		}
	})
}
