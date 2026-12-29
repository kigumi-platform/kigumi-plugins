package main

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"kigumi.sadman.xyz/kigumi/spec/plugintest"
)

const testToken = "tok"

// contracts checks every response the tests get against the plugin protocol,
// the contract of catalog-entity-ui.v1 and the plugin's own API document.
var contracts = plugintest.New(testToken).Provides("catalog-entity-ui.v1", "fact-source.v1").
	API(defaultPrefix, openapiDoc, "/openapi.yml").Config("README.md")

func TestMain(m *testing.M) {
	slog.SetDefault(slog.New(slog.NewTextHandler(io.Discard, nil)))
	os.Exit(contracts.Main(m))
}

// world is a fake core: a catalog with Documentation entities and a docs
// source with folders of files.
type world struct {
	t     *testing.T
	s     *server
	mu    sync.Mutex
	files map[string]map[string]string // source → path → content
	rev   map[string]string            // source → revision
	edit  map[string]string            // source → editUrl
	// hidden are entities the user may not read.
	hidden map[string]bool
	trees  int // tree calls answered with 200
	asks   int // tree calls
	reads  int // file calls
	// diagrams has a diagram.v1 provider draw d2; draws counts its
	// render calls.
	diagrams bool
	draws    int
	// incomplete has the catalog answer before it read every source.
	incomplete bool
	// sourceStatus is the docs source's, "" = ready; one that isn't ready
	// answers 503.
	sourceStatus string
}

var docEntities = map[string]string{
	"documentation/kigumi-system/handbook": `{"kind": "Documentation", "metadata": {"name": "handbook", "namespace": "kigumi-system", "title": "Handbook", "description": "How we work"},
		"spec": {"type": "guide", "source": "fs:handbook/main"}, "relations": [{"type": "ownedBy", "targetRef": "group:default/platform"}]}`,
	"documentation/default/receipts-runbook": `{"kind": "Documentation", "metadata": {"name": "receipts-runbook", "namespace": "default", "title": "Receipts runbook"},
		"spec": {"type": "runbook", "source": "fs:handbook/receipts"}, "relations": [{"type": "ownedBy", "targetRef": "group:default/dev"}, {"type": "documents", "targetRef": "component:default/receipts"}]}`,
	"documentation/default/mk": `{"kind": "Documentation", "metadata": {"name": "mk", "namespace": "default"},
		"spec": {"type": "guide", "source": "fs:handbook/mk"}}`,
	"documentation/default/secret": `{"kind": "Documentation", "metadata": {"name": "secret", "namespace": "default"},
		"spec": {"type": "guide", "source": "fs:handbook/secret"}, "relations": [{"type": "documents", "targetRef": "component:default/receipts"}]}`,
	"documentation/ops/receipts-design": `{"kind": "Documentation", "metadata": {"name": "receipts-design", "namespace": "ops", "title": "Receipts design"},
		"spec": {"type": "adr", "source": "fs:handbook/receipts"}, "relations": [{"type": "documents", "targetRef": "component:default/receipts"}]}`,
	"documentation/default/broken": `{"kind": "Documentation", "metadata": {"name": "broken", "namespace": "default"},
		"spec": {"type": "guide", "source": "svn:nowhere"}}`,
	"component/default/receipts": `{"kind": "Component", "metadata": {"name": "receipts", "namespace": "default"}, "spec": {"type": "service"}}`,
	"system/default/billing":     `{"kind": "System", "metadata": {"name": "billing", "namespace": "default"}, "spec": {}}`,
	"component/default/billing":  `{"kind": "Component", "metadata": {"name": "billing", "namespace": "default"}, "spec": {"type": "service"}}`,
	"component/default/private":  `{"kind": "Component", "metadata": {"name": "private", "namespace": "default"}, "spec": {"type": "service"}}`,
	"instance/default/receipts-prod": `{"kind": "Instance", "metadata": {"name": "receipts-prod", "namespace": "default"}, "spec": {"instanceOf": "component:default/receipts"},
		"relations": [{"type": "instanceOf", "targetRef": "component:default/receipts"}]}`,
}

func newWorld(t *testing.T) *world {
	t.Helper()
	wd := &world{t: t, hidden: map[string]bool{"documentation/default/secret": true, "component/default/private": true}, rev: map[string]string{}, edit: map[string]string{}}
	wd.files = map[string]map[string]string{
		"fs:handbook/main": {
			"README.md":           "# Handbook\n\nStart with [onboarding](onboarding.md#first-day) or the [runbooks](runbooks/).\n\n![logo](img/logo.png)\n\n## Teams\n\nSee [Receipts](doc:receipts-runbook) and [secret](doc:secret), the [receipts service](entity:component:receipts) and [private](entity:component:private).\n\n### More\n\n[gone](missing.md) [up](../../etc/passwd) [js](javascript:alert(1)) [web](https://example.com) ![pixel](https://tracker.example/p.png)\n\n<script>alert(1)</script>\n",
			"onboarding.md":       "# Onboarding\n\n## First day\n\nBack [home](README.md).\n",
			"runbooks/README.md":  "# Runbooks\n\n[Restart](restart.md)\n",
			"runbooks/restart.md": "Restart it.\n",
			"runbooks/index.md":   "# Index wins\n",
			"notes/one.md":        "# One\n",
			"img/logo.png":        "PNG",
			"page.html":           "<script>alert(1)</script>",
			"config/example.yaml": "key: <value>\n",
			"config/blob.bin":     "\x00\x01binary",
		},
		"fs:handbook/receipts": {"README.md": "# Receipts runbook\n\nRestart the [service](entity:component:receipts).\n"},
		"fs:handbook/secret":   {"README.md": "# Secret\n\nThe zebracorn plan.\n"},
		"fs:handbook/mk": {
			"mkdocs.yml":       "site_name: x\nnav:\n  - Home: index.md\n  - Guides:\n      - guides/b.md\n      - First: guides/a.md\n  - Elsewhere: https://example.com\n",
			"docs/index.md":    "# Welcome\n",
			"docs/guides/a.md": "# A\n",
			"docs/guides/b.md": "# B\n",
			"outside.md":       "# Outside docs_dir\n",
		},
	}
	core := httptest.NewServer(http.HandlerFunc(wd.serve))
	t.Cleanup(core.Close)
	wd.s = newServer(testToken)
	wd.s.sites.fresh = 0 // a change shows at once
	wd.s.core = core.URL
	if err := wd.s.applyConfig([]byte(`{"featured": {"namespaces": ["kigumi-system"]}, "entityTab": {"match": {"kinds": ["Component"]}}}`)); err != nil {
		t.Fatal(err)
	}
	return wd
}

func (wd *world) serve(w http.ResponseWriter, r *http.Request) {
	wd.mu.Lock()
	defer wd.mu.Unlock()
	if r.Header.Get("Authorization") != "Bearer "+testToken {
		wd.t.Errorf("%s: no plugin token", r.URL.Path)
	}
	user := r.Header.Get("X-Kigumi-Identity") == "user-token"
	q := r.URL.Query()
	switch p := r.URL.Path; {
	case p == "/_kigumi/providers/docs-source.v1":
		fmt.Fprintf(w, `{"items": [{"name": "docs-source-fs", "title": "Files", "status": %q}]}`, cmp.Or(wd.sourceStatus, "ready"))
	case strings.HasPrefix(p, "/_kigumi/cap/docs-source.v1@") && wd.sourceStatus != "":
		w.WriteHeader(http.StatusServiceUnavailable)
		w.Write([]byte(`{"error": {"code": "provider_unavailable", "message": "plugin docs-source-fs is unavailable"}}`))
	case p == "/_kigumi/providers/catalog.v1":
		w.Write([]byte(`{"items": [{"name": "catalog", "status": "ready", "mount": "/catalog"}]}`))
	case p == "/_kigumi/providers/diagram.v1" && wd.diagrams:
		w.Write([]byte(`{"items": [{"name": "diagram-d2", "status": "ready"}]}`))
	case p == "/_kigumi/cap/diagram.v1@diagram-d2/languages":
		w.Write([]byte(`{"items": [{"name": "d2", "label": "D2"}, {"name": "mermaid"}]}`))
	case p == "/_kigumi/cap/diagram.v1@diagram-d2/render":
		if r.Method != http.MethodPost || user {
			wd.t.Errorf("render: %s, as the user %v", r.Method, user)
		}
		wd.draws++
		var req struct{ Language, Source, Theme string }
		json.NewDecoder(r.Body).Decode(&req)
		if strings.Contains(req.Source, "bad") {
			w.WriteHeader(http.StatusBadRequest)
			w.Write([]byte(`{"error": {"code": "bad_source", "message": "unexpected <bad> on line 1"}}`))
			return
		}
		w.Header().Set("Content-Type", "image/svg+xml")
		w.Write([]byte(`<svg xmlns="http://www.w3.org/2000/svg"><text>` + req.Theme + `</text></svg>`))
	case p == "/_kigumi/cap/docs-source.v1@docs-source-fs/info":
		w.Write([]byte(`{"schemes": ["fs"]}`))
	case strings.HasPrefix(p, "/_kigumi/cap/docs-source.v1@docs-source-fs/"):
		if user {
			wd.t.Errorf("%s: a source is called as the plugin, not the user", p)
		}
		files, ok := wd.files[q.Get("source")]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			w.Write([]byte(`{"error": {"code": "source_not_found", "message": "no folder"}}`))
			return
		}
		rev := wd.rev[q.Get("source")] + "r1" + wd.edit[q.Get("source")]
		if strings.HasSuffix(p, "/tree") {
			wd.asks++
			if r.Header.Get("If-None-Match") == `"`+rev+`"` {
				w.WriteHeader(http.StatusNotModified)
				return
			}
			wd.trees++
			var paths []string
			for f := range files {
				paths = append(paths, f)
			}
			sort.Strings(paths)
			out := []treeFile{}
			for _, f := range paths {
				out = append(out, treeFile{f, int64(len(files[f]))})
			}
			w.Header().Set("ETag", `"`+rev+`"`)
			ans := map[string]any{"revision": rev, "files": out}
			if e := wd.edit[q.Get("source")]; e != "" {
				ans["editUrl"] = e
			}
			json.NewEncoder(w).Encode(ans)
			return
		}
		wd.reads++
		body, ok := files[q.Get("path")]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			w.Write([]byte(`{"error": {"code": "not_found", "message": "no such file"}}`))
			return
		}
		switch {
		case strings.HasSuffix(q.Get("path"), ".png"):
			w.Header().Set("Content-Type", "image/png")
		case strings.HasSuffix(q.Get("path"), ".html"):
			w.Header().Set("Content-Type", "text/html")
		}
		w.Write([]byte(body))
	case p == "/_kigumi/cap/catalog.v1/entities":
		// As the user, what they may read; as the plugin (the search
		// index), every doc.
		var items []string
		var keys []string
		for k := range docEntities {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			if strings.HasPrefix(k, "documentation/") && (!user || !wd.hidden[k]) {
				items = append(items, docEntities[k])
			}
		}
		fmt.Fprintf(w, `{"items": [%s], "total": %d, "complete": %t}`, strings.Join(items, ","), len(items), !wd.incomplete)
	case strings.HasPrefix(p, "/_kigumi/cap/catalog.v1/entities/"):
		if !user {
			wd.t.Errorf("%s: entity read without the user", p)
		}
		key := strings.TrimPrefix(p, "/_kigumi/cap/catalog.v1/entities/")
		if e, ok := docEntities[key]; ok && !wd.hidden[key] {
			w.Write([]byte(e))
			return
		}
		w.WriteHeader(http.StatusNotFound)
		w.Write([]byte(`{"error": {"code": "not_found", "message": "no such entity"}}`))
	default:
		http.NotFound(w, r)
	}
}

func (wd *world) get(path string) *httptest.ResponseRecorder {
	req := httptest.NewRequest("GET", path, nil)
	req.Header.Set("Authorization", "Bearer "+testToken)
	req.Header.Set("X-Kigumi-Identity", "user-token")
	req.Header.Set("X-Forwarded-Prefix", "/docs")
	rec := httptest.NewRecorder()
	contracts.Handler(wd.s).ServeHTTP(rec, req)
	return rec
}

func mustContain(t *testing.T, what, body string, want ...string) {
	t.Helper()
	for _, w := range want {
		if !strings.Contains(body, w) {
			t.Errorf("%s: no %q in\n%s", what, w, body)
		}
	}
}

func mustNotContain(t *testing.T, what, body string, unwanted ...string) {
	t.Helper()
	for _, w := range unwanted {
		if strings.Contains(body, w) {
			t.Errorf("%s: %q in\n%s", what, w, body)
		}
	}
}

func TestPage(t *testing.T) {
	wd := newWorld(t)
	rec := wd.get("/docs/kigumi-system/handbook/")
	if rec.Code != http.StatusOK {
		t.Fatalf("home: %d %s", rec.Code, rec.Body)
	}
	if csp := rec.Header().Get("Content-Security-Policy"); !strings.Contains(csp, "img-src 'self' data:;") || !strings.Contains(csp, "script-src 'self'") {
		t.Errorf("CSP = %q", csp)
	}
	body := rec.Body.String()
	mustContain(t, "home", body,
		`<a href="/docs/kigumi-system/handbook/onboarding#first-day">onboarding</a>`, // a page, its clean URL
		`<a href="/docs/kigumi-system/handbook/runbooks/">runbooks</a>`,              // a folder
		`<img src="/docs/kigumi-system/handbook/img/logo.png" alt="logo">`,           // a file
		`<a href="/docs/default/receipts-runbook/">Receipts</a>`,                     // a doc the user may read
		`<a href="/catalog/component/default/receipts">receipts service</a>`,         // an entity they may read
		`<a href="https://example.com" rel="noopener noreferrer">web</a>`,
		`<a href="https://tracker.example/p.png" rel="noopener noreferrer">pixel</a>`, // an outside image is a link
		`<a href="#teams">Teams</a>`, `<a href="#more">More</a>`,                      // On this page
		`<code>missing.md</code>`, `<code>../../etc/passwd</code>`, // broken links
		`>Handbook</a>`, `guide`, `platform`, // the doc's head
	)
	mustNotContain(t, "home", body,
		"<script>alert", "javascript:", `src="https://`, // raw HTML and unsafe links are dropped
		xrefScheme, "/docs/default/secret", "default/private", // links to what the user may not read are text
	)
	mustContain(t, "home", body, " and secret, ", " and private.") // the texts stay
	mustNotContain(t, "home", body, `>secret</a>`, `>private</a>`)
}

func TestPageURLs(t *testing.T) {
	wd := newWorld(t)
	for _, tc := range []struct {
		path string
		code int
		want string // in the body, or the redirect's Location
	}{
		{"/docs/kigumi-system/handbook/onboarding", 200, "Back <a href=\"/docs/kigumi-system/handbook/\">home</a>"},
		{"/docs/kigumi-system/handbook/onboarding.md", 301, "/docs/kigumi-system/handbook/onboarding"},
		{"/docs/kigumi-system/handbook/runbooks", 301, "/docs/kigumi-system/handbook/runbooks/"},
		{"/docs/kigumi-system/handbook/runbooks/", 200, "Index wins"}, // index.md before README.md
		{"/docs/kigumi-system/handbook/runbooks/README", 200, "Restart"},
		{"/docs/kigumi-system/handbook/runbooks/restart", 200, "Restart it."},
		{"/docs/kigumi-system/handbook/notes/", 200, `<a href="/docs/kigumi-system/handbook/notes/one">One</a>`}, // a folder without a page
		{"/docs/kigumi-system/handbook/nope", 404, "Page not found in this documentation"},
		{"/docs/kigumi-system/handbook", 301, "/docs/kigumi-system/handbook/"},
		{"/docs/default/secret/", 404, "don&#39;t have access"},
		{"/docs/default/nothing/", 404, "don&#39;t have access"},
		{"/docs/default/broken/", 503, "no docs source handles svn"},
		{"/docs/Bad/x/", 404, "Page not found."},
	} {
		rec := wd.get(tc.path)
		got := rec.Body.String()
		if rec.Code == 301 {
			got = rec.Header().Get("Location")
		}
		if rec.Code != tc.code || !strings.Contains(got, tc.want) {
			t.Errorf("%s: %d %q, want %d with %q", tc.path, rec.Code, got, tc.code, tc.want)
		}
	}
}

func TestBacklinksAndTitles(t *testing.T) {
	wd := newWorld(t)
	body := wd.get("/docs/kigumi-system/handbook/onboarding").Body.String()
	mustContain(t, "onboarding", body, "Linked from", `<a href="/docs/kigumi-system/handbook/">Handbook</a>`)
	// A page without a heading is named after its file.
	body = wd.get("/docs/kigumi-system/handbook/runbooks/restart").Body.String()
	mustContain(t, "restart", body, "<title>Restart · Handbook</title>")
}

func TestRelated(t *testing.T) {
	wd := newWorld(t)
	body := wd.get("/docs/default/receipts-runbook/").Body.String()
	mustContain(t, "runbook", body, "Related docs", `<a href="/docs/ops/receipts-design/">Receipts design</a>`)
	mustNotContain(t, "runbook", body, "/docs/default/secret/", "/docs/default/mk/", `<a href="/docs/default/receipts-runbook/">Receipts runbook</a></li>`)
	// A doc about nothing has no related docs.
	mustNotContain(t, "handbook", wd.get("/docs/kigumi-system/handbook/").Body.String(), "Related docs")
}

func TestProblems(t *testing.T) {
	wd := newWorld(t)
	body := wd.get("/docs/kigumi-system/handbook/-/problems").Body.String()
	mustContain(t, "problems", body, "<code>missing.md</code>", "<code>../../etc/passwd</code>")
	mustNotContain(t, "problems", body, "javascript")
}

func TestFiles(t *testing.T) {
	wd := newWorld(t)
	rec := wd.get("/docs/kigumi-system/handbook/img/logo.png")
	if rec.Code != 200 || rec.Body.String() != "PNG" || rec.Header().Get("Content-Type") != "image/png" {
		t.Fatalf("logo: %d %q %q", rec.Code, rec.Body, rec.Header().Get("Content-Type"))
	}
	if csp := rec.Header().Get("Content-Security-Policy"); !strings.Contains(csp, "sandbox") {
		t.Errorf("file CSP = %q", csp)
	}
	// HTML from a source is never served as HTML: it is shown as code, or
	// served as text.
	rec = wd.get("/docs/kigumi-system/handbook/page.html")
	mustContain(t, "page.html", rec.Body.String(), `&lt;<span class="k-hl-tag">script</span>&gt;alert(<span class="k-hl-number">1</span>)`, `href="/docs/kigumi-system/handbook/page.html?raw"`)
	mustNotContain(t, "page.html", rec.Body.String(), "<script>alert")
	rec = wd.get("/docs/kigumi-system/handbook/page.html?raw")
	if rec.Code != 200 || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/plain") {
		t.Fatalf("page.html raw: %d %q", rec.Code, rec.Header().Get("Content-Type"))
	}
	// A text file is code on a page of the doc; a binary is a download.
	rec = wd.get("/docs/kigumi-system/handbook/config/example.yaml")
	mustContain(t, "example.yaml", rec.Body.String(), `<code><span class="k-hl-tag">key</span>: <span class="k-hl-number">&lt;value&gt;</span>`, ">Handbook</a>")
	rec = wd.get("/docs/kigumi-system/handbook/config/blob.bin")
	if rec.Header().Get("Content-Type") != "application/octet-stream" || rec.Header().Get("Content-Disposition") != "attachment" {
		t.Fatalf("blob.bin: %q %q", rec.Header().Get("Content-Type"), rec.Header().Get("Content-Disposition"))
	}
	// A folder of files only lists them.
	rec = wd.get("/docs/kigumi-system/handbook/config/")
	mustContain(t, "config/", rec.Body.String(), `<a href="/docs/kigumi-system/handbook/config/example.yaml">example.yaml</a>`)
	if rec := wd.get("/docs/kigumi-system/handbook/img/other.png"); rec.Code != 404 {
		t.Fatalf("a file the source does not list: %d", rec.Code)
	}
}

func TestMkdocs(t *testing.T) {
	wd := newWorld(t)
	body := wd.get("/docs/default/mk/").Body.String()
	mustContain(t, "mkdocs", body, "Welcome", `href="/docs/default/mk/guides/a">First</a>`, `href="/docs/default/mk/guides/b">B</a>`,
		"<summary>Guides</summary>", `href="https://example.com"`)
	// Navigation in mkdocs.yml's order.
	if strings.Index(body, ">B</a>") > strings.Index(body, ">First</a>") {
		t.Errorf("nav out of order")
	}
	if rec := wd.get("/docs/default/mk/outside"); rec.Code != 404 {
		t.Errorf("a page outside docs_dir: %d", rec.Code)
	}
}

func TestCache(t *testing.T) {
	wd := newWorld(t)
	wd.get("/docs/kigumi-system/handbook/")
	reads := wd.reads
	wd.get("/docs/kigumi-system/handbook/onboarding")
	if wd.trees != 1 || wd.reads != reads {
		t.Fatalf("an unchanged tree is read again: %d trees, %d reads", wd.trees, wd.reads-reads)
	}
	wd.mu.Lock()
	wd.files["fs:handbook/main"]["onboarding.md"] = "# Changed\n"
	wd.rev["fs:handbook/main"] = "x"
	wd.mu.Unlock()
	mustContain(t, "changed", wd.get("/docs/kigumi-system/handbook/onboarding").Body.String(), "Changed")
}

// A page and its images, asked for together, share one look at the tree;
// a change shows once treeFresh is up.
func TestFresh(t *testing.T) {
	wd := newWorld(t)
	wd.s.sites.fresh = time.Hour
	wd.get("/docs/kigumi-system/handbook/onboarding")
	for range 5 {
		if rec := wd.get("/docs/kigumi-system/handbook/img/logo.png"); rec.Code != 200 {
			t.Fatalf("logo: %d", rec.Code)
		}
	}
	if wd.asks != 1 {
		t.Fatalf("a page and five images ask for the tree %d times, want 1", wd.asks)
	}
	wd.mu.Lock()
	wd.files["fs:handbook/main"]["onboarding.md"] = "# Changed\n"
	wd.rev["fs:handbook/main"] = "x"
	wd.mu.Unlock()
	mustNotContain(t, "fresh", wd.get("/docs/kigumi-system/handbook/onboarding").Body.String(), "Changed")
	wd.s.sites.fresh = 0
	mustContain(t, "stale", wd.get("/docs/kigumi-system/handbook/onboarding").Body.String(), "Changed")
	if wd.asks != 2 {
		t.Fatalf("tree asked %d times, want 2", wd.asks)
	}
}

func TestHub(t *testing.T) {
	wd := newWorld(t)
	body := wd.get("/docs/").Body.String()
	mustContain(t, "hub", body, "Featured", "All docs", `href="/docs/kigumi-system/handbook/"`, `href="/docs/default/receipts-runbook/"`, "How we work")
	mustNotContain(t, "hub", body, "secret")
	if strings.Index(body, "Handbook") > strings.Index(body, "All docs") {
		t.Errorf("featured docs are not first")
	}
	if all := body[strings.Index(body, "All docs"):]; !strings.Contains(all, `href="/docs/kigumi-system/handbook/"`) {
		t.Errorf("all docs leaves out the featured ones")
	}
	body = wd.get("/docs/?type=runbook").Body.String()
	mustContain(t, "type", body, "Receipts runbook")
	mustNotContain(t, "type", body, "Featured", "/docs/kigumi-system/handbook/")
	body = wd.get("/docs/?entity=component:default/receipts").Body.String()
	mustContain(t, "entity", body, "Receipts runbook")
	mustNotContain(t, "entity", body, `href="/docs/default/mk/"`)
	body = wd.get("/docs/?q=work").Body.String()
	mustContain(t, "q", body, "Handbook")
	mustNotContain(t, "q", body, "Receipts runbook")
	body = wd.get("/docs/?owner=group:default/dev").Body.String()
	mustContain(t, "owner", body, "Receipts runbook")
}

func TestEditLinks(t *testing.T) {
	wd := newWorld(t)
	wd.edit["fs:handbook/main"] = "https://git.example.com/acme/handbook/edit/main/main/{path}"
	wd.edit["fs:handbook/mk"] = "https://git.example.com/acme/handbook/edit/main/mk/{path}"
	wd.edit["fs:handbook/receipts"] = "javascript:alert(1)//{path}"
	for path, want := range map[string]string{
		"/docs/kigumi-system/handbook/runbooks/restart":    "https://git.example.com/acme/handbook/edit/main/main/runbooks/restart.md",
		"/docs/kigumi-system/handbook/runbooks/":           "https://git.example.com/acme/handbook/edit/main/main/runbooks/index.md",
		"/docs/kigumi-system/handbook/config/example.yaml": "https://git.example.com/acme/handbook/edit/main/main/config/example.yaml",
		"/docs/default/mk/guides/a":                        "https://git.example.com/acme/handbook/edit/main/mk/docs/guides/a.md", // under docs_dir
	} {
		body := wd.get(path).Body.String()
		mustContain(t, path, body,
			`<a href="`+want+`" target="_blank" rel="noopener noreferrer" title="Edit on git.example.com">`, "Edit page")
	}
	// The doc's entity is always a menu item; a bad pattern gives no Edit link.
	body := wd.get("/docs/default/receipts-runbook/").Body.String()
	mustContain(t, "bad pattern", body, `<a href="/catalog/documentation/default/receipts-runbook">`, "Open in catalog")
	mustNotContain(t, "bad pattern", body, "javascript:", "Edit page")

	var page struct{ EditHref *string }
	json.Unmarshal(wd.get("/api/docs/docs/kigumi-system/handbook/page?path=onboarding").Body.Bytes(), &page)
	if page.EditHref == nil || *page.EditHref != "https://git.example.com/acme/handbook/edit/main/main/onboarding.md" {
		t.Fatalf("api editHref: %v", page.EditHref)
	}
	page.EditHref = nil
	json.Unmarshal(wd.get("/api/docs/docs/default/receipts-runbook/page?path=").Body.Bytes(), &page)
	if page.EditHref != nil {
		t.Fatalf("api editHref for a bad pattern: %s", *page.EditHref)
	}
}

func TestTabAPI(t *testing.T) {
	wd := newWorld(t)
	var list struct{ Items []docItem }
	rec := wd.get("/api/docs/docs?entity=component:default/receipts")
	json.Unmarshal(rec.Body.Bytes(), &list)
	if rec.Code != 200 || len(list.Items) != 2 || list.Items[1].Name != "receipts-runbook" || list.Items[1].Href != "/docs/default/receipts-runbook/" {
		t.Fatalf("tab list: %d %s", rec.Code, rec.Body)
	}
	// An instance's tab has the docs of what it is an instance of.
	if err := wd.s.applyConfig([]byte(`{"featured": {"namespaces": ["kigumi-system"]}, "entityTab": {"match": {"kinds": ["Component", "Instance"]}}}`)); err != nil {
		t.Fatal(err)
	}
	rec = wd.get("/api/docs/docs?entity=instance:default/receipts-prod")
	json.Unmarshal(rec.Body.Bytes(), &list)
	if rec.Code != 200 || len(list.Items) != 2 || list.Items[1].Name != "receipts-runbook" {
		t.Fatalf("instance tab list: %d %s", rec.Code, rec.Body)
	}
	rec = wd.get("/api/docs/docs?entity=component:default/billing")
	json.Unmarshal(rec.Body.Bytes(), &list)
	if rec.Code != 200 || len(list.Items) != 0 {
		t.Fatalf("no docs: %d %s", rec.Code, rec.Body)
	}
	for path, code := range map[string]int{
		"/api/docs/docs?entity=component:default/private":           404,
		"/api/docs/docs?entity=system:default/billing":              404, // no tab
		"/api/docs/docs?entity=bad":                                 400,
		"/api/docs/docs/default/secret/page":                        404,
		"/api/docs/docs/default/receipts-runbook/page?path=missing": 404,
		"/api/docs/nope": 404,
	} {
		if rec := wd.get(path); rec.Code != code {
			t.Errorf("%s: %d, want %d", path, rec.Code, code)
		}
	}
	var page struct {
		Title, HTML, Href string
		TOC               []heading
	}
	rec = wd.get("/api/docs/docs/kigumi-system/handbook/page?path=")
	json.Unmarshal(rec.Body.Bytes(), &page)
	if !slices.Equal(page.TOC, []heading{{2, "teams", "Teams"}, {3, "more", "More"}}) {
		t.Errorf("toc: %+v", page.TOC)
	}
	rec = wd.get("/api/docs/docs/default/receipts-runbook/page?path=")
	json.Unmarshal(rec.Body.Bytes(), &page)
	if rec.Code != 200 || page.Title != "Receipts runbook" || !strings.Contains(page.HTML, `<a href="/catalog/component/default/receipts">service</a>`) {
		t.Fatalf("page: %d %s", rec.Code, rec.Body)
	}
	// A page in a folder: the doc's navigation, with it current and its
	// section open.
	var nav struct {
		Path, Base string
		Nav        []*navView
	}
	rec = wd.get("/api/docs/docs/kigumi-system/handbook/page?path=runbooks/restart")
	json.Unmarshal(rec.Body.Bytes(), &nav)
	runbooks := func() *navView {
		for _, n := range nav.Nav {
			if n.Title == "Index wins" { // runbooks/, by its index.md
				return n
			}
		}
		return nil
	}()
	if rec.Code != 200 || nav.Path != "runbooks/restart" || nav.Base != "/docs/kigumi-system/handbook/" || runbooks == nil || !runbooks.Open ||
		!slices.ContainsFunc(runbooks.Children, func(n *navView) bool { return n.Current && n.Href == "/docs/kigumi-system/handbook/runbooks/restart" }) {
		t.Fatalf("nav: %d %s", rec.Code, rec.Body)
	}
	if rec := wd.get("/api/docs/docs"); rec.Code != 200 || !strings.Contains(rec.Body.String(), "handbook") {
		t.Fatalf("all: %d %s", rec.Code, rec.Body)
	}
}

func TestConfig(t *testing.T) {
	for cfg, ok := range map[string]bool{
		`{}`: true,
		`{"featured": {"namespaces": ["kigumi-system"]}, "entityTab": {"match": {"kinds": ["Component"], "types": ["service"], "annotations": {"a": "*"}}}}`: true,
		`{"featured": {"namespaces": ["Bad"]}}`: false,
		`{"entityTab": {}}`:                     false,
		`{"other": 1}`:                          false,
		`[]`:                                    false,
	} {
		err := newServer(testToken).applyConfig([]byte(cfg))
		if (err == nil) != ok {
			t.Errorf("%s: %v", cfg, err)
		}
	}
	wd := newWorld(t)
	rec := wd.get("/_kigumi/cap/catalog-entity-ui.v1/extensions")
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"element":"docs-tab"`) {
		t.Fatalf("extensions: %d %s", rec.Code, rec.Body)
	}
}

// extensions asks s for its extensions as the catalog does, with hdr as
// header names and values.
func extensions(s *server, hdr ...string) *httptest.ResponseRecorder {
	req := httptest.NewRequest("GET", "/_kigumi/cap/catalog-entity-ui.v1/extensions", nil)
	req.Header.Set("Authorization", "Bearer "+testToken)
	for i := 0; i+1 < len(hdr); i += 2 {
		req.Header.Set(hdr[i], hdr[i+1])
	}
	rec := httptest.NewRecorder()
	contracts.Handler(s).ServeHTTP(rec, req)
	return rec
}

func TestExtensionTabs(t *testing.T) {
	// Every Documentation entity gets one tab, Pages, whatever entityTab
	// says, from a catalog that applies not. One that does not gets Docs on
	// Documentation when entityTab is on every kind, and no Docs when it
	// has a not.
	for _, tc := range []struct{ cfg, withNot, without string }{
		{`{}`, `pages:{"kinds":["Documentation"]}`, `pages:{"kinds":["Documentation"]}`},
		{`{"entityTab": {"match": {"kinds": ["Component"]}}}`,
			`pages:{"kinds":["Documentation"]} docs:{"kinds":["Component"]}`,
			`pages:{"kinds":["Documentation"]} docs:{"kinds":["Component"]}`},
		{`{"entityTab": {"match": {"kinds": ["component", "documentation"]}}}`,
			`pages:{"kinds":["Documentation"]} docs:{"kinds":["component"]}`,
			`pages:{"kinds":["Documentation"]} docs:{"kinds":["component"]}`},
		{`{"entityTab": {"match": {"kinds": ["Documentation"]}}}`, `pages:{"kinds":["Documentation"]}`, `pages:{"kinds":["Documentation"]}`},
		{`{"entityTab": {"match": {"types": ["service"]}}}`,
			`pages:{"kinds":["Documentation"]} docs:{"types":["service"],"not":[{"kinds":["Documentation"]}]}`,
			`docs:{"types":["service"]}`},
		{`{"entityTab": {"match": {"kinds": ["component"], "not": [{"types": ["library"]}]}}}`,
			`pages:{"kinds":["Documentation"]} docs:{"kinds":["component"],"not":[{"types":["library"]}]}`,
			`pages:{"kinds":["Documentation"]}`},
		{`{"entityTab": {"match": {"not": [{"types": ["library"]}]}}}`,
			`pages:{"kinds":["Documentation"]} docs:{"not":[{"types":["library"]},{"kinds":["Documentation"]}]}`,
			`pages:{"kinds":["Documentation"]}`},
	} {
		s := newServer(testToken)
		if err := s.applyConfig([]byte(tc.cfg)); err != nil {
			t.Fatal(err)
		}
		for _, v := range []struct {
			header, want string
		}{{"not", tc.withNot}, {"", tc.without}} {
			hdr := []string{}
			if v.header != "" {
				hdr = []string{"Kigumi-Match", v.header}
			}
			rec := extensions(s, hdr...)
			var out struct {
				Items []struct {
					ID    string
					Match json.RawMessage
				}
			}
			json.Unmarshal(rec.Body.Bytes(), &out)
			var got []string
			for _, it := range out.Items {
				got = append(got, it.ID+":"+string(it.Match))
			}
			if strings.Join(got, " ") != v.want {
				t.Errorf("%s, Kigumi-Match %q:\n got %s\nwant %s", tc.cfg, v.header, strings.Join(got, " "), v.want)
			}
			if rec.Header().Get("Vary") != "Kigumi-Match" {
				t.Errorf("no Vary")
			}
		}
	}
	// The answers differ, and so do their ETags.
	s := newServer(testToken)
	s.applyConfig([]byte(`{"entityTab": {"match": {"types": ["service"]}}}`))
	with := extensions(s, "Kigumi-Match", "not").Header().Get("ETag")
	if rec := extensions(s, "If-None-Match", with); rec.Code != 200 {
		t.Errorf("the ETag with not matches the answer without: %d", rec.Code)
	}
	if err := newServer(testToken).applyConfig([]byte(`{"entityTab": {"match": {"not": [{}]}}}`)); err == nil || !strings.Contains(err.Error(), "entityTab.match.not[0]") {
		t.Errorf("empty not entry: %v", err)
	}

	// A doc's tab lists the doc itself, and the tab shows its pages.
	wd := newWorld(t)
	var list struct{ Items []docItem }
	rec := wd.get("/api/docs/docs?entity=documentation:default/receipts-runbook")
	json.Unmarshal(rec.Body.Bytes(), &list)
	if rec.Code != 200 || len(list.Items) != 1 || list.Items[0].Name != "receipts-runbook" || list.Items[0].Href != "/docs/default/receipts-runbook/" {
		t.Fatalf("a doc's tab: %d %s", rec.Code, rec.Body)
	}
	if rec := wd.get("/api/docs/docs?entity=documentation:default/secret"); rec.Code != 404 {
		t.Fatalf("a doc the user may not read: %d", rec.Code)
	}
}

func TestAssets(t *testing.T) {
	wd := newWorld(t)
	for _, a := range []string{"docs.css", "docs.js", "tab.js"} {
		if rec := wd.get("/docs/-/assets/" + a); rec.Code != 200 {
			t.Errorf("%s: %d", a, rec.Code)
		}
	}
	if !slices.Contains(manifestPublic(t, wd), "/-/assets/") {
		t.Errorf("the assets are not public")
	}
}

func manifestPublic(t *testing.T, wd *world) []string {
	var m struct{ Public []string }
	json.Unmarshal(wd.get("/_kigumi/manifest").Body.Bytes(), &m)
	return m.Public
}

func TestProtocol(t *testing.T) {
	s := newServer(testToken)
	call := func(method, path, body, token string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		rec := httptest.NewRecorder()
		contracts.Handler(s).ServeHTTP(rec, req)
		return rec
	}
	if rec := call("GET", "/_kigumi/manifest", "", "wrong"); rec.Code != http.StatusUnauthorized {
		t.Fatalf("wrong token: %d", rec.Code)
	}
	if rec := call("GET", "/_kigumi/health", "", testToken); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("health before config: %d", rec.Code)
	}
	if rec := call("PUT", "/_kigumi/config", `{"other": 1}`, testToken); rec.Code != http.StatusBadRequest {
		t.Fatalf("bad config: %d", rec.Code)
	}
	if rec := call("PUT", "/_kigumi/config", `{}`, testToken); rec.Code != http.StatusNoContent {
		t.Fatalf("config: %d %s", rec.Code, rec.Body)
	}
	if rec := call("GET", "/_kigumi/health", "", testToken); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `{"type":"Configured","status":"True","reason":"Configured"`) {
		t.Fatalf("health: %d %s", rec.Code, rec.Body)
	}
	// The API is for signed-in users.
	if rec := call("GET", "/api/docs/docs", "", testToken); rec.Code != http.StatusUnauthorized {
		t.Fatalf("API without a user: %d", rec.Code)
	}
}

func TestPresence(t *testing.T) {
	wd := newWorld(t)
	for ref, want := range map[string]string{
		"component:default/receipts":             `{"items":{"docs":{"present":true}}}`,
		"component:default/billing":              `{"items":{"docs":{"present":false}}}`,
		"instance:default/receipts-prod":         `{"items":{"docs":{"present":true}}}`, // its component's
		"documentation:default/receipts-runbook": `{"items":{}}`,                        // Pages always has the doc's pages
	} {
		rec := wd.get("/_kigumi/cap/catalog-entity-ui.v1/presence?entity=" + ref)
		if rec.Code != 200 || strings.TrimSpace(rec.Body.String()) != want {
			t.Errorf("%s: %d %s, want %s", ref, rec.Code, rec.Body, want)
		}
	}
	for ref, code := range map[string]int{"component:default/private": 404, "bad": 400} {
		if rec := wd.get("/_kigumi/cap/catalog-entity-ui.v1/presence?entity=" + ref); rec.Code != code {
			t.Errorf("%s: %d, want %d", ref, rec.Code, code)
		}
	}
	// Only the Docs tab declares presence.
	var out struct {
		Items []struct {
			ID       string
			Presence bool
		}
	}
	json.Unmarshal(extensions(wd.s, "Kigumi-Match", "not").Body.Bytes(), &out)
	for _, it := range out.Items {
		if it.Presence != (it.ID == "docs") {
			t.Errorf("%s: presence %v", it.ID, it.Presence)
		}
	}
}

func TestServerDrawnDiagrams(t *testing.T) {
	wd := newWorld(t)
	wd.files["fs:handbook/receipts"]["README.md"] = "# Receipts\n\n```d2\na -> b\n```\n\n```d2\nbad\n```\n\n```mermaid\ngraph LR\n```\n"

	// No provider: the block is code, the mermaid one the browser's.
	page := wd.get("/docs/default/receipts-runbook/").Body.String()
	mustContain(t, "no provider", page, `<code class="language-d2">a <span class="k-hl-keyword">-&gt;</span> b`, `data-diagram="mermaid"`)
	mustNotContain(t, "no provider", page, "/-/diagrams/")

	// A provider appears: the page is rendered again, with images.
	wd.mu.Lock()
	wd.diagrams = true
	wd.mu.Unlock()
	wd.s.provs.cur = nil
	page = wd.get("/docs/default/receipts-runbook/").Body.String()
	key, bad := diagramKey("d2", "a -> b\n"), diagramKey("d2", "bad\n")
	mustContain(t, "provider", page,
		`<figure class="doc-diagram" data-diagram="d2"><img src="/docs/-/diagrams/`+key+`.svg" alt="d2 diagram" loading="lazy"><pre hidden><code class="language-d2">a <span class="k-hl-keyword">-&gt;</span> b`,
		`<figure class="doc-diagram" data-diagram="mermaid"><img src="/docs/-/diagrams/`+diagramKey("mermaid", "graph LR\n")+`.svg"`, // the provider lists it
	)

	rec := wd.get("/docs/-/diagrams/" + key + ".svg?theme=dark")
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "image/svg+xml" || rec.Header().Get("Content-Security-Policy") != fileCSP ||
		!strings.Contains(rec.Body.String(), "<text>dark</text>") {
		t.Fatalf("diagram: %d %v %s", rec.Code, rec.Header(), rec.Body)
	}
	wd.get("/docs/-/diagrams/" + key + ".svg?theme=dark")
	if rec := wd.get("/docs/-/diagrams/" + key + ".svg"); !strings.Contains(rec.Body.String(), "<text>light</text>") {
		t.Errorf("light: %s", rec.Body)
	}
	if wd.draws != 2 {
		t.Errorf("drawn %d times, want once per theme", wd.draws)
	}

	// One that cannot be drawn is an image of why, not kept by the browser.
	rec = wd.get("/docs/-/diagrams/" + bad + ".svg")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "draw this diagram: unexpected &lt;bad&gt; on line 1") || rec.Header().Get("Cache-Control") != "no-store" {
		t.Errorf("bad source: %d %v %s", rec.Code, rec.Header(), rec.Body)
	}
	// A key no page showed, or not a key.
	if rec := wd.get("/docs/-/diagrams/" + diagramKey("d2", "x") + ".svg"); !strings.Contains(rec.Body.String(), "not ready") {
		t.Errorf("unknown key: %s", rec.Body)
	}
	if rec := wd.get("/docs/-/diagrams/not-a-key.svg"); rec.Code != http.StatusNotFound {
		t.Errorf("not a key: %d", rec.Code)
	}
}

// A burst of catalog changes asks for one sweep, at once.
func TestReindexSoon(t *testing.T) {
	s := newServer(testToken)
	s.reindexSoon()
	s.reindexSoon()
	select {
	case <-s.reindex:
	default:
		t.Fatal("no sweep asked for")
	}
	select {
	case <-s.reindex:
		t.Fatal("a burst asked for two sweeps")
	default:
	}
}

// TestSourceDown: a docs source that is down is that, and not links nobody
// handles; once it is back, its docs show without a restart, and one that
// goes down keeps the links it handles.
func TestSourceDown(t *testing.T) {
	wd := newWorld(t)
	status := func(s string) {
		wd.mu.Lock()
		wd.sourceStatus = s
		wd.mu.Unlock()
		wd.s.provs.mu.Lock()
		if c := wd.s.provs.cur; c != nil {
			c.at = c.at.Add(-providersRetry)
		}
		wd.s.provs.mu.Unlock()
	}
	const page = "/docs/default/receipts-runbook/"
	status("starting")
	rec := wd.get(page)
	if rec.Code != http.StatusServiceUnavailable {
		t.Errorf("down since the start: %d", rec.Code)
	}
	mustContain(t, "down since the start", rec.Body.String(), "Documentation source Files is unavailable right now. Try again in a moment.")
	status("")
	if rec := wd.get(page); rec.Code != http.StatusOK {
		t.Fatalf("back: %d %s", rec.Code, rec.Body)
	}
	// Known by now: an unhandled scheme is still nobody's.
	status("unhealthy")
	wd.s.provs.mu.Lock()
	wd.s.provs.cur.at = wd.s.provs.cur.at.Add(-providersTTL)
	wd.s.provs.mu.Unlock()
	p, err := wd.s.providers(context.Background(), false)
	if err != nil || p.byScheme["fs"] != "docs-source-fs" || !p.partial || len(p.down) != 0 {
		t.Errorf("went down: %+v %v", p, err)
	}
	mustContain(t, "no source", wd.get("/docs/default/broken/").Body.String(), "no docs source handles svn: links")
}
