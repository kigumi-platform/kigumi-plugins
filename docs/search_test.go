package main

import (
	"context"
	"encoding/json"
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
		if got := parseQuery(in); !slices.Equal(got, want) {
			t.Errorf("parseQuery(%q) = %v, want %v", in, got, want)
		}
	}
	if n := len(parseQuery(strings.Repeat("a b c d e f g h i j k l m n o p q r s ", 2))); n != maxQueryTerms {
		t.Errorf("%d terms, want %d", n, maxQueryTerms)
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
	exact := func(w ...string) (out []queryTerm) {
		for _, x := range w {
			out = append(out, queryTerm{x, false})
		}
		return out
	}
	for _, tc := range []struct {
		text  string
		words []queryTerm
		want  string
	}{
		{"Restart the database, then restart it again.", exact("restart"), "[Restart] the database, then [restart] it again."},
		{"Plugins and plugin tokens.", exact("plugin"), "Plugins and [plugin] tokens."},                         // a whole word
		{"Configure it. Reconfigure later.", []queryTerm{{"conf", true}}, "[Conf]igure it. Reconfigure later."}, // where a word starts
		{"データベースを再起動する。", exact("再起", "起動"), "データベースを[再起動]する。"},
		{"Nothing here.", exact("zebra"), "Nothing here."},
		{strings.Repeat("word ", 100) + "needle " + strings.Repeat("tail ", 100), exact("needle"), "…" + strings.Repeat("word ", 14) + "[needle]"},
	} {
		got := marked(snippet(tc.text, tc.words))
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
	st, err := buildSite(t.Context(), "/docs/default/x/", "r1", tree, func(_ context.Context, p string) ([]byte, error) {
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
	if err := wd.s.sweep(t.Context()); err != nil {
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
	if err := wd.s.sweep(t.Context()); err != nil {
		t.Fatal(err)
	}
	body := wd.get("/docs/?q=restart").Body.String()
	mustContain(t, "hub", body, "<h2>Pages</h2>", `href="/docs/default/receipts-runbook/"`, "<mark>Restart</mark>", `class="doc-result-doc k-muted">Receipts runbook</span>`)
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
