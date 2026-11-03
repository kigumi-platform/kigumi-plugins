package main

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func jwt(payload string) string {
	enc := base64.RawURLEncoding.EncodeToString
	return enc([]byte(`{"alg":"none"}`)) + "." + enc([]byte(payload)) + ".sig"
}

func uiServer(t *testing.T) *server {
	t.Helper()
	s, _ := newTestServer(t)
	root := t.TempDir()
	writeFile(t, root, "all.yaml", relFixture)
	writeFile(t, root, "evil.yaml", `apiVersion: kigumi/v1
kind: Component
metadata:
  name: evil
  title: "<script>alert('t')</script>"
  description: "<img src=x onerror=alert(1)>"
  labels: {"a<b": "c&d"}
spec: {type: "<b>x</b>"}
`)
	configure(t, s, root, "")
	return s
}

func get(s *server, path string, hdr ...string) *httptest.ResponseRecorder {
	return call(s, "GET", path, "", testToken, hdr...)
}

func TestUIList(t *testing.T) {
	s := uiServer(t)
	rec := get(s, "/catalog/")
	if rec.Code != 200 || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/html") {
		t.Fatalf("%d %s", rec.Code, rec.Header().Get("Content-Type"))
	}
	body := rec.Body.String()
	for _, want := range []string{
		`href="/catalog/component/default/payments"`, `href="/catalog/api/ext/bank-api"`,
		`href="/catalog/?kind=Group"`, `href="/catalog/problems"`, `name="q"`, `action="/catalog/"`,
		`>Payments Service</a> <span class="k-muted aka">(payments)</span>`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %q", want)
		}
	}
	if strings.Contains(body, "<script>") {
		t.Error("<script> in output")
	}
	if strings.Contains(body, `>ledger</a> <span class="k-muted aka">`) {
		t.Error("name repeated for an entity without a title")
	}
	for title, want := range map[string]bool{"": false, "Payments": false, "PAYMENTS": false, "Payments Service": true} {
		if got := (Metadata{Name: "payments", Title: title}).TitleDiffers(); got != want {
			t.Errorf("TitleDiffers(%q) = %v", title, got)
		}
	}
	if strings.Contains(body, "<main") {
		t.Error("nested <main> inside the shell")
	}
	if !strings.Contains(body, `<form class="k-toolbar"`) {
		t.Error("search form is not a k-toolbar")
	}
	for _, want := range []string{`href="/_kigumi/ui/kit.css"`, `<script type="module" blocking="render" src="/_kigumi/ui/shell.js"></script>`, "<kigumi-shell>", "</kigumi-shell>"} {
		if !strings.Contains(body, want) {
			t.Errorf("shell: missing %q", want)
		}
	}
	if strings.Contains(body, "<header") || strings.Contains(body, "--accent") {
		t.Error("own header or token CSS still present")
	}

	body = get(s, "/catalog/?kind=group").Body.String()
	if !strings.Contains(body, "team-a") || strings.Contains(body, `href="/catalog/component/default/payments"`) {
		t.Errorf("kind filter wrong")
	}
	body = get(s, "/catalog/?q=ledg").Body.String()
	if !strings.Contains(body, "ledger") || strings.Contains(body, `href="/catalog/component/default/payments"`) {
		t.Errorf("search wrong")
	}
	if body := get(s, "/catalog/?q=zzzz").Body.String(); !strings.Contains(body, "No entities") {
		t.Error("empty state missing")
	}
}

func TestUIDetail(t *testing.T) {
	s := uiServer(t)
	rec := get(s, "/catalog/component/default/payments")
	if rec.Code != 200 {
		t.Fatalf("%d", rec.Code)
	}
	body := rec.Body.String()
	for _, want := range []string{
		`<h1>Payments Service <span class="k-muted aka">(payments)</span></h1>`, "Handles Cards", "tier", "gold",
		"type: service", "owner: group:default/team-a", // spec as YAML
		"ownedBy", `href="/catalog/group/default/team-a"`,
		"dependsOn", `href="/catalog/component/default/ledger"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %q in detail page", want)
		}
	}
	// consumesApi points at a missing entity: shown, but not as a link.
	if !strings.Contains(body, "api:default/bank-api") || strings.Contains(body, `href="/catalog/api/default/bank-api"`) {
		t.Error("dangling relation should be text, not a link")
	}
	if rec := get(s, "/catalog/Component/default/PAYMENTS"); rec.Code != 200 {
		t.Errorf("case-insensitive lookup: %d", rec.Code)
	}
}

func TestUIEntityMenu(t *testing.T) {
	body := get(uiServer(t), "/catalog/component/default/payments").Body.String()
	for _, want := range []string{
		`<details class="k-menu">`, `href="/_kigumi/ui/icons.svg#i-more"`,
		`href="/catalog/component/default/payments/source"`,
		`href="/catalog/component/default/payments/source?format=json"`,
		`href="/catalog/component/default/payments/source?raw=1" download="payments.yaml"`,
		`data-k-copy="entity-ref"`, `<span id="entity-ref" hidden>component:default/payments</span>`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %q", want)
		}
	}
}

func TestUISource(t *testing.T) {
	s := uiServer(t)
	rec := get(s, "/catalog/component/default/payments/source")
	if rec.Code != 200 || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/html") {
		t.Fatalf("yaml page: %d %s", rec.Code, rec.Header().Get("Content-Type"))
	}
	body := rec.Body.String()
	for _, want := range []string{
		"apiVersion: kigumi/v1\nkind: Component\nmetadata:\n  name: payments\n",
		"relations:", "targetRef: group:default/team-a",
		`<a href="/catalog/component/default/payments/source" aria-current="page">YAML</a>`,
		`data-k-copy="entity-source"`, `<code id="entity-source">`,
		`href="/catalog/component/default/payments/source?format=yaml&amp;raw=1" download="payments.yaml"`,
		`<kigumi-shell>`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("yaml page missing %q", want)
		}
	}
	code := body[strings.Index(body, `<code id="entity-source">`):]
	code = code[:strings.Index(code, "</code>")]
	if regexp.MustCompile(`(?mi)^\s*(source|line):`).MatchString(code) {
		t.Errorf("internal fields in the source: %s", code)
	}

	body = get(s, "/catalog/component/default/payments/source?format=json").Body.String()
	for _, want := range []string{`&#34;apiVersion&#34;: &#34;kigumi/v1&#34;`, `&#34;targetRef&#34;: &#34;group:default/team-a&#34;`,
		`<a href="/catalog/component/default/payments/source?format=json" aria-current="page">JSON</a>`} {
		if !strings.Contains(body, want) {
			t.Errorf("json page missing %q", want)
		}
	}

	rec = get(s, "/catalog/component/default/payments/source?format=json&raw=1")
	var e Entity
	if rec.Code != 200 || rec.Header().Get("Content-Type") != "application/json" || json.Unmarshal(rec.Body.Bytes(), &e) != nil || e.Metadata.Name != "payments" {
		t.Fatalf("json raw: %d %s %s", rec.Code, rec.Header().Get("Content-Type"), rec.Body)
	}
	if rec.Header().Get("X-Content-Type-Options") != "nosniff" || rec.Header().Get("Content-Disposition") != `inline; filename="payments.json"` {
		t.Errorf("json raw headers: %v", rec.Header())
	}
	rec = get(s, "/catalog/component/default/payments/source?raw=1")
	var m map[string]any
	if rec.Code != 200 || rec.Header().Get("Content-Type") != "application/yaml; charset=utf-8" || yaml.Unmarshal(rec.Body.Bytes(), &m) != nil || m["kind"] != "Component" {
		t.Fatalf("yaml raw: %d %s %s", rec.Code, rec.Header().Get("Content-Type"), rec.Body)
	}

	// The escaping fixture stays escaped in the page and verbatim in raw output.
	body = get(s, "/catalog/component/default/evil/source").Body.String()
	if strings.Contains(body, "<script>") || !strings.Contains(body, "&lt;script&gt;") {
		t.Error("source page not escaped")
	}
	if raw := get(s, "/catalog/component/default/evil/source?format=json&raw=1").Body.String(); !strings.Contains(raw, `\u003cscript\u003e`) {
		t.Errorf("raw json: %s", raw)
	}

	for _, p := range []string{"/catalog/component/default/payments/source?format=xml", "/catalog/component/default/nope/source", "/catalog/component/default/payments/other"} {
		if rec := get(s, p); rec.Code != 404 {
			t.Errorf("%s: %d", p, rec.Code)
		}
	}
}

func TestUIEntityTabs(t *testing.T) {
	s := uiServer(t)
	base := "/catalog/component/default/payments"
	for path, current := range map[string]string{base: "Overview", base + "/relations": "Relations", base + "/dependencies": "Dependencies"} {
		rec := get(s, path)
		if rec.Code != 200 {
			t.Fatalf("%s: %d", path, rec.Code)
		}
		body := rec.Body.String()
		for _, want := range []string{`<nav class="k-tabs" aria-label="Entity">`, `aria-current="page">` + current + `</a>`,
			`<details class="k-menu">`, `<span class="k-badge kind kind-component">Component</span>`} {
			if !strings.Contains(body, want) {
				t.Errorf("%s missing %q", path, want)
			}
		}
	}
}

func TestUIRelations(t *testing.T) {
	s := uiServer(t)
	body := get(s, "/catalog/component/default/payments/relations").Body.String()
	for _, want := range []string{
		`<svg viewBox=`, `role="img" aria-label="Relations of component:default/payments"`,
		`<g class="node center kind-component"`, `<a href="/catalog/group/default/team-a/relations"><g class="node kind-group"`,
		`<g class="node missing kind-api"`, `<title>api:default/bank-api (not in catalog)</title>`,
		`>ownedBy</text>`, `>dependsOn</text>`, `marker-end="url(#arrow)"`,
		`<a href="/catalog/component/default/payments/relations" aria-current="page">1 hop</a>`,
		`<span class="k-badge kind kind-resource">Resource</span>`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("relations missing %q", want)
		}
	}
	if strings.Contains(body, "ZgotmplZ") {
		t.Error("template rejected a value")
	}
	body = get(s, "/catalog/component/default/payments/relations?depth=2").Body.String()
	for _, want := range []string{`aria-current="page">2 hops</a>`, `<title>group:default/org</title>`,
		`<a href="/catalog/group/default/team-a/relations?depth=2">`} {
		if !strings.Contains(body, want) {
			t.Errorf("depth 2 missing %q", want)
		}
	}
	if rec := get(s, "/catalog/component/default/payments/relations?depth=3"); rec.Code != 404 {
		t.Errorf("depth 3: %d", rec.Code)
	}
	if body := get(s, "/catalog/group/default/org/relations").Body.String(); !strings.Contains(body, "<svg") {
		t.Error("org has a child group: want a graph")
	}
}

func TestUIDependencies(t *testing.T) {
	s := uiServer(t)
	body := get(s, "/catalog/component/default/payments/dependencies").Body.String()
	for _, want := range []string{
		"<h2>Depends on</h2>", `<a href="/catalog/component/default/ledger">ledger</a>`, `<a href="/catalog/resource/default/pg">pg</a>`,
		"<h2>Provides APIs</h2>", `<a href="/catalog/api/default/pay-api">pay-api</a>`,
		"<h2>Consumes APIs</h2>", `<td>api:default/bank-api</td><td colspan="5" class="k-muted">Not in the catalog</td>`,
		"<td>group:default/team-a</td>", // owner
	} {
		if !strings.Contains(body, want) {
			t.Errorf("dependencies missing %q", want)
		}
	}
	if strings.Contains(body, "Depended on by") {
		t.Error("empty section shown")
	}
	body = get(s, "/catalog/component/default/ledger/dependencies").Body.String()
	if !strings.Contains(body, "<h2>Depended on by</h2>") || !strings.Contains(body, `<a href="/catalog/component/default/payments">Payments Service</a>`) {
		t.Errorf("ledger dependents: %s", body)
	}
	if body := get(s, "/catalog/group/default/org/dependencies").Body.String(); !strings.Contains(body, "No dependencies or APIs.") {
		t.Error("empty state")
	}
}

func TestUIProblems(t *testing.T) {
	s := uiServer(t)
	rec := get(s, "/catalog/problems")
	body := rec.Body.String()
	if rec.Code != 200 || !strings.Contains(body, "all.yaml") || !strings.Contains(body, "api:default/bank-api") {
		t.Fatalf("%d %s", rec.Code, body)
	}
	s2, _ := newTestServer(t)
	configure(t, s2, t.TempDir(), "")
	if body := get(s2, "/catalog/problems").Body.String(); !strings.Contains(body, "No problems") {
		t.Error("empty state missing")
	}
}

func TestUINotFound(t *testing.T) {
	s := uiServer(t)
	for _, p := range []string{"/catalog/component/default/nope", "/catalog/nothing", "/catalog/a/b/c/d", "/other/", "/"} {
		rec := get(s, p)
		if rec.Code != 404 || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/html") {
			t.Errorf("%s: %d", p, rec.Code)
		}
	}
	if body := get(s, "/catalog/component/default/nope").Body.String(); !strings.Contains(body, `href="/catalog/"`) {
		t.Error("404 page should link back to the list")
	}
	rec := get(s, "/catalog")
	if rec.Code != http.StatusFound || rec.Header().Get("Location") != "/catalog/" {
		t.Errorf("no-slash mount: %d %q", rec.Code, rec.Header().Get("Location"))
	}
	if rec := call(s, "POST", "/catalog/", "", testToken); rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("POST: %d", rec.Code)
	}
}

func TestUIUnconfigured(t *testing.T) {
	s, _ := newTestServer(t)
	if rec := get(s, "/catalog/"); rec.Code != 503 {
		t.Fatal(rec.Code)
	}
}

func TestUIForwardedPrefix(t *testing.T) {
	s := uiServer(t)
	body := get(s, "/portal/cat/", "X-Forwarded-Prefix", "/portal/cat").Body.String()
	if !strings.Contains(body, `href="/portal/cat/component/default/payments"`) || strings.Contains(body, `"/catalog/`) {
		t.Errorf("links not built from X-Forwarded-Prefix")
	}
	if rec := get(s, "/portal/cat/problems", "X-Forwarded-Prefix", "/portal/cat/"); rec.Code != 200 {
		t.Errorf("trailing slash in prefix: %d", rec.Code)
	}
	for _, bad := range []string{"//evil.example", "javascript:alert(1)", "/a b", `/"onmouseover=`, "evil-prefix"} {
		rec := get(s, "/catalog/", "X-Forwarded-Prefix", bad)
		body := rec.Body.String()
		if rec.Code != 200 || strings.Contains(body, "evil.example") || strings.Contains(body, "onmouseover") || strings.Contains(body, "javascript") || !strings.Contains(body, `href="/catalog/problems"`) {
			t.Errorf("prefix %q: %d, not rejected", bad, rec.Code)
		}
	}
}

func TestUIEscapesEntityContent(t *testing.T) {
	s := uiServer(t)
	for _, p := range []string{"/catalog/", "/catalog/component/default/evil", "/catalog/?q=evil"} {
		body := get(s, p).Body.String()
		for _, raw := range []string{"<script>alert", "<img src=x", "<b>x</b>", "a<b", "c&d"} {
			if strings.Contains(body, raw) {
				t.Errorf("%s: unescaped %q", p, raw)
			}
		}
	}
	if body := get(s, "/catalog/component/default/evil").Body.String(); !strings.Contains(body, "&lt;script&gt;") {
		t.Error("expected escaped title")
	}
	// The search term is reflected into the page; it must be escaped too.
	if body := get(s, `/catalog/?q=%22%3E%3Cscript%3Ex`).Body.String(); strings.Contains(body, "<script>x") {
		t.Error("search term reflected unescaped")
	}
}

func TestUIListPages(t *testing.T) {
	s, _ := newTestServer(t)
	root := t.TempDir()
	var b strings.Builder
	for i := range 120 {
		fmt.Fprintf(&b, "---\napiVersion: kigumi/v1\nkind: Component\nmetadata: {name: c%03d}\nspec: {}\n", i)
	}
	b.WriteString("---\napiVersion: kigumi/v1\nkind: Group\nmetadata: {name: g}\nspec: {}\n")
	writeFile(t, root, "all.yaml", b.String())
	configure(t, s, root, "")
	rows := func(body string) int { return strings.Count(body, "<tr>\n<td>") }

	body := get(s, "/catalog/").Body.String()
	if rows(body) != 50 || !strings.Contains(body, "1–50 of 121") || !strings.Contains(body, `<a href="/catalog/?page=2" rel="next">`) ||
		strings.Contains(body, `rel="prev"`) {
		t.Fatalf("page 1: %d rows\n%s", rows(body), body)
	}
	body = get(s, "/catalog/?page=3").Body.String()
	if rows(body) != 21 || !strings.Contains(body, "101–121 of 121") || !strings.Contains(body, `<a href="/catalog/?page=2" rel="prev">`) ||
		strings.Contains(body, `rel="next"`) {
		t.Fatalf("page 3: %d rows", rows(body))
	}
	// Out of range or not a number: the nearest page.
	if body := get(s, "/catalog/?page=99").Body.String(); !strings.Contains(body, "101–121 of 121") {
		t.Error("page 99 should show the last page")
	}
	if body := get(s, "/catalog/?page=x").Body.String(); !strings.Contains(body, "1–50 of 121") {
		t.Error("page x should show the first page")
	}
	// Filters carry over to the page links; page 1 drops the page parameter.
	body = get(s, "/catalog/?kind=Component&q=c&page=2").Body.String()
	if !strings.Contains(body, "51–100 of 120") || !strings.Contains(body, `href="/catalog/?kind=Component&amp;q=c" rel="prev"`) ||
		!strings.Contains(body, `href="/catalog/?kind=Component&amp;page=3&amp;q=c" rel="next"`) {
		t.Errorf("filtered page 2:\n%s", body)
	}
	// A single page has no page links.
	if body := get(s, "/catalog/?kind=Group").Body.String(); !strings.Contains(body, "1–1 of 1") || strings.Contains(body, "Previous") {
		t.Error("single page")
	}
}
