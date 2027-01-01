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
		`<select name="kind">`, `<option value="group">Group (2)</option>`, `href="/catalog/problems"`, `name="q"`, `action="/catalog/"`,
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
	if strings.Contains(body, `class="kinds"`) || strings.Contains(body, `href="/catalog/?kind=`) {
		t.Error("kind links row still present")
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
		`<h1><span>Payments Service <span class="k-muted aka">(payments)</span></span></h1>`, "Handles Cards", "tier", "gold",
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
		`data-k-copy="entity-source"`, `<code id="entity-source" data-k-highlight="yaml">`,
		`href="/catalog/component/default/payments/source?format=yaml&amp;raw=1" download="payments.yaml"`,
		`<kigumi-shell>`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("yaml page missing %q", want)
		}
	}
	code := body[strings.Index(body, `<code id="entity-source"`):]
	code = code[:strings.Index(code, "</code>")]
	if regexp.MustCompile(`(?mi)^\s*(source|line):`).MatchString(code) {
		t.Errorf("internal fields in the source: %s", code)
	}

	body = get(s, "/catalog/component/default/payments/source?format=json").Body.String()
	for _, want := range []string{`&#34;apiVersion&#34;: &#34;kigumi/v1&#34;`, `&#34;targetRef&#34;: &#34;group:default/team-a&#34;`,
		`<a href="/catalog/component/default/payments/source?format=json" aria-current="page">JSON</a>`, `data-k-highlight="json"`} {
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
		for _, want := range []string{`<nav class="k-tabs" aria-label="Entity" data-entity="component:default/payments">`, `aria-current="page">` + current + `</a>`,
			`<details class="k-menu">`, `<span class="k-badge kind kind-component" title="Kind: Component"><svg aria-hidden="true"><use href="/catalog/assets/kinds.svg#kind-component"/></svg>Component</span>`} {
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
		`>ownedBy</text>`, `>dependsOn</text>`, `<marker id="arrow"`,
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
	body = get(s, "/catalog/component/default/payments/relations?depth=2&hide=group").Body.String()
	for _, want := range []string{`<a href="/catalog/component/default/payments/relations?hide=group"`,
		`/relations?depth=2&amp;hide=group"><g class="node`, `/relations?depth=2&amp;hide=group">Explore from here</a>`,
		`href="/catalog/component/default/payments/relations?depth=2" class="k-badge kind kind-group" data-kind="group" data-off aria-label="Show Group">`} {
		if !strings.Contains(body, want) {
			t.Errorf("filtered relations missing %q", want)
		}
	}
	if strings.Contains(body, `<g class="node kind-group"`) {
		t.Error("filtered relations still draw a group")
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
	if rec := get(s, "/catalog/group/default/org/dependencies"); rec.Code != 404 {
		t.Errorf("group dependencies: %d", rec.Code)
	}
}

const containsFixture = `apiVersion: kigumi/v1
kind: Domain
metadata: {name: commerce}
---
apiVersion: kigumi/v1
kind: Domain
metadata: {name: empty}
---
apiVersion: kigumi/v1
kind: Domain
metadata: {name: checkout}
spec: {subdomainOf: commerce}
---
apiVersion: kigumi/v1
kind: System
metadata: {name: billing}
spec: {domain: commerce}
---
apiVersion: kigumi/v1
kind: System
metadata: {name: card-processing}
spec: {domain: commerce, subsystemOf: billing}
---
apiVersion: kigumi/v1
kind: Component
metadata: {name: pay}
spec: {type: service, system: billing}
---
apiVersion: kigumi/v1
kind: Component
metadata: {name: pay-worker}
spec: {type: worker, system: billing, subcomponentOf: pay}
---
apiVersion: kigumi/v1
kind: API
metadata: {name: pay-api}
spec: {type: openapi, system: billing}
---
apiVersion: kigumi/v1
kind: Resource
metadata: {name: pay-db}
spec: {type: database, system: billing, dependsOn: [pay]}
`

func TestUIContains(t *testing.T) {
	s, _ := newTestServer(t)
	root := t.TempDir()
	writeFile(t, root, "all.yaml", containsFixture)
	configure(t, s, root, "")

	body := get(s, "/catalog/system/default/billing/contains").Body.String()
	for _, want := range []string{"<h2>Components</h2>", "<h2>APIs</h2>", "<h2>Resources</h2>", `<a href="/catalog/api/default/pay-api">`,
		`href="/catalog/system/default/billing/contains" aria-current="page"`} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %q in system page", want)
		}
	}
	if strings.Contains(body, "/billing/dependencies") {
		t.Error("dependencies tab on a system")
	}
	// A subsystem is listed apart, before the components.
	if i, j := strings.Index(body, "<h2>Subsystems</h2>"), strings.Index(body, "<h2>Components</h2>"); i < 0 || i > j || !strings.Contains(body, `<a href="/catalog/system/default/card-processing">`) {
		t.Error("system's subsystem missing")
	}
	body = get(s, "/catalog/domain/default/commerce/contains").Body.String()
	if !strings.Contains(body, "<h2>Systems</h2>") || !strings.Contains(body, `<a href="/catalog/system/default/billing">`) {
		t.Error("domain's system missing")
	}
	// A subdomain is listed apart, before the systems.
	if i, j := strings.Index(body, "<h2>Subdomains</h2>"), strings.Index(body, "<h2>Systems</h2>"); i < 0 || i > j || !strings.Contains(body, `<a href="/catalog/domain/default/checkout">`) {
		t.Error("domain's subdomain missing")
	}
	if body := get(s, "/catalog/domain/default/empty/contains").Body.String(); !strings.Contains(body, "Contains nothing.") {
		t.Error("empty state")
	}
	// A component with subcomponents has the tab, and lists them as such;
	// one without has none, though its address still answers.
	body = get(s, "/catalog/component/default/pay/dependencies").Body.String()
	if !strings.Contains(body, `href="/catalog/component/default/pay/contains"`) {
		t.Error("no contains tab on a component with a subcomponent")
	}
	body = get(s, "/catalog/component/default/pay/contains").Body.String()
	if !strings.Contains(body, "<h2>Subcomponents</h2>") || !strings.Contains(body, `<a href="/catalog/component/default/pay-worker">`) {
		t.Error("subcomponent missing")
	}
	if body := get(s, "/catalog/component/default/pay-worker").Body.String(); strings.Contains(body, "/pay-worker/contains") {
		t.Error("contains tab on a component without parts")
	}
	if body := get(s, "/catalog/component/default/pay-worker/contains").Body.String(); !strings.Contains(body, "Contains nothing.") {
		t.Error("a component's contains address without parts")
	}
	if body := get(s, "/catalog/api/default/pay-api/dependencies").Body.String(); !strings.Contains(body, "No dependencies.") {
		t.Error("empty dependencies")
	}
	for _, p := range []string{"/catalog/system/default/billing/dependencies", "/catalog/user/default/nobody/contains"} {
		if rec := get(s, p); rec.Code != 404 {
			t.Errorf("%s: %d", p, rec.Code)
		}
	}
}

func TestAuthzContainsHidesUnreadable(t *testing.T) {
	s, f := authzServer(t, containsFixture, "")
	f.deny = denyRefs("component:default/pay-worker")
	// A component whose only part the user may not read has no tab: the
	// part is not given away.
	if body := get(s, "/catalog/component/default/pay", userHdr, "a.b.c").Body.String(); strings.Contains(body, "/pay/contains") {
		t.Error("contains tab for an unreadable subcomponent")
	}
	f.deny = denyRefs("component:default/pay", "component:default/pay-worker")
	body := get(s, "/catalog/system/default/billing/contains", userHdr, "a.b.c").Body.String()
	if strings.Contains(body, "default/pay\"") || strings.Contains(body, "<h2>Components</h2>") || !strings.Contains(body, "<h2>APIs</h2>") {
		t.Errorf("unreadable part shown: %s", body)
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

// withoutPager is body without its pager, whose Rows choice has a
// selected option of its own.
func withoutPager(body string) string {
	before, rest, ok := strings.Cut(body, `<nav class="k-pager"`)
	if !ok {
		return body
	}
	_, after, _ := strings.Cut(rest, "</nav>")
	return before + after
}

func TestUIListPages(t *testing.T) {
	s, _ := newTestServer(t)
	root := t.TempDir()
	var b strings.Builder
	for i := range 120 {
		fmt.Fprintf(&b, "---\napiVersion: kigumi/v1\nkind: Component\nmetadata: {name: c%03d, tags: [t]}\nspec: {type: service, lifecycle: production, owner: g}\n", i)
	}
	b.WriteString("---\napiVersion: kigumi/v1\nkind: Group\nmetadata: {name: g}\nspec: {}\n")
	writeFile(t, root, "all.yaml", b.String())
	configure(t, s, root, "")
	rows := func(body string) int { return strings.Count(body, "<tr>\n<td>") }

	body := get(s, "/catalog/").Body.String()
	if rows(body) != 50 || !strings.Contains(body, "Showing 1–50 of 121") || !strings.Contains(body, `<a class="k-pager-link" href="/catalog/?page=2" rel="next"`) ||
		strings.Contains(body, `rel="prev"`) || !strings.Contains(body, `aria-label="Page 3" title="Page 3">3</a>`) {
		t.Fatalf("page 1: %d rows\n%s", rows(body), body)
	}
	body = get(s, "/catalog/?page=3").Body.String()
	if rows(body) != 21 || !strings.Contains(body, "Showing 101–121 of 121") || !strings.Contains(body, `href="/catalog/?page=2" rel="prev"`) ||
		strings.Contains(body, `rel="next"`) || !strings.Contains(body, `href="/catalog/?page=3" aria-current="page"`) {
		t.Fatalf("page 3: %d rows", rows(body))
	}
	// Out of range or not a number: the nearest page.
	if body := get(s, "/catalog/?page=99").Body.String(); !strings.Contains(body, "Showing 101–121 of 121") {
		t.Error("page 99 should show the last page")
	}
	if body := get(s, "/catalog/?page=x").Body.String(); !strings.Contains(body, "Showing 1–50 of 121") {
		t.Error("page x should show the first page")
	}
	// Filters carry over to the page links; page 1 drops the page parameter.
	body = get(s, "/catalog/?kind=Component&q=c&page=2").Body.String()
	if !strings.Contains(body, "Showing 51–100 of 120") || !strings.Contains(body, `href="/catalog/?kind=Component&amp;q=c" rel="prev"`) ||
		!strings.Contains(body, `href="/catalog/?kind=Component&amp;page=3&amp;q=c" rel="next"`) {
		t.Errorf("filtered page 2:\n%s", body)
	}
	// Every filter carries over, escaped in the href.
	body = get(s, "/catalog/?kind=Component&type=Service&owner=g&lifecycle=production&tag=t&namespace=default&q=c&page=2").Body.String()
	if !strings.Contains(body, "Showing 51–100 of 120") ||
		!strings.Contains(body, `href="/catalog/?kind=Component&amp;lifecycle=production&amp;namespace=default&amp;owner=g&amp;page=3&amp;q=c&amp;tag=t&amp;type=Service" rel="next"`) {
		t.Errorf("all filters page 2:\n%s", body)
	}
	// Rows: 100 a page, kept by the page links, the search, the filters
	// and Clear filters; a size not offered is the default.
	body = get(s, "/catalog/?kind=Component&limit=100&page=2").Body.String()
	if rows(body) != 20 || !strings.Contains(body, "Showing 101–120 of 120") ||
		!strings.Contains(body, `href="/catalog/?kind=Component&amp;limit=100" rel="prev"`) ||
		!strings.Contains(body, `<option value="100" selected>100</option>`) ||
		strings.Count(body, `<input type="hidden" name="limit" value="100">`) != 2 ||
		!strings.Contains(body, `<a href="/catalog/?limit=100">Clear filters</a>`) {
		t.Errorf("100 rows page 2:\n%s", body)
	}
	if body := get(s, "/catalog/?limit=7").Body.String(); rows(body) != 50 || strings.Contains(body, `name="limit" value`) {
		t.Error("limit 7 should show 50 rows and carry nothing")
	}
	// A single page: one page, ‹ and › off.
	if body := get(s, "/catalog/?kind=Group").Body.String(); !strings.Contains(body, "Showing 1–1 of 1") || strings.Contains(body, `rel="next"`) || strings.Contains(body, `rel="prev"`) {
		t.Error("single page")
	}
}

const filterFixture = `apiVersion: kigumi/v1
kind: Component
metadata: {name: a, tags: [go, web]}
spec: {type: service, lifecycle: production, owner: dev}
---
apiVersion: kigumi/v1
kind: Component
metadata: {name: b, tags: [go, go]}
spec: {type: Service, lifecycle: experimental, owner: ops}
---
apiVersion: kigumi/v1
kind: Component
metadata: {name: c}
spec: {type: library, owner: dev}
---
apiVersion: kigumi/v1
kind: API
metadata: {name: d}
spec: {type: openapi, lifecycle: production, owner: dev}
---
apiVersion: kigumi/v1
kind: Group
metadata: {name: dev, title: Developers}
---
apiVersion: kigumi/v1
kind: Group
metadata: {name: ops}
`

// listed returns the names of the entities in the list table.
func listed(body string) []string {
	var out []string
	for _, m := range regexp.MustCompile(`<tr>\n<td><a href="/catalog/[^/]+/[^/]+/([^"]+)">`).FindAllStringSubmatch(body, -1) {
		out = append(out, m[1])
	}
	return out
}

func TestUIListFilters(t *testing.T) {
	s, _ := newTestServer(t)
	root := t.TempDir()
	writeFile(t, root, "all.yaml", filterFixture)
	configure(t, s, root, "")
	cases := []struct {
		path   string
		rows   string
		want   []string
		absent []string
	}{
		{"/catalog/", "d,a,b,c,dev,ops", []string{
			"<summary>Filters</summary>", `data-k-autosubmit`, `<noscript><button type="submit" class="secondary">Apply</button></noscript>`,
			`<select name="kind">`, `<option value="">All</option>`,
			`<option value="api">API (1)</option>`, `<option value="component">Component (3)</option>`, `<option value="group">Group (2)</option>`,
			// type is one option per value ignoring case, spelt as first seen
			`<option value="library">library (1)</option>`, `<option value="openapi">openapi (1)</option>`, `<option value="service">service (2)</option>`,
			`<option value="group:default/dev">Developers (3)</option>`, `<option value="group:default/ops">ops (1)</option>`,
			`<option value="experimental">experimental (1)</option>`, `<option value="production">production (2)</option>`,
			`<option value="go">go (2)</option>`, `<option value="web">web (1)</option>`,
		}, []string{`name="namespace"`, "Clear filters", `class="kinds"`, " selected>"}},
		// Type, lifecycle and tag options narrow to the kind; kind counts do not.
		{"/catalog/?kind=api", "d", []string{
			`<option value="api" selected>API (1)</option>`, `<option value="component">Component (3)</option>`,
			`<option value="openapi">openapi (1)</option>`, `<option value="group:default/dev">Developers (1)</option>`,
			"<summary>Filters (1)</summary>", `<a href="/catalog/">Clear filters</a>`,
		}, []string{`value="service"`, `name="tag"`, "ops ("}},
		{"/catalog/?type=SERVICE&tag=web", "a", []string{
			`<option value="service" selected>service (2)</option>`, `<option value="web" selected>web (1)</option>`,
			"<summary>Filters (2)</summary>",
			`<input type="hidden" name="type" value="SERVICE">`, `<input type="hidden" name="tag" value="web">`,
		}, nil},
		{"/catalog/?lifecycle=Production&q=a", "a", []string{
			`<input type="hidden" name="q" value="a">`, `<a href="/catalog/?q=a">Clear filters</a>`,
		}, nil},
		// A short owner selects the full ref.
		{"/catalog/?owner=dev&kind=component", "a,c", []string{`<option value="group:default/dev" selected>Developers (2)</option>`}, nil},
		// A selected value without matches stays selected.
		{"/catalog/?type=gizmo", "", []string{`<option value="gizmo" selected>gizmo (0)</option>`, "No entities found"}, nil},
		{"/catalog/?kind=domain", "", []string{`<option value="domain" selected>Domain (0)</option>`}, []string{`name="type"`, `name="owner"`}},
		{"/catalog/?owner=group:default/nobody", "", []string{`<option value="group:default/nobody" selected>nobody (0)</option>`}, nil},
		// An owner that is not a ref matches nothing; it is not an error.
		{"/catalog/?owner=Not+A+Ref!", "", []string{"No entities found", `<option value="Not A Ref!" selected>Not A Ref! (0)</option>`}, nil},
	}
	for _, c := range cases {
		rec := get(s, c.path)
		body := rec.Body.String()
		if rec.Code != 200 {
			t.Errorf("%s: %d", c.path, rec.Code)
			continue
		}
		if got := strings.Join(listed(body), ","); got != c.rows {
			t.Errorf("%s: rows %q, want %q", c.path, got, c.rows)
		}
		for _, w := range c.want {
			if !strings.Contains(body, w) {
				t.Errorf("%s: missing %q", c.path, w)
			}
		}
		for _, a := range c.absent {
			if strings.Contains(withoutPager(body), a) {
				t.Errorf("%s: unexpected %q", c.path, a)
			}
		}
	}
}

func TestUIListNamespaceFilter(t *testing.T) {
	s := uiServer(t) // default and ext
	body := get(s, "/catalog/").Body.String()
	for _, w := range []string{`<select name="namespace">`, `<option value="default">default (11)</option>`, `<option value="ext">ext (1)</option>`} {
		if !strings.Contains(body, w) {
			t.Errorf("missing %q", w)
		}
	}
	// The column shows when it says something: not all default, nor filtered.
	for query, want := range map[string]bool{"": true, "?q=bank-api": true, "?q=payments": false, "?namespace=ext": false} {
		if got := strings.Contains(get(s, "/catalog/"+query).Body.String(), "<th>Namespace</th>"); got != want {
			t.Errorf("%q: namespace column %v, want %v", query, got, want)
		}
	}
	body = get(s, "/catalog/?namespace=EXT").Body.String()
	if got := strings.Join(listed(body), ","); got != "bank-api" || !strings.Contains(body, `<option value="ext" selected>ext (1)</option>`) {
		t.Errorf("namespace=EXT: rows %q", got)
	}
}

const groupFixture = `apiVersion: kigumi/v1
kind: Group
metadata: {name: engineering}
spec:
  members: [gone]
---
apiVersion: kigumi/v1
kind: Group
metadata: {name: dev, description: Product developers}
spec:
  type: team
  profile: {displayName: Dev}
  parent: engineering
---
apiVersion: kigumi/v1
kind: Group
metadata: {name: secret}
spec:
  parent: engineering
---
apiVersion: kigumi/v1
kind: Group
metadata: {name: empty}
---
apiVersion: kigumi/v1
kind: User
metadata: {name: alice, description: Staff engineer}
spec:
  profile: {displayName: Alice, email: alice@example.com, picture: "data:image/png;base64,AAAA"}
  memberOf: [engineering]
---
apiVersion: kigumi/v1
kind: User
metadata: {name: bob}
spec:
  profile: {picture: "https://tracker.example/bob.png"}
  memberOf: [dev]
---
apiVersion: kigumi/v1
kind: Component
metadata: {name: api}
spec: {type: service}
`

func TestUIGroupCards(t *testing.T) {
	s, _ := newTestServer(t)
	root := t.TempDir()
	writeFile(t, root, "all.yaml", groupFixture)
	configure(t, s, root, "")

	body := get(s, "/catalog/group/default/engineering").Body.String()
	for _, want := range []string{
		`<span class="avatar avatar-group" style="--hue: 197" aria-hidden="true">D</span><a href="/catalog/group/default/dev">Dev</a></span></td><td>team</td><td>Product developers</td>`,
		`<img class="avatar" src="data:image/png;base64,AAAA" alt=""><a href="/catalog/user/default/alice">Alice</a></span></td><td>alice@example.com</td><td>Staff engineer</td>`,
		`user:default/gone <span class="k-muted">(not in catalog)</span>`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %q in group page", want)
		}
	}
	// Nobody in dev has a description: no empty column.
	body = get(s, "/catalog/group/default/dev").Body.String()
	if !strings.Contains(body, ">bob</a>") || strings.Contains(body, "<th>Description</th>") {
		t.Error("description column without descriptions")
	}
	if strings.Contains(body, "tracker.example/bob.png\"") || !strings.Contains(body, `aria-hidden="true">B</span><a href="/catalog/user/default/bob">`) {
		t.Error("a picture that is not inline should give way to the initial")
	}
	body = get(s, "/catalog/user/default/alice").Body.String()
	if !strings.Contains(body, `<h1 class="person"><img class="avatar" src="data:image/png;base64,AAAA" alt="">`) {
		t.Error("user header has no picture")
	}
	body = get(s, "/catalog/group/default/dev").Body.String()
	if !strings.Contains(body, `<h1 class="person"><span class="avatar avatar-group"`) {
		t.Error("group header has no avatar")
	}
	body = get(s, "/catalog/group/default/empty").Body.String()
	for _, want := range []string{`aria-label="Subgroups"`, "No subgroups.", `aria-label="Members"`, "No members."} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %q in empty group page", want)
		}
	}
	body = get(s, "/catalog/component/default/api").Body.String()
	if strings.Contains(body, `aria-label="Subgroups"`) || strings.Contains(body, `aria-label="Members"`) {
		t.Error("group cards on a component")
	}
	if !strings.Contains(body, "<h1><span>") {
		t.Error("avatar on a component")
	}
}

const ownedFixture = `apiVersion: kigumi/v1
kind: Group
metadata: {name: dev}
---
apiVersion: kigumi/v1
kind: Group
metadata: {name: other}
---
apiVersion: kigumi/v1
kind: User
metadata: {name: alice}
spec:
  memberOf: [dev]
---
apiVersion: kigumi/v1
kind: User
metadata: {name: bob}
---
apiVersion: kigumi/v1
kind: Component
metadata: {name: zeta, description: Last one}
spec: {type: service, owner: group:dev}
---
apiVersion: kigumi/v1
kind: Component
metadata: {name: alpha}
spec: {type: website, owner: user:alice}
---
apiVersion: kigumi/v1
kind: API
metadata: {name: hidden}
spec: {type: openapi, owner: group:dev}
---
apiVersion: kigumi/v1
kind: Component
metadata: {name: theirs}
spec: {type: service, owner: group:other}
---
apiVersion: kigumi/v1
kind: Workflow
metadata: {name: new-service}
spec: {owner: group:dev, engine: workflow-dagu, workflow: create-service}
`

func TestUserCards(t *testing.T) {
	s, _ := newTestServer(t)
	root := t.TempDir()
	writeFile(t, root, "all.yaml", ownedFixture)
	configure(t, s, root, "")

	body := get(s, "/catalog/user/default/alice").Body.String()
	for _, want := range []string{
		`aria-label="Groups"`,
		`<a href="/catalog/group/default/dev">dev</a></span>`,
		`aria-label="Owned"`,
		`<a href="/catalog/component/default/zeta">zeta</a></td><td>Component</td><td>service</td><td><a href="/catalog/group/default/dev">dev</a>`,
		`<a href="/catalog/component/default/alpha">alpha</a></td><td>Component</td><td>website</td><td><a href="/catalog/user/default/alice">alice</a>`,
		`<th>Description</th>`,
		`<a href="/catalog/workflow/default/new-service">new-service</a></td><td>Workflow</td>`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %q in user page", want)
		}
	}
	if strings.Contains(body, ">theirs<") {
		t.Error("another group's entity on the card")
	}
	api, alpha, zeta := strings.Index(body, ">hidden<"), strings.Index(body, ">alpha<"), strings.Index(body, ">zeta<")
	if api < 0 || api > alpha || alpha > zeta {
		t.Errorf("not by kind, then name: %d %d %d", api, alpha, zeta)
	}
	body = get(s, "/catalog/user/default/bob").Body.String()
	if !strings.Contains(body, "Owns nothing.") || !strings.Contains(body, "Not in any groups.") {
		t.Error("empty cards missing")
	}
	body = get(s, "/catalog/group/default/dev").Body.String()
	if strings.Contains(body, `aria-label="Owned"`) || strings.Contains(body, `aria-label="Groups"`) {
		t.Error("user cards on a group")
	}
}

func TestAuthzOwnedCardHidesUnreadable(t *testing.T) {
	s, f := authzServer(t, ownedFixture, "")
	f.deny = denyRefs("api:default/hidden")
	body := get(s, "/catalog/user/default/alice", userHdr, "a.b.c").Body.String()
	if !strings.Contains(body, ">zeta<") {
		t.Error("readable entity of a group missing")
	}
	if strings.Contains(body, "default/hidden") {
		t.Error("user page leaks an unreadable entity")
	}
	f.deny = denyRefs("group:default/dev")
	body = get(s, "/catalog/user/default/alice", userHdr, "a.b.c").Body.String()
	if strings.Contains(body, ">zeta<") || strings.Contains(body, "group/default/dev") {
		t.Error("user page shows what an unreadable group owns")
	}
	if !strings.Contains(body, ">alpha<") {
		t.Error("direct ownership missing")
	}
}

func TestAuthzGroupCardsHideUnreadable(t *testing.T) {
	s, f := authzServer(t, groupFixture, "")
	f.deny = denyRefs("group:default/secret", "user:default/alice")
	body := get(s, "/catalog/group/default/engineering", userHdr, "a.b.c").Body.String()
	if !strings.Contains(body, ">Dev<") {
		t.Error("readable subgroup missing")
	}
	if strings.Contains(body, "default/secret") || strings.Contains(strings.ToLower(body), ">secret<") || strings.Contains(body, "alice") {
		t.Error("group page leaks an unreadable entity")
	}
}

func TestInitial(t *testing.T) {
	for name, want := range map[string]string{"alice": "A", "Mary Jane Watson": "M", "  émile  zola ": "É", "": ""} {
		if got := initial(name); got != want {
			t.Errorf("initial(%q) = %q, want %q", name, got, want)
		}
	}
}

func TestUIListDefaults(t *testing.T) {
	list := func(defaults string) *server {
		s, _ := newTestServer(t)
		root := t.TempDir()
		writeFile(t, root, "all.yaml", filterFixture)
		configure(t, s, root, `,"entityList":{"defaults":`+defaults+`}`)
		return s
	}
	cases := []struct {
		defaults, path, rows string
		want, absent         []string
	}{
		// With no filter in the URL, the defaults apply.
		{`{"kind":"component"}`, "/catalog/", "a,b,c", []string{
			`<option value="component" selected>Component (3)</option>`, "<summary>Filters (1)</summary>",
			`<input type="hidden" name="kind" value="component">`, `<a href="/catalog/?kind=">Clear filters</a>`,
		}, []string{`value="openapi"`}},
		// All is the user's choice, kept by the search form and Clear filters.
		{`{"kind":"component"}`, "/catalog/?kind=", "d,a,b,c,dev,ops", []string{
			`<input type="hidden" name="kind" value="">`, "<summary>Filters</summary>",
		}, []string{" selected>", "Clear filters"}},
		{`{"kind":"component"}`, "/catalog/?kind=api", "d", []string{`<option value="api" selected>API (1)</option>`}, nil},
		// A filter the URL sets leaves the other defaults in place.
		{`{"kind":"component","lifecycle":"production"}`, "/catalog/?kind=api", "d", []string{
			`<option value="production" selected>`, `<a href="/catalog/?kind=&amp;lifecycle=">Clear filters</a>`,
		}, nil},
		// A default that is not among the options falls back to All.
		{`{"kind":"widget"}`, "/catalog/", "d,a,b,c,dev,ops", []string{
			`<input type="hidden" name="kind" value="">`,
		}, []string{"widget", " selected>", "Clear filters"}},
		// Options narrow to the kind first: API has no web tag.
		{`{"kind":"api","tag":"web"}`, "/catalog/", "d", []string{
			`<option value="api" selected>API (1)</option>`, "<summary>Filters (1)</summary>",
		}, []string{`value="web"`}},
		{`{"owner":"dev"}`, "/catalog/", "d,a,c", []string{`<option value="group:default/dev" selected>Developers (3)</option>`}, nil},
		{`{"owner":"nobody"}`, "/catalog/", "d,a,b,c,dev,ops", nil, []string{"nobody", " selected>"}},
	}
	for _, c := range cases {
		rec := get(list(c.defaults), c.path)
		body := rec.Body.String()
		if rec.Code != 200 {
			t.Errorf("%s %s: %d", c.defaults, c.path, rec.Code)
			continue
		}
		if got := strings.Join(listed(body), ","); got != c.rows {
			t.Errorf("%s %s: rows %q, want %q", c.defaults, c.path, got, c.rows)
		}
		for _, w := range c.want {
			if !strings.Contains(body, w) {
				t.Errorf("%s %s: missing %q", c.defaults, c.path, w)
			}
		}
		for _, a := range c.absent {
			if strings.Contains(withoutPager(body), a) {
				t.Errorf("%s %s: unexpected %q", c.defaults, c.path, a)
			}
		}
	}
}

func TestListDefaultsConfig(t *testing.T) {
	for cfg, want := range map[string]string{
		`{"entityList":{"defaults":{"kind":"Component","owner":"dev"}}}`: "",
		`{"entityList":{"defaults":{"system":"billing"}}}`:               `"system" is not a list filter`,
		`{"entityList":{"defaults":{"kind":" "}}}`:                       "entityList.defaults.kind: empty",
		`{"entityList":{"other":true}}`:                                  "unknown field",
	} {
		_, err := parseConfig([]byte(cfg))
		if want == "" && err != nil || want != "" && (err == nil || !strings.Contains(err.Error(), want)) {
			t.Errorf("%s: %v, want %q", cfg, err, want)
		}
	}
}

func TestUILinks(t *testing.T) {
	s, _ := newTestServer(t)
	root := t.TempDir()
	writeFile(t, root, "links.yaml", `apiVersion: kigumi/v1
kind: Component
metadata:
  name: linked
  links:
    - {url: "https://github.com/acme/linked?a=1&b=2", title: Source, icon: git-branch}
    - {url: "https://grafana.acme.example/d/linked"}
---
apiVersion: kigumi/v1
kind: Component
metadata: {name: unlinked}
`)
	configure(t, s, root, "")
	body := get(s, "/catalog/component/default/linked").Body.String()
	for _, want := range []string{
		`<section class="card card-medium" aria-label="Links">`,
		`<a href="https://github.com/acme/linked?a=1&amp;b=2" target="_blank" rel="noopener noreferrer"><svg aria-hidden="true"><use href="/_kigumi/ui/icons.svg#i-git-branch"/></svg><span>Source</span>`,
		`<span class="k-muted">github.com</span>`,
		// No title: the host is the title, and is not repeated.
		`<use href="/_kigumi/ui/icons.svg#i-link"/></svg><span>grafana.acme.example</span><svg class="entity-link-out" aria-hidden="true"><use href="/_kigumi/ui/icons.svg#i-external"/></svg></a></li>`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %q in\n%s", want, body)
		}
	}
	if body := get(s, "/catalog/component/default/unlinked").Body.String(); strings.Contains(body, `aria-label="Links"`) {
		t.Error("an entity without links has a Links card")
	}
}

func TestUIEditLink(t *testing.T) {
	s, _ := newTestServer(t)
	root := t.TempDir()
	writeFile(t, root, "edit/a.yaml", "apiVersion: kigumi/v1\nkind: Component\nmetadata: {name: editable}\n")
	writeFile(t, root, "badedit/b.yaml", "apiVersion: kigumi/v1\nkind: Component\nmetadata: {name: scripted}\n")
	writeFile(t, root, "c.yaml", "apiVersion: kigumi/v1\nkind: Component\nmetadata: {name: plain}\n")
	configure(t, s, root, "")
	body := get(s, "/catalog/component/default/editable").Body.String()
	want := `<a href="https://git.example.com/acme/catalog/edit/main/edit/a.yaml" target="_blank" rel="noopener noreferrer" title="Edit on git.example.com"><svg aria-hidden="true"><use href="/_kigumi/ui/icons.svg#i-edit"/></svg>Edit<svg class="entity-edit-out" aria-hidden="true"><use href="/_kigumi/ui/icons.svg#i-external"/></svg></a>`
	if !strings.Contains(body, want) {
		t.Errorf("missing %q in\n%s", want, body)
	}
	for _, name := range []string{"scripted", "plain"} {
		if body := get(s, "/catalog/component/default/"+name).Body.String(); strings.Contains(body, "i-edit") || strings.Contains(body, "javascript:") {
			t.Errorf("%s has an Edit link", name)
		}
	}
	// Refused: a problem on the source, and the entity still loads.
	if body := get(s, "/catalog/problems").Body.String(); !strings.Contains(body, "editUrl must be an http or https URL; no Edit link") {
		t.Errorf("no problem for the refused edit URL:\n%s", body)
	}
	// Not part of the entity as the API serves it.
	if b := get(s, "/catalog/component/default/editable/source?raw=1").Body.String(); strings.Contains(b, "edit") && strings.Contains(b, "git.example.com") {
		t.Errorf("edit URL served in the source:\n%s", b)
	}
}

// Created by and Created with link to the user and the Workflow when the
// reader may read them, and show only the ref when not.
func TestAuthzOriginRows(t *testing.T) {
	const doc = `apiVersion: kigumi/v1
kind: Component
metadata:
  name: svc
  annotations:
    kigumi/created-by: user:default/alice
    kigumi/created-with: workflow:default/new-service
---
apiVersion: kigumi/v1
kind: User
metadata: {name: alice}
spec: {profile: {displayName: Alice A}}
---
apiVersion: kigumi/v1
kind: Workflow
metadata: {name: new-service, title: Create a service}
`
	s, f := authzServer(t, doc, "")
	body := get(s, "/catalog/component/default/svc", userHdr, "a.b.c").Body.String()
	for _, want := range []string{`<a href="/catalog/user/default/alice">Alice A</a>`, `<a href="/catalog/workflow/default/new-service">Create a service</a>`} {
		if !strings.Contains(body, want) {
			t.Errorf("readable origin not linked: %s", want)
		}
	}
	f.deny = denyRefs("user:default/alice")
	body = get(s, "/catalog/component/default/svc", userHdr, "a.b.c").Body.String()
	if strings.Contains(body, "Alice A") || !strings.Contains(body, `user:default/alice <span class="k-muted">(not in catalog)</span>`) {
		t.Error("unreadable user linked or named")
	}
}

// TestUINotCompleteYet checks that, while the catalog has not read every
// source, the list says some entities may be missing, and an entity page
// for one it does not have says it is not loaded yet, with 503.
func TestUINotCompleteYet(t *testing.T) {
	s := uiServer(t)
	const note = "still loading its sources"
	if body := get(s, "/catalog/").Body.String(); strings.Contains(body, note) {
		t.Error("complete catalog says it is not")
	}
	incomplete(s)
	if body := get(s, "/catalog/").Body.String(); !strings.Contains(body, note) {
		t.Error("list does not say the catalog is incomplete")
	}
	rec := get(s, "/catalog/component/default/nope")
	if rec.Code != http.StatusServiceUnavailable || rec.Header().Get("Retry-After") != retryAfterIncomplete || !strings.Contains(rec.Body.String(), "Still loading") {
		t.Errorf("%d %s", rec.Code, rec.Body)
	}
}
