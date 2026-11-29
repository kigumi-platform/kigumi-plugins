package main

import (
	"context"
	"encoding/json"
	"fmt"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/health"
	"slices"
	"strings"
	"testing"
)

func TestTokens(t *testing.T) {
	for in, want := range map[string][]string{
		"Restart the DB-2 ｓｅｒｖｅｒ, café": {"restart", "the", "db", "2", "server", "café"},
		"データベースを再起動":                    {"デー", "ータ", "タベ", "ベー", "ース", "スを", "を再", "再起", "起動"},
		"a漢b 再":                         {"a", "漢", "b", "再"},
		"plugin.access_x":               {"plugin", "access", "x"},
		strings.Repeat("x", 65) + " ok": {"ok"}, // too long to be a word
	} {
		var got []string
		tokens(in, func(t string) { got = append(got, t) })
		if !slices.Equal(got, want) {
			t.Errorf("tokens(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestParseQuery(t *testing.T) {
	for in, want := range map[string][]queryTerm{
		"restart data":  {{"restart", false}, {"data", true}}, // being typed
		"restart data ": {{"restart", false}, {"data", false}},
		"go go":         {{"go", true}},
		"再 起動":          {{"再", true}, {"起動", true}}, // a character alone stands for the words it starts
		"!!":            nil,
	} {
		if got := parseQuery(in).terms; !slices.Equal(got, want) {
			t.Errorf("parseQuery(%q) = %v, want %v", in, got, want)
		}
	}
	if n := len(parseQuery(strings.Repeat("a b c d e f g h i j k l m n o p q r s ", 2)).terms); n != maxQueryTerms {
		t.Errorf("%d terms, want %d", n, maxQueryTerms)
	}
	if got := parseQuery("データベース 再起動 の db").runs; !slices.Equal(got, []string{"データベース", "再起動"}) {
		t.Errorf("runs = %q", got) // の is one pair already
	}
}

func TestStem(t *testing.T) {
	for in, want := range map[string]string{
		"restarting": "restart", "restarted": "restart", "restarts": "restart", "configuration": "configur",
		"the": "the", "go": "go", "v2": "v2", "café": "café", "再起": "再起",
	} {
		if got := stem(in); got != want {
			t.Errorf("stem(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestEdits(t *testing.T) {
	for _, tc := range []struct {
		a, b string
		want int
	}{
		{"database", "database", 0},
		{"databse", "database", 1},  // left out
		{"datbaase", "database", 1}, // swapped
		{"dxtabase", "database", 1}, // changed
		{"dtbse", "database", 3},    // more than k
		{"", "abc", 3},
	} {
		if got := edits([]rune(tc.a), []rune(tc.b), 2); min(got, 3) != tc.want {
			t.Errorf("edits(%q, %q) = %d, want %d", tc.a, tc.b, got, tc.want)
		}
	}
}

func TestSnippet(t *testing.T) {
	marked := func(parts []snippetPart) string {
		var b strings.Builder
		for _, p := range parts {
			if p.Mark {
				b.WriteString("[" + p.Text + "]")
			} else {
				b.WriteString(p.Text)
			}
		}
		return b.String()
	}
	stems := func(w ...string) *marks {
		m := &marks{stems: map[string]bool{}}
		for _, x := range w {
			m.stems[x] = true
		}
		return m
	}
	for _, tc := range []struct {
		text string
		m    *marks
		want string
	}{
		{"Restart the database, then restarting it again.", stems("restart"), "[Restart] the database, then [restarting] it again."}, // by stem
		{"Plugin_name and plugins.", stems("plugin"), "[Plugin]_name and [plugins]."},
		{"Reconfigure it.", stems("configur"), "Reconfigure it."}, // whole words
		{"データベースを再起動する。", &marks{cjk: [][]rune{[]rune("再起"), []rune("起動")}}, "データベースを[再起動]する。"},
		{"Nothing here.", stems("zebra"), "Nothing here."},
		{strings.Repeat("word ", 100) + "needle " + strings.Repeat("tail ", 100), stems("needl"), "…" + strings.Repeat("word ", 14) + "[needle]"},
	} {
		got := marked(snippet(tc.text, tc.m))
		if !strings.HasPrefix(got, tc.want) {
			t.Errorf("snippet(%q) = %q, want it to start %q", tc.text, got, tc.want)
		}
		if len(tc.text) > snippetRunes && !strings.HasSuffix(got, "…") {
			t.Errorf("snippet(%q) = %q: no … at its end", tc.text, got)
		}
	}
}

func TestSections(t *testing.T) {
	r := render([]byte("# Title\n\nIntro [link](https://example.com) text.\n\n## Install it\n\nRun:\n\n```sh\nmake build\n```\n\n#### Small\n\nDeep.\n\n### Then\n\n- one\n- two\n"), "README.md", noFiles{})
	want := []section{
		{"", "", "Intro link text.", ""},
		{"install-it", "Install it", "Run: Small Deep.", "make build"},
		{"then", "Then", "one two", ""},
	}
	if !slices.Equal(r.sections, want) {
		t.Errorf("sections = %#v, want %#v", r.sections, want)
	}
}

// searchSite indexes files as a doc's source.
func searchSite(t *testing.T, files map[string]string) *searchIndex {
	t.Helper()
	var tree []treeFile
	for p, c := range files {
		tree = append(tree, treeFile{p, int64(len(c))})
	}
	st, err := buildSite(t.Context(), "/docs/default/x/", "r1", tree, nil, nil, func(_ context.Context, p string) ([]byte, error) {
		return []byte(files[p]), nil
	})
	if err != nil {
		t.Fatal(err)
	}
	x := &searchIndex{}
	x.put("default/x", indexSite(st, "fs:x", `"r1"`))
	return x
}

func TestSearchRanking(t *testing.T) {
	x := searchSite(t, map[string]string{
		"README.md":   "# Home\n\nAbout the service.\n\n## Deploy\n\nSee the restart page.\n",
		"restart.md":  "# Restart\n\nHow to bring the service back.\n\n## Database\n\nRestart the database first.\n",
		"code.md":     "# Code\n\nSome text.\n\n```sh\nrestart service\n```\n",
		"ja.md":       "# 運用\n\n## 再起動\n\nデータベースを再起動する手順。\n",
		"trip.md":     "# 旅\n\n東京へ行く。京都も。\n",
		"deploy.md":   "# Deploy\n\nShip it.\n",
		"database.md": "# Database\n\nRestart the database, then the service.\n",
	})
	titles := func(q string) []string {
		var out []string
		for _, h := range x.search(q, []string{"default/x"}, 10) {
			out = append(out, h.page.title+"#"+h.section.id)
		}
		return out
	}
	if got := titles("restart"); len(got) != 4 || got[0] != "Restart#" || got[len(got)-1] != "Code#" {
		t.Errorf("restart: %q: the title first, a match in code only last", got)
	}
	if got := titles("restart database"); len(got) != 2 || !slices.Contains(got, "Database#") || !slices.Contains(got, "Restart#database") {
		t.Errorf("restart database: %q: pages with both words, at the best section", got)
	}
	if got := titles("datab"); len(got) != 2 {
		t.Errorf("datab: %q: a prefix", got)
	}
	if got := titles("datab "); len(got) != 0 {
		t.Errorf("datab+space: %q: a whole word", got)
	}
	if got := titles("再起動"); !slices.Equal(got, []string{"運用#heading-1"}) { // goldmark's id for a heading in Japanese
		t.Errorf("再起動: %q", got)
	}
	if got := titles("起動"); len(got) != 1 {
		t.Errorf("起動: %q: part of a Japanese word", got)
	}
	if got := titles("restarting"); len(got) != 4 {
		t.Errorf("restarting: %q: by stem", got)
	}
	if got := titles("databse"); len(got) != 2 {
		t.Errorf("databse: %q: a typo", got)
	}
	if got := titles("restrat databse"); len(got) != 2 {
		t.Errorf("restrat databse: %q: two typos", got)
	}
	if got := titles("serv"); len(got) != 4 {
		t.Errorf("serv: %q: a prefix, not a typo", got)
	}
	if got := titles("東京都"); len(got) != 0 {
		t.Errorf("東京都: %q: its pairs are there, but apart", got)
	}
	if got := titles("東京"); !slices.Equal(got, []string{"旅#"}) {
		t.Errorf("東京: %q", got)
	}
	if got := titles("再起動する"); len(got) != 1 {
		t.Errorf("再起動する: %q", got)
	}
	if got := titles("zebra"); len(got) != 0 {
		t.Errorf("zebra: %q", got)
	}
	if got := x.search("restart", []string{"default/other"}, 10); len(got) != 0 {
		t.Errorf("out of scope: %v", got)
	}
}

func TestSearchIndexFull(t *testing.T) {
	x := &searchIndex{}
	x.put("a/a", &docIndex{size: maxIndexBytes - 10})
	x.put("b/b", &docIndex{size: 20})
	if x.get("b/b") != nil {
		t.Errorf("a doc past maxIndexBytes is indexed")
	}
	x.put("a/a", &docIndex{size: 10}) // replaced: room again
	x.put("b/b", &docIndex{size: 20})
	if x.get("b/b") == nil || x.size != 30 {
		t.Errorf("size = %d", x.size)
	}
	x.keep(map[string]bool{"b/b": true})
	if x.get("a/a") != nil || x.size != 20 || !x.isReady() {
		t.Errorf("keep: size %d, ready %v", x.size, x.isReady())
	}
}

func TestSearchAPI(t *testing.T) {
	wd := newWorld(t)
	type result struct {
		Items []struct {
			Namespace, Name, Doc, Title, Heading, Href string
			Snippet                                    []snippetPart
		}
		Indexing bool
	}
	search := func(q string, code int) result {
		t.Helper()
		rec := wd.get("/api/docs/search?" + q)
		if rec.Code != code {
			t.Fatalf("%s: %d %s", q, rec.Code, rec.Body)
		}
		var r result
		json.Unmarshal(rec.Body.Bytes(), &r)
		return r
	}
	if r := search("q=onboarding", 200); !r.Indexing || len(r.Items) != 0 {
		t.Errorf("before the first sweep: %+v", r)
	}
	if _, err := wd.s.sweep(t.Context()); err != nil {
		t.Fatal(err)
	}

	r := search("q=first+da", 200)
	if r.Indexing || len(r.Items) != 1 {
		t.Fatalf("first da: %+v", r)
	}
	if it := r.Items[0]; it.Href != "/docs/kigumi-system/handbook/onboarding#first-day" || it.Heading != "First day" || it.Doc != "Handbook" || it.Title != "Onboarding" {
		t.Errorf("first da: %+v", it)
	}
	r = search("q=restart", 200)
	var docs []string
	for _, it := range r.Items {
		docs = append(docs, it.Namespace+"/"+it.Name)
	}
	slices.Sort(docs)
	if !slices.Equal(docs, []string{"default/receipts-runbook", "kigumi-system/handbook", "kigumi-system/handbook", "ops/receipts-design"}) {
		t.Errorf("restart: %q", docs)
	}
	if r := search("q=restart&doc=default/receipts-runbook", 200); len(r.Items) != 1 || r.Items[0].Name != "receipts-runbook" {
		t.Errorf("one doc: %+v", r)
	}
	if r := search("q=zebracorn", 200); len(r.Items) != 0 {
		t.Errorf("a doc the user may not read: %+v", r)
	}
	search("q=zebracorn&doc=default/secret", 404)
	search("q=restart&doc=nope", 400)
	search("q=+", 400)
	search("q="+strings.Repeat("a", maxQueryRunes+1), 400)
	search("q=restart&limit=0", 400)
	if r := search("q=restart&limit=1", 200); len(r.Items) != 1 {
		t.Errorf("limit: %d", len(r.Items))
	}

	// A doc opened after its source changed is indexed straight away.
	wd.mu.Lock()
	wd.files["fs:handbook/main"]["onboarding.md"] = "# Onboarding\n\nNew quokka text.\n"
	wd.rev["fs:handbook/main"] = "x"
	wd.mu.Unlock()
	wd.get("/docs/kigumi-system/handbook/")
	if r := search("q=quokka", 200); len(r.Items) != 1 {
		t.Errorf("after a change: %+v", r)
	}
	// The doc is gone from the catalog: the next sweep drops it.
	wd.mu.Lock()
	wd.hidden["documentation/ops/receipts-design"] = true
	wd.mu.Unlock()
	saved := docEntities["documentation/ops/receipts-design"]
	delete(docEntities, "documentation/ops/receipts-design")
	t.Cleanup(func() { docEntities["documentation/ops/receipts-design"] = saved })
	wd.s.sweep(t.Context())
	if wd.s.index.get("ops/receipts-design") != nil {
		t.Errorf("a doc gone from the catalog is still indexed")
	}
}

func TestSearchPages(t *testing.T) {
	wd := newWorld(t)
	if _, err := wd.s.sweep(t.Context()); err != nil {
		t.Fatal(err)
	}
	body := wd.get("/docs/?q=restart").Body.String()
	mustContain(t, "hub", body, `<h2 class="k-subhead">Pages</h2>`, `href="/docs/default/receipts-runbook/"`, "<mark>Restart</mark>", `class="doc-result-doc k-muted">Receipts runbook</span>`)
	mustNotContain(t, "hub", body, "Featured", "zebracorn")
	body = wd.get("/docs/?q=restart&type=adr").Body.String() // the filters narrow the pages too
	mustContain(t, "type", body, "Receipts design")
	mustNotContain(t, "type", body, "Receipts runbook</span>")
	body = wd.get("/docs/?q=nothinglikeit").Body.String()
	mustContain(t, "none", body, "No pages match.")

	body = wd.get("/docs/kigumi-system/handbook/-/search?q=first").Body.String()
	mustContain(t, "doc", body, "<h1>Search</h1>", `href="/docs/kigumi-system/handbook/onboarding#first-day"`, `value="first"`)
	mustNotContain(t, "doc", body, "doc-result-doc")
	body = wd.get("/docs/kigumi-system/handbook/-/search?q=restart").Body.String()
	mustNotContain(t, "doc", body, "receipts-runbook/\"><strong>") // this doc only
	body = wd.get("/docs/kigumi-system/handbook/onboarding").Body.String()
	mustContain(t, "box", body, `action="/docs/kigumi-system/handbook/-/search"`)
	if c := wd.get("/docs/default/secret/-/search?q=zebracorn").Code; c != 404 {
		t.Errorf("a doc the user may not read: %d", c)
	}
}

func TestIndexConfig(t *testing.T) {
	s := newServer(testToken)
	if err := s.applyConfig([]byte(`{"index": {"refresh": "30s"}}`)); err != nil || s.settings.Load().refresh.String() != "30s" {
		t.Errorf("30s: %v", err)
	}
	if err := s.applyConfig([]byte(`{}`)); err != nil || s.settings.Load().refresh != defaultRefresh {
		t.Errorf("default: %v", err)
	}
	for _, bad := range []string{`{"index": {"refresh": "500ms"}}`, `{"index": {"refresh": "soon"}}`, `{"index": {"every": "1m"}}`} {
		if err := s.applyConfig([]byte(bad)); err == nil {
			t.Errorf("%s: accepted", bad)
		}
	}
}

// TestSweepIncomplete: until the catalog has read every source, a sweep
// indexes what it lists but neither drops the docs it lacks nor makes the
// index ready.
func TestSweepIncomplete(t *testing.T) {
	wd := newWorld(t)
	wd.incomplete = true
	if complete, err := wd.s.sweep(t.Context()); err != nil || complete {
		t.Fatalf("sweep: %v %v", complete, err)
	}
	if wd.s.index.isReady() || wd.s.index.get("default/receipts-runbook") == nil {
		t.Fatalf("ready %v, indexed %v", wd.s.index.isReady(), wd.s.index.get("default/receipts-runbook") != nil)
	}
	wd.incomplete = false
	if complete, err := wd.s.sweep(t.Context()); err != nil || !complete || !wd.s.index.isReady() {
		t.Fatalf("sweep: %v %v, ready %v", complete, err, wd.s.index.isReady())
	}

	saved := docEntities["documentation/ops/receipts-design"]
	delete(docEntities, "documentation/ops/receipts-design")
	t.Cleanup(func() { docEntities["documentation/ops/receipts-design"] = saved })
	wd.incomplete = true
	wd.s.sweep(t.Context())
	if wd.s.index.get("ops/receipts-design") == nil {
		t.Errorf("a doc dropped on an incomplete answer")
	}
	wd.incomplete = false
	wd.s.sweep(t.Context())
	if wd.s.index.get("ops/receipts-design") != nil {
		t.Errorf("a doc gone from the catalog is still indexed")
	}
}

// LinksResolved says how many links of the indexed docs lead nowhere, the
// docs with the most first; it is not part of readiness.
func TestLinksResolved(t *testing.T) {
	s := newServer(testToken)
	s.health.SetConfigured(true)
	cond := func() health.Condition {
		c, _ := s.health.Get(linksResolved)
		return c
	}
	s.setLinksResolved()
	if c := cond(); c.Status != health.True || c.Reason != "AllResolved" {
		t.Errorf("none: %+v", c)
	}
	for i, n := range []int{4, 41, 0, 1, 1, 1, 1} {
		s.index.put(fmt.Sprintf("ns/d%d", i), &docIndex{broken: n})
	}
	s.setLinksResolved()
	want := "49 links lead nowhere, in ns/d1 (41), ns/d0 (4), ns/d3 (1), ns/d4 (1), ns/d5 (1) and 1 more doc; each doc's Problems page lists them"
	if c := cond(); c.Status != health.False || c.Reason != "BrokenLinks" || c.Message != want {
		t.Errorf("broken: %+v", c)
	}
	if !s.health.Ready() {
		t.Error("broken links made the plugin not ready")
	}
}

// A doc: link to a path another indexed doc does not have leads nowhere,
// once both are indexed; one to a doc not indexed is not judged.
func TestCrossDocLinks(t *testing.T) {
	s := newServer(testToken)
	files := map[string]string{"guide.md": "[ok](doc:ns/core/docs/a.md#x) [gone](doc:ns/core/docs/old.md) [dir](doc:ns/core/docs) [whole](doc:ns/core) [elsewhere](doc:ns/other/x.md)\n"}
	tree := []treeFile{{"guide.md", int64(len(files["guide.md"]))}}
	st, err := buildSite(t.Context(), "/docs/ns/plugins/", "r1", tree, nil, nil, func(_ context.Context, p string) ([]byte, error) {
		return []byte(files[p]), nil
	})
	if err != nil {
		t.Fatal(err)
	}
	s.index.put("ns/plugins", indexSite(st, "fs:p", `"r1"`))
	if n := len(s.index.crossBroken("ns/plugins")); n != 0 {
		t.Errorf("judged before the target is indexed: %d", n)
	}
	core, err := buildSite(t.Context(), "/docs/ns/core/", "r1", []treeFile{{"docs/a.md", 3}}, nil, nil, func(context.Context, string) ([]byte, error) {
		return []byte("# A"), nil
	})
	if err != nil {
		t.Fatal(err)
	}
	s.index.put("ns/core", indexSite(core, "fs:c", `"r1"`))
	got := s.index.crossBroken("ns/plugins")
	if len(got) != 1 || got[0].xref != "doc:ns/core/docs/old.md" || got[0].pageTitle != "Guide" {
		t.Errorf("crossBroken %+v", got)
	}
	if total, _ := s.index.brokenLinks(); total != 1 {
		t.Errorf("brokenLinks %d", total)
	}
}
