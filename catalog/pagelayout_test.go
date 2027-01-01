package main

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/entitymatch"
)

func pageRefs(items []item) string {
	var out []string
	for _, it := range items {
		switch {
		case it.Heading != "":
			out = append(out, "#"+it.Heading)
		case it.Width != "":
			out = append(out, it.Ref+":"+it.Width)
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
	   "cards": ["catalog/metadata", {"heading": "Operations"}, {"ref": "argo/*", "width": "full"}],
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
		"width":              {`[{"name": "a", "cards": [{"ref": "argo/x", "width": "huge"}]}]`, "width must be small"},
		"tab width":          {`[{"name": "a", "tabs": [{"ref": "argo/x", "width": "full"}]}]`, "tabs have no width"},
		"row in tabs":        {`[{"name": "a", "tabs": [["argo/x"]]}]`, "tabs have no rows"},
		"empty row":          {`[{"name": "a", "cards": [[]]}]`, "a row has 1 to 6 cards"},
		"row in a row":       {`[{"name": "a", "cards": [[["argo/x"]]]}]`, "not rows"},
		"heading in a row":   {`[{"name": "a", "cards": [[{"heading": "X"}]]}]`, "a row has no headings"},
		"row too wide":       {`[{"name": "a", "cards": [[{"ref": "argo/x", "width": "large"}, {"ref": "argo/y", "width": "medium"}]]}]`, "take 7 columns"},
		"no room in a row":   {`[{"name": "a", "cards": [[{"ref": "argo/x", "width": "full"}, "argo/y"]]}]`, "take 7 columns"},
		"twice across rows":  {`[{"name": "a", "cards": [["argo/x"], ["argo/x"]]}]`, "listed twice"},
		"card width":         {`[{"name": "a", "cardWidth": "wide"}]`, "cardWidth: must be small"},
		"tab heading":        {`[{"name": "a", "tabs": [{"heading": "X"}]}]`, "tabs have no headings"},
		"heading and ref":    {`[{"name": "a", "cards": [{"heading": "X", "ref": "argo/x"}]}]`, "only a heading"},
		"wildcard title":     {`[{"name": "a", "cards": [{"ref": "argo/*", "title": "X"}]}]`, "names one tab or card"},
		"long title":         {`[{"name": "a", "cards": [{"ref": "argo/x", "title": "` + strings.Repeat("x", 41) + `"}]}]`, "longer than 40"},
		"unknown item field": {`[{"name": "a", "cards": [{"ref": "argo/x", "size": 3}]}]`, "unknown field"},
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
		{Ref: "catalog/metadata", Width: "medium"},
		{Ref: "argo/status", Width: "medium"},
		{Ref: "argo/history", Width: "small"},
		{Ref: "docs/summary", Width: "large"},
		{Ref: "catalog/spec", Width: "full"},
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
		cardWidth       string
	}{
		"nothing listed keeps the default": {`[]`, "", nil,
			"catalog/metadata:medium argo/status:medium argo/history:small docs/summary:large catalog/spec:full", ""},
		"listed first, others after": {`["docs/summary", {"ref": "catalog/metadata", "width": "small"}]`, "", nil,
			"docs/summary:large catalog/metadata:small argo/status:medium argo/history:small catalog/spec:full", ""},
		"others hidden": {`["argo/history", "catalog/spec"]`, "hide", nil,
			"argo/history:small catalog/spec:full", ""},
		"wildcard, an explicit ref keeps its place": {`[{"ref": "argo/*", "width": "full"}, "docs/summary", {"ref": "argo/history", "width": "small"}]`, "hide", nil,
			"argo/status:full docs/summary:large argo/history:small", ""},
		"hidden never shows": {`["argo/status"]`, "", []string{"argo/status", "catalog/*", ""},
			"argo/history:small docs/summary:large", ""},
		"missing refs are skipped": {`["ghost/x", "docs/summary"]`, "hide", nil, "docs/summary:large", ""},
		"headings without cards dropped": {`[{"heading": "A"}, {"heading": "B"}, "argo/status", {"heading": "C"}, "ghost/x"]`, "hide", nil,
			"#B argo/status:medium", ""},
		"a row keeps only the widths given": {`[["docs/summary", {"ref": "argo/status", "width": "small"}], "argo/history"]`, "hide", nil,
			"docs/summary argo/status:small argo/history:large", "large"},
		"a row's wildcard": {`[["argo/*", "catalog/metadata"]]`, "hide", nil,
			"argo/status argo/history catalog/metadata", ""},
		"cardWidth for cards not given one": {`["docs/summary", {"ref": "argo/status", "width": "fill"}]`, "", nil,
			"docs/summary:small argo/status:fill catalog/metadata:small argo/history:small catalog/spec:small", "small"},
	} {
		if got := pageRefs(arrange(avail, entries(tt.entries), tt.others, tt.cardWidth, tt.hide, nil)); got != tt.want {
			t.Errorf("%s:\n got %s\nwant %s", name, got, tt.want)
		}
	}
}

func TestLayoutRows(t *testing.T) {
	for name, tt := range map[string]struct {
		cards string // widths, - for none, # a heading, [ ] around a layout's row
		want  string // each card's columns on a tablet/a wide screen, or . when
		// its width says, ^ when it starts a row
	}{
		"widths alone":                 {"medium small", ". ."},
		"fill after a medium":          {"medium fill", ". 1/3"},
		"fill after a small":           {"small fill", ". 1/4"},
		"fill after small and medium":  {"small medium fill", ". . 2/1"},
		"fill starting a row":          {"fill", "2/6"},
		"fill after a full row":        {"full fill", ". 2/6"},
		"fill after a large":           {"large fill", ". 2/2"},
		"fill after a card that wraps": {"medium large fill", ". . 2/2"},
		"fill after a heading":         {"small # fill", ". # 2/6"},
		"two fills":                    {"small fill fill", ". 1/4 2/6"},
		"fill after a tablet's row":    {"small small fill", ". . 2/2"},
		"a row shares its columns":     {"[- -]", "^1/3 1/3"},
		"three share":                  {"[- - -]", "^1/2 1/2 1/2"},
		"four share unevenly":          {"[- - - -]", "^1/2 1/2 1/1 1/1"},
		"widths in a row":              {"[small -]", "^1/2 1/4"},
		"fill in a row":                {"[small fill]", "^1/2 1/4"},
		"a card alone in a row":        {"[-]", "^2/6"},
		"a small card alone":           {"[small]", "^2/2"},
		"rows one after another":       {"[- -] [-]", "^1/3 1/3 ^2/6"},
		"the card after a row":         {"[small] medium small", "^2/2 ^. ."},
		"fill after a row":             {"[small] fill", "^2/2 ^2/6"},
		"a row after cards":            {"small [-]", ". ^2/6"},
	} {
		var cards []item
		row := 0
		for i, w := range strings.Fields(strings.NewReplacer("[", " [ ", "]", " ] ").Replace(tt.cards)) {
			switch w {
			case "[":
				row = i + 1
			case "]":
				row = 0
			case "#":
				cards = append(cards, item{Heading: "h"})
			case "-":
				cards = append(cards, item{row: row})
			default:
				cards = append(cards, item{Width: w, row: row})
			}
		}
		layoutRows(cards)
		var got []string
		for _, c := range cards {
			g := "."
			switch {
			case c.Heading != "":
				g = "#"
			case c.Span[1] != 0:
				g = fmt.Sprintf("%d/%d", c.Span[0], c.Span[1])
			}
			if c.Start {
				g = "^" + g
			}
			got = append(got, g)
		}
		if g := strings.Join(got, " "); g != tt.want {
			t.Errorf("%s: %s, want %s", name, g, tt.want)
		}
	}
}

func TestDefaultItems(t *testing.T) {
	tabs, cards := defaultItems("component", []*extension{
		{Plugin: "argo", ID: "status", Placement: "card"},
		{Plugin: "docs", ID: "definition", Placement: "tab"},
		{Plugin: "docs", ID: "summary", Placement: "card", Width: "full"},
	})
	if got := pageRefs(tabs); got != "catalog/instances catalog/relations catalog/dependencies catalog/contains docs/definition" {
		t.Errorf("tabs %s", got)
	}
	if got := pageRefs(cards); got != "catalog/metadata:medium catalog/links:medium catalog/repositories:medium argo/status:medium docs/summary:full catalog/related:full catalog/spec:full" {
		t.Errorf("cards %s", got)
	}
	_, cards = defaultItems("group", []*extension{{Plugin: "argo", ID: "status", Placement: "card"}})
	if got := pageRefs(cards); got != "catalog/metadata:medium catalog/links:medium catalog/subgroups:medium catalog/members:full argo/status:medium catalog/related:full catalog/spec:full" {
		t.Errorf("group cards %s", got)
	}
	_, cards = defaultItems("repository", nil)
	if got := pageRefs(cards); got != "catalog/metadata:medium catalog/repository:medium catalog/links:medium catalog/used-by:full catalog/related:full catalog/spec:full" {
		t.Errorf("repository cards %s", got)
	}
}

func TestEntityPageLayout(t *testing.T) {
	s, c := extServer(t)
	c.set(func(c *extCore) {
		c.answers["argo"] = strings.Replace(argoExtensions, `"kit": true}`, `"kit": true, "width": "small"}`, 1)
	})
	cfg, err := parseConfig([]byte(`{"entityPage": {"layouts": [
	  {"name": "apis", "match": {"kinds": ["api"]},
	   "tabs": [{"ref": "docs/definition", "title": "API"}, "catalog/relations"], "hide": ["catalog/dependencies"]},
	  {"name": "components", "match": {"kinds": ["component"]},
	   "cards": [{"heading": "Operations"}, {"ref": "argo/status", "title": "Deploy state"}, {"heading": "About"}, {"ref": "catalog/metadata", "width": "fill"}],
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
			`<section class="card span-m2 span-w6" aria-label="Metadata">`,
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

// selectionOf is e as a layout sees it for no user, the catalog having no
// problems with it.
func selectionOf(e *Entity) selection { return selection{entity: e.forMatch(nil)} }

func TestLayoutMatch(t *testing.T) {
	root := t.TempDir()
	writeFile(t, root, "all.yaml", relFixture)
	x := loadAll(root, nil, nil)
	payments, ledger := x.get("component:default/payments"), x.get("component:default/ledger")
	if payments == nil || ledger == nil {
		t.Fatal("fixture")
	}
	for name, tt := range map[string]struct {
		match          string
		payments, ledg bool
	}{
		"empty":                 {`{}`, true, true},
		"namespace":             {`{"namespaces": ["default"]}`, true, true},
		"other namespace":       {`{"namespaces": ["ext"]}`, false, false},
		"namespace glob":        {`{"namespaces": ["def*"]}`, true, true},
		"namespace glob, whole": {`{"namespaces": ["*faul"]}`, false, false},
		"lifecycle, any case":   {`{"lifecycles": ["PRODUCTION"]}`, true, false},
		"tag":                   {`{"tags": ["pci", "go"]}`, true, false},
		"label value":           {`{"labels": {"tier": "silver"}}`, false, true},
		"label present":         {`{"labels": {"tier": "*"}}`, true, true},
		"owner, short ref":      {`{"owners": ["team-a"]}`, true, false},
		"owner, user ref":       {`{"owners": ["user:alice"]}`, false, true},
		"system":                {`{"systems": ["shop"]}`, true, false},
		"kind, any case":        {`{"kinds": ["COMPONENT"]}`, true, true},
		"lifecycle glob":        {`{"lifecycles": ["prod*"]}`, true, false},
		"lifecycle *":           {`{"lifecycles": ["*"]}`, true, true},
		"tag glob":              {`{"tags": ["pc*"]}`, true, false},
		"label value glob":      {`{"labels": {"tier": "sil*"}}`, false, true},
		"all fields must hold":  {`{"kinds": ["component"], "owners": ["team-a"], "tags": ["go"]}`, false, false},
		"not":                   {`{"not": [{"owners": ["team-a"]}]}`, false, true},
		"not, any entry":        {`{"not": [{"tags": ["pci"]}, {"labels": {"tier": "silver"}}]}`, false, false},
		"not, all fields":       {`{"not": [{"tags": ["pci"], "systems": ["other"]}]}`, true, true},
		"not, ref":              {`{"kinds": ["component"], "not": [{"owners": ["user:alice"]}]}`, true, false},
		"names":                 {`{"names": ["pay*"]}`, true, false},
		"fields":                {`{"fields": {"spec.lifecycle": "prod*"}}`, true, false},
		"relations":             {`{"relations": [{"type": "ownedBy", "targets": ["group:default/team-a"]}]}`, true, false},
	} {
		cfg, err := parseConfig([]byte(`{"entityPage": {"layouts": [{"name": "a", "match": ` + tt.match + `}]}}`))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		m := cfg.Layouts[0].Match
		if got := selectionOf(payments).selects(&m); got != tt.payments {
			t.Errorf("%s: payments %v", name, got)
		}
		if got := selectionOf(ledger).selects(&m); got != tt.ledg {
			t.Errorf("%s: ledger %v", name, got)
		}
	}
	cfg, err := parseConfig([]byte(`{"entityPage": {"layouts": [{"name": "a", "match": {"lifecycles": ["*"]}}]}}`))
	if pg := x.get("resource:default/pg"); err != nil || pg == nil || selectionOf(pg).selects(&cfg.Layouts[0].Match) {
		t.Errorf("no lifecycle: * must not match (%v)", err)
	}
	if _, err := parseConfig([]byte(`{"entityPage": {"layouts": [{"name": "a", "match": {"owners": ["team/*/x"]}}]}}`)); err == nil ||
		!strings.Contains(err.Error(), "layout a.match.owners") {
		t.Errorf("bad owner glob: %v", err)
	}
	if _, err := parseConfig([]byte(`{"entityPage": {"layouts": [{"name": "a", "match": {"owners": ["team-*"]}}]}}`)); err == nil ||
		!strings.Contains(err.Error(), "layout a.match.owners") {
		t.Errorf("owner glob: %v", err)
	}
	if _, err := parseConfig([]byte(`{"entityPage": {"layouts": [{"name": "a", "match": {"kinds": ["comp*"]}}]}}`)); err == nil ||
		!strings.Contains(err.Error(), "layout a.match.kinds") {
		t.Errorf("kind glob: %v", err)
	}
	for match, want := range map[string]string{
		`{"not": [{}]}`: "layout a.match.not[0]: give some field",
		`{"not": [{"kinds": ["x"], "not": [{"kinds": ["y"]}]}]}`: "layout a.match.not[0]: an entry has no not",
		`{"not": [{"owners": ["a/b/c"]}]}`:                       "layout a.match.not[0]",
	} {
		if _, err := parseConfig([]byte(`{"entityPage": {"layouts": [{"name": "a", "match": ` + match + `}]}}`)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q", match, err, want)
		}
	}
	// A match with only not does not select every entity, so a layout can
	// follow it.
	if _, err := parseConfig([]byte(`{"entityPage": {"layouts": [{"name": "a", "match": {"not": [{"kinds": ["api"]}]}}, {"name": "b"}]}}`)); err != nil {
		t.Errorf("after a match with not: %v", err)
	}
	// A kind the catalog does not load, or that the catalog's own matching
	// never takes as written, selects nothing: refused, layouts and tones
	// alike, where it is.
	policy := `"extraKindSchemas": ["../permission-rbac/schemas"], `
	for match, want := range map[string]string{
		`{"kinds": ["api", "compnent"]}`:            `a.match.kinds[1]: unknown kind "compnent"`,
		`{"not": [{"kinds": ["policy.acme.com"]}]}`: `a.match.not[0].kinds[0]: unknown kind "policy.acme.com"`,
		`{"kinds": ["policy"]}`:                     `a.match.kinds[0]: "policy" is not a built-in kind`,
		`{"kinds": ["component.kigumi"]}`:           `a.match.kinds[0]: a built-in kind is written without its group`,
	} {
		for _, list := range []string{"layouts", "tones"} {
			cfg := `{` + policy + `"entityPage": {"` + list + `": [{"name": "a", "tone": "info", "match": ` + match + `}]}}`
			if list == "layouts" {
				cfg = strings.Replace(cfg, `"tone": "info", `, "", 1)
			}
			if _, err := parseConfig([]byte(cfg)); err == nil || !strings.Contains(err.Error(), want) {
				t.Errorf("%s %s: %v, want %q", list, match, err, want)
			}
		}
	}
	if _, err := parseConfig([]byte(`{` + policy + `"entityPage": {"layouts": [{"name": "a", "match": {"kinds": ["policy.rbac.kigumi", "API"]}}]}}`)); err != nil {
		t.Errorf("kinds it loads, as Matches takes them: %v", err)
	}
}

func TestLayoutExtends(t *testing.T) {
	cfg, err := parseConfig([]byte(`{"entityPage": {"layouts": [
	  {"name": "apis", "extends": "team", "match": {"kinds": ["api"]}, "cards": ["docs/summary"]},
	  {"name": "team", "extends": "base", "match": {"owners": ["team-a"]}, "others": "hide"},
	  {"name": "base", "cards": ["catalog/metadata"], "tabs": ["catalog/relations"], "hide": ["catalog/spec"], "cardHeight": "content"}
	]}}`))
	if err != nil {
		t.Fatal(err)
	}
	apis, team := cfg.Layouts[0], cfg.Layouts[1]
	if len(apis.Cards) != 1 || apis.Cards[0].Ref != "docs/summary" || len(apis.Tabs) != 1 || apis.Others != "hide" ||
		apis.CardHeight != "content" || len(apis.Hide) != 1 || len(apis.Match.Kinds) != 1 || len(apis.Match.Owners) != 0 {
		t.Errorf("apis %+v", apis)
	}
	if len(team.Cards) != 1 || team.Cards[0].Ref != "catalog/metadata" || team.Match.Owners[0] != "team-a" {
		t.Errorf("team %+v", team)
	}
	for name, tt := range map[string]struct{ layouts, want string }{
		"unknown":     {`[{"name": "a", "extends": "b"}]`, "extends b, which is not a layout"},
		"cycle":       {`[{"name": "a", "extends": "b", "match": {"kinds": ["api"]}}, {"name": "b", "extends": "a"}]`, "extends itself (a > b > a)"},
		"height":      {`[{"name": "a", "cardHeight": "auto"}]`, "must be row or content"},
		"card height": {`[{"name": "a", "cards": [{"ref": "argo/x", "height": "auto"}]}]`, "height must be row or content"},
		"tab height":  {`[{"name": "a", "tabs": [{"ref": "argo/x", "height": "row"}]}]`, "tabs have no height"},
	} {
		_, err := parseConfig([]byte(`{"entityPage": {"layouts": ` + tt.layouts + `}}`))
		if err == nil || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("%s: %v, want %q", name, err, tt.want)
		}
	}
}

func TestCardHeight(t *testing.T) {
	s, _ := extServer(t)
	cfg, err := parseConfig([]byte(`{"entityPage": {"layouts": [{"name": "a", "cardHeight": "content",
	  "cards": [{"ref": "catalog/metadata", "height": "row"}]}]}}`))
	if err != nil {
		t.Fatal(err)
	}
	s.layouts.Store(&cfg.Layouts)
	b := get(s, "/catalog/component/default/payments", "X-Kigumi-Identity", "user-token").Body.String()
	for _, want := range []string{`<div class="cards cards-content">`, `<section class="card card-medium card-row" aria-label="Metadata">`,
		`<section class="card card-full" aria-label="Spec">`} {
		if !strings.Contains(b, want) {
			t.Errorf("missing %q", want)
		}
	}
	s.layouts.Store(&[]pageLayout{})
	if b := get(s, "/catalog/component/default/payments").Body.String(); !strings.Contains(b, `<div class="cards cards-row">`) {
		t.Error("default height")
	}
}

func TestTones(t *testing.T) {
	s, _ := extServer(t)
	cfg, err := parseConfig([]byte(`{"entityPage": {
	  "layouts": [{"name": "a", "cards": [{"ref": "catalog/metadata", "tone": "warning"}]}],
	  "tones": [
	    {"name": "prod", "match": {"lifecycles": ["production"]}, "tone": "danger", "bar": true, "badge": "Prod", "icon": "cloud", "subject": "Environment",
	     "banner": "Production: <changes> page someone."},
	    {"name": "rest", "tone": "info"}
	  ]}}`))
	if err != nil {
		t.Fatal(err)
	}
	s.layouts.Store(&cfg.Layouts)
	s.tones.Store(&cfg.Tones)
	page := func(path string) string {
		return get(s, path, "X-Kigumi-Identity", "user-token").Body.String()
	}

	b := page("/catalog/component/default/payments") // production
	for _, want := range []string{
		`<kigumi-shell tone="danger">`,
		`<span class="k-badge" title="Lifecycle: Production"><svg aria-hidden="true"><use href="/catalog/assets/kinds.svg#lifecycle"/></svg><span class="k-sr">Lifecycle: </span>Production</span> <span class="k-badge k-tone-danger" title="Environment: Prod"><svg aria-hidden="true"><use href="/_kigumi/ui/icons.svg#i-cloud"/></svg><span class="k-sr">Environment: </span>Prod</span>`,
		`<p class="k-banner k-tone-danger" role="note">Production: &lt;changes&gt; page someone.</p>`,
		`<nav class="k-tabs k-tone-danger" aria-label="Entity" data-entity="component:default/`,
		`<section class="card card-medium k-tone-warning" aria-label="Metadata">`, // the layout's, independent of the tone
	} {
		if !strings.Contains(b, want) {
			t.Errorf("production: missing %q", want)
		}
	}
	if strings.Contains(b, `class="tone-line`) {
		t.Error("production: a line under a toned bar")
	}
	for _, tab := range []string{"/relations", "/dependencies"} {
		if b := page("/catalog/component/default/payments" + tab); !strings.Contains(b, `<kigumi-shell tone="danger">`) || !strings.Contains(b, `role="note"`) {
			t.Errorf("%s: tone not on every tab", tab)
		}
	}

	b = page("/catalog/component/default/ledger") // experimental: the rest, no bar
	if !strings.Contains(b, "<kigumi-shell>") || !strings.Contains(b, `<div class="tone-line k-tone-info">`) || strings.Contains(b, `role="note"`) {
		t.Error("second tone: no bar, no banner")
	}

	s.tones.Store(&[]toneRule{})
	b = page("/catalog/component/default/payments")
	if strings.Contains(b, `class="tone-line`) || strings.Contains(b, `role="note"`) || strings.Contains(b, `k-tabs k-tone`) ||
		!strings.Contains(b, `<span class="k-badge" title="Lifecycle: Production"><svg aria-hidden="true"><use href="/catalog/assets/kinds.svg#lifecycle"/></svg><span class="k-sr">Lifecycle: </span>Production</span>`) {
		t.Error("no tone: plain header and lifecycle badge")
	}

	for name, tt := range map[string]struct{ cfg, want string }{
		"tone":        {`"tones": [{"name": "a", "tone": "red"}]`, "tone a.tone: must be info, ok, warning or danger"},
		"no tone":     {`"tones": [{"name": "a"}]`, "tone a.tone: must be"},
		"no name":     {`"tones": [{"tone": "ok"}]`, "tones[0].name"},
		"name twice":  {`"tones": [{"name": "a", "tone": "ok", "match": {"tags": ["x"]}}, {"name": "a", "tone": "ok"}]`, "used twice"},
		"unreachable": {`"tones": [{"name": "a", "tone": "ok"}, {"name": "b", "tone": "ok"}]`, "tone b: can never be used"},
		"owner":       {`"tones": [{"name": "a", "tone": "ok", "match": {"owners": ["a/b/c"]}}]`, "tone a.match.owners"},
		"banner":      {`"tones": [{"name": "a", "tone": "ok", "banner": "` + strings.Repeat("x", 201) + `"}]`, "banner: longer than 200"},
		"badge":       {`"tones": [{"name": "a", "tone": "ok", "badge": "` + strings.Repeat("x", 31) + `"}]`, "badge: longer than 30"},
		"icon":        {`"tones": [{"name": "a", "tone": "ok", "badge": "x", "icon": "nope"}]`, `icon: "nope" is not one of kigumi's icons`},
		"icon alone":  {`"tones": [{"name": "a", "tone": "ok", "icon": "cloud"}]`, "which is not set"},
		"subject":     {`"tones": [{"name": "a", "tone": "ok", "badge": "x", "subject": "` + strings.Repeat("x", 25) + `"}]`, "subject: longer than 24"},
		"layout tone": {`"layouts": [{"name": "a", "tone": "ok"}]`, "unknown field"},
		"card tone":   {`"layouts": [{"name": "a", "cards": [{"ref": "argo/x", "tone": "red"}]}]`, "tone must be info"},
		"tab tone":    {`"layouts": [{"name": "a", "tabs": [{"ref": "argo/x", "tone": "ok"}]}]`, "tabs have no tone"},
	} {
		_, err := parseConfig([]byte(`{"entityPage": {` + tt.cfg + `}}`))
		if err == nil || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("%s: %v, want %q", name, err, tt.want)
		}
	}
}

const envFixture = `apiVersion: kigumi/v1
kind: Environment
metadata: {name: prod-eu}
spec: {owner: ops, tier: production}
---
apiVersion: kigumi/v1
kind: Environment
metadata: {name: odd}
spec: {owner: ops, tier: prod}
---
apiVersion: kigumi/v1
kind: Component
metadata: {name: a}
spec: {owner: ops, environment: prod-eu}
---
apiVersion: kigumi/v1
kind: Component
metadata: {name: b}
spec: {owner: ops, environment: odd}
---
apiVersion: kigumi/v1
kind: Component
metadata: {name: c}
spec: {owner: ops}
---
apiVersion: kigumi/v1
kind: Component
metadata: {name: d}
spec: {owner: ops, environment: gone}
`

// Pages match by tier, an Environment's own or that of the one an entity
// is in, and by the Environments an entity is in.
func TestLayoutMatchTiers(t *testing.T) {
	root := t.TempDir()
	writeFile(t, root, "all.yaml", envFixture)
	x := loadAll(root, nil, nil)
	names := []string{"environment:default/prod-eu", "environment:default/odd", "component:default/a", "component:default/b", "component:default/c", "component:default/d"}
	for match, want := range map[string][]string{
		`{"tiers": ["production"]}`:                                    {"environment:default/prod-eu", "component:default/a"},
		`{"tiers": ["staging", "production"]}`:                         {"environment:default/prod-eu", "component:default/a"},
		`{"tiers": ["development"]}`:                                   nil,
		`{"environments": ["prod-eu"]}`:                                {"component:default/a"},
		`{"environments": ["environment:default/odd"]}`:                {"component:default/b"},
		`{"kinds": ["component"], "not": [{"tiers": ["production"]}]}`: {"component:default/b", "component:default/c", "component:default/d"},
	} {
		cfg, err := parseConfig([]byte(`{"entityPage": {"tones": [{"name": "t", "tone": "danger", "match": ` + match + `}]}}`))
		if err != nil {
			t.Fatalf("%s: %v", match, err)
		}
		var got []string
		for _, n := range names {
			e := x.get(n)
			if e == nil {
				t.Fatalf("fixture: %s", n)
			}
			if toneFor(cfg.Tones, selectionOf(e)) != nil {
				got = append(got, n)
			}
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s: %v", match, got)
		}
	}
	for match, want := range map[string]string{
		`{"tiers": ["prod"]}`:            `invalid entityPage tone t.match.tiers[0]: value must be one of 'production', 'staging'`,
		`{"not": [{"tiers": ["live"]}]}`: `invalid entityPage tone t.match.not[0].tiers[0]`,
	} {
		_, err := parseConfig([]byte(`{"entityPage": {"tones": [{"name": "t", "tone": "danger", "match": ` + match + `}]}}`))
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", match, err)
		}
	}
}

// A layout's match is for the user looking: me and my-groups are theirs,
// and problems are those the catalog has found with the entity.
func TestLayoutMatchViewer(t *testing.T) {
	root := t.TempDir()
	writeFile(t, root, "all.yaml", relFixture)
	x := loadAll(root, nil, nil)
	payments, ledger := x.get("component:default/payments"), x.get("component:default/ledger")
	if payments == nil || ledger == nil {
		t.Fatal("fixture")
	}
	alice := &entitymatch.Identity{Ref: "user:default/alice", Groups: []string{"group:default/team-a"}}
	for name, tt := range map[string]struct {
		match          entitymatch.Match
		who            *entitymatch.Identity
		payments, ledg bool
	}{
		"my-groups":     {entitymatch.Match{Owners: []string{"my-groups"}}, alice, true, false},
		"me":            {entitymatch.Match{Owners: []string{"me"}}, alice, false, true},
		"no user":       {entitymatch.Match{Owners: []string{"my-groups"}}, nil, false, false},
		"not my-groups": {entitymatch.Match{Not: []entitymatch.Match{{Owners: []string{"my-groups"}}}}, alice, false, true},
		"no problems":   {entitymatch.Match{Problems: "none"}, nil, true, true},
	} {
		for e, want := range map[*Entity]bool{payments: tt.payments, ledger: tt.ledg} {
			who := tt.who
			sel := selection{entity: e.forMatch(nil), who: func(*entitymatch.Match) *entitymatch.Identity { return who }}
			if got := sel.selects(&tt.match); got != want {
				t.Errorf("%s: %s %v", name, e.Ref(), got)
			}
		}
	}
	// Problems are counted for the entity they are about.
	ps := []Problem{{Entity: payments.Ref(), Severity: "warning"}, {Entity: ledger.Ref(), Severity: "error"}}
	none, noErrors := entitymatch.Match{Problems: "none"}, entitymatch.Match{Problems: "no-errors"}
	for _, e := range []struct {
		e              *Entity
		none, noErrors bool
	}{{payments, false, true}, {ledger, false, false}, {x.get("resource:default/pg"), true, true}} {
		sel := selection{entity: e.e.forMatch(ps)}
		if sel.selects(&none) != e.none || sel.selects(&noErrors) != e.noErrors {
			t.Errorf("problems of %s: none %v, no-errors %v", e.e.Ref(), sel.selects(&none), sel.selects(&noErrors))
		}
	}
}

// TestGrow: a growing card keeps its width while cards follow it in its
// row, and takes the columns left when it ends the row: the cards after it
// left out (Links on an entity without links), the next one not fitting,
// or none. Tablets and wide screens are worked out apart.
func TestGrow(t *testing.T) {
	for name, tt := range map[string]struct {
		cards string
		links bool
		want  [2]int // Metadata's span, tablet and wide
	}{
		"row, links":                 {`[[{"ref": "catalog/metadata", "width": "small", "grow": true}, {"ref": "catalog/links", "width": "small"}]]`, true, [2]int{1, 2}},
		"row, no links":              {`[[{"ref": "catalog/metadata", "width": "small", "grow": true}, {"ref": "catalog/links", "width": "small"}]]`, false, [2]int{2, 6}},
		"row, no links, no grow":     {`[[{"ref": "catalog/metadata", "width": "small"}, {"ref": "catalog/links", "width": "small"}]]`, false, [2]int{2, 2}}, // alone in a row: the tablet row, as before
		"unsized row, no links":      {`[["catalog/metadata", "catalog/links"]]`, false, [2]int{2, 6}},
		"flow, next fits":            {`[{"ref": "catalog/metadata", "width": "small", "grow": true}, {"ref": "catalog/links", "width": "small"}, {"ref": "catalog/related", "width": "full"}]`, true, [2]int{1, 2}},
		"flow, no links":             {`[{"ref": "catalog/metadata", "width": "small", "grow": true}, {"ref": "catalog/links", "width": "small"}, {"ref": "catalog/related", "width": "full"}]`, false, [2]int{2, 6}},
		"flow, last":                 {`[{"ref": "catalog/related", "width": "full"}, {"ref": "catalog/metadata", "width": "medium", "grow": true}]`, false, [2]int{2, 6}},
		"flow, wraps on tablet only": {`[{"ref": "catalog/metadata", "width": "small", "grow": true}, {"ref": "catalog/links", "width": "small"}, {"ref": "catalog/related", "width": "small"}]`, true, [2]int{1, 2}},
	} {
		var l pageLayout
		if err := json.Unmarshal([]byte(`{"name": "x", "others": "hide", "cards": `+tt.cards+`}`), &l); err != nil {
			t.Fatal(err)
		}
		if err := checkLayouts([]pageLayout{l}, nil); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		e := &Entity{Kind: "Component", Metadata: Metadata{Name: "a", Namespace: "default"}}
		if tt.links {
			e.Metadata.Links = []Link{{URL: "https://example.com"}}
		}
		_, cards, _ := pageItems([]pageLayout{l}, e, selection{}, nil, emptyRule{})
		i := slices.IndexFunc(cards, func(c item) bool { return c.Ref == "catalog/metadata" })
		got := cards[i].Span
		if got[1] == 0 {
			got = spans[cards[i].Width]
		}
		if got != tt.want {
			t.Errorf("%s: Metadata spans %v, want %v", name, got, tt.want)
		}
	}
	var l pageLayout
	if err := json.Unmarshal([]byte(`{"name": "x", "tabs": [{"ref": "catalog/relations", "grow": true}]}`), &l); err != nil {
		t.Fatal(err)
	}
	if err := checkLayouts([]pageLayout{l}, nil); err == nil || !strings.Contains(err.Error(), "tabs do not grow") {
		t.Errorf("a growing tab: %v", err)
	}
}

// A tab shows its extension's own badge.v1 badge unless its layout entry
// gives another plugin's or none; cards have none.
func TestTabBadges(t *testing.T) {
	exts := []*extension{
		{Plugin: "workflows", ID: "runs", Title: "Runs", Placement: "tab", Badge: "running"},
		{Plugin: "deploy", ID: "deployments", Title: "Deployments", Placement: "tab", Badge: "status"},
		{Plugin: "docs", ID: "docs", Title: "Docs", Placement: "tab"},
		{Plugin: "argo", ID: "status", Title: "Status", Placement: "card", Badge: "x"},
	}
	tabs, cards := defaultItems("Component", exts)
	badges := func(items []item) map[string]string {
		out := map[string]string{}
		for _, it := range items {
			if it.Badge != "" {
				out[it.Ref] = it.Badge
			}
		}
		return out
	}
	if got := badges(tabs); !maps.Equal(got, map[string]string{"workflows/runs": "workflows/running", "deploy/deployments": "deploy/status"}) {
		t.Errorf("default tab badges = %v", got)
	}
	if got := badges(cards); len(got) != 0 {
		t.Errorf("cards have badges: %v", got)
	}
	var entries []layoutItem
	if err := json.Unmarshal([]byte(`[{"ref": "deploy/deployments", "badge": "none"}, {"ref": "docs/docs", "badge": "quality/failing"}, {"ref": "catalog/relations", "badge": "alerts/firing"}]`), &entries); err != nil {
		t.Fatal(err)
	}
	got := badges(arrange(tabs, entries, "", "", nil, nil))
	if want := map[string]string{"workflows/runs": "workflows/running", "docs/docs": "quality/failing", "catalog/relations": "alerts/firing"}; !maps.Equal(got, want) {
		t.Errorf("arranged tab badges = %v, want %v", got, want)
	}

	for name, tt := range map[string]struct{ cfg, want string }{
		"card badge":     {`"layouts": [{"name": "a", "cards": [{"ref": "argo/x", "badge": "argo/y"}]}]`, "cards have no badge"},
		"wildcard badge": {`"layouts": [{"name": "a", "tabs": [{"ref": "argo/*", "badge": "argo/y"}]}]`, "a badge is for one tab"},
		"bad badge":      {`"layouts": [{"name": "a", "tabs": [{"ref": "argo/x", "badge": "y"}]}]`, `badge must be none or plugin/id, got "y"`},
		"heading badge":  {`"layouts": [{"name": "a", "cards": [{"heading": "H", "badge": "argo/y"}]}]`, "a heading entry has only a heading"},
	} {
		_, err := parseConfig([]byte(`{"entityPage": {` + tt.cfg + `}}`))
		if err == nil || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("%s: %v, want %q", name, err, tt.want)
		}
	}
	if _, err := parseConfig([]byte(`{"entityPage": {"layouts": [{"name": "a", "tabs": [{"ref": "argo/x", "badge": "none"}, {"ref": "argo/z", "badge": "argo/y"}]}]}}`)); err != nil {
		t.Errorf("valid badges: %v", err)
	}
}

// The header shows entityPage's badges, or the layout's in their place.
func TestHeaderBadges(t *testing.T) {
	s, _ := extServer(t)
	page := func(cfg string) string {
		t.Helper()
		c, err := parseConfig([]byte(`{"entityPage": {` + cfg + `}}`))
		if err != nil {
			t.Fatal(err)
		}
		s.layouts.Store(&c.Layouts)
		s.headBadges.Store(&c.Badges)
		return get(s, "/catalog/component/default/payments", "X-Kigumi-Identity", "user-token").Body.String()
	}
	const level, risk, script = `<span data-badge="scorecards/level" data-badge-subject></span>`, `<span data-badge="risk/tier" data-badge-subject></span>`, "/assets/badges.js"
	if b := page(`"badges": ["scorecards/level"]`); !strings.Contains(b, level) || !strings.Contains(b, script) {
		t.Error("the badge is not in the header")
	}
	if b := page(`"badges": ["scorecards/level"], "layouts": [{"name": "a", "badges": ["risk/tier"]}]`); strings.Contains(b, level) || !strings.Contains(b, risk) {
		t.Error("the layout's badges are not in their place")
	}
	if b := page(`"badges": ["scorecards/level"], "layouts": [{"name": "a", "extends": "b", "match": {"kinds": ["component"]}}, {"name": "b", "badges": []}]`); strings.Contains(b, level) {
		t.Error("an empty list, extended, does not leave the header without")
	}
	for cfg, want := range map[string]string{
		`"badges": ["level"]`:                            `entityPage.badges: want plugin/id, got "level"`,
		`"badges": ["a/b", "a/b"]`:                       "a/b is there twice",
		`"badges": ["a/a", "a/b", "a/c", "a/d", "a/e"]`:  "at most 4",
		`"layouts": [{"name": "x", "badges": ["none"]}]`: `layout x.badges: want plugin/id`,
	} {
		if _, err := parseConfig([]byte(`{"entityPage": {` + cfg + `}}`)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", cfg, err)
		}
	}
}
