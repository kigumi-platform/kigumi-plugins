package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
)

// page asks the plugin's own API and pages as id, wanting the status.
func (wd *world) page(want int, id, path string, v any) *httptest.ResponseRecorder {
	wd.t.Helper()
	rec := wd.do("GET", path, id, "")
	if rec.Code != want {
		wd.t.Fatalf("%s as %q: %d, want %d: %s", path, id, rec.Code, want, rec.Body)
	}
	if v != nil {
		if err := json.Unmarshal(rec.Body.Bytes(), v); err != nil {
			wd.t.Fatal(err)
		}
	}
	return rec
}

// withInstances gives the component api an instance in each of two
// environments, and one that names no secrets.
func (wd *world) withInstances() {
	api := entityOf("Component", "api", obj{"owner": payments, "secretPaths": []any{obj{"store": prod, "path": "apps/api"}, obj{"store": root, "path": "x"}}})
	rels := []any{}
	for _, n := range []string{"api-dev", "api-prod", "api-bare", "api-hidden"} {
		rels = append(rels, obj{"type": "hasInstance", "targetRef": "instance:default/" + n})
	}
	api["relations"] = rels
	wd.put(api)
	env := func(name, tier string) {
		e := entityOf("Environment", name, obj{"tier": tier})
		e["metadata"].(obj)["title"] = strings.ToUpper(name)
		wd.put(e)
	}
	env("prod", "production")
	env("dev", "development")
	in := func(name, env string, paths ...any) {
		wd.put(entityOf("Instance", name, obj{"owner": payments, "environment": "environment:default/" + env, "secretPaths": paths}))
	}
	in("api-dev", "dev", obj{"store": prod, "path": "apps/dev"})
	in("api-prod", "prod", obj{"store": prod, "path": "apps/prod"})
	in("api-bare", "prod")
	in("api-hidden", "prod", obj{"store": prod, "path": "apps/hidden"})
	wd.set(func() { wd.reads["alice"] = map[string]bool{"instance:default/api-hidden": true} })
	wd.s.index.Forget()
}

type groups struct {
	Groups []struct {
		Ref         string
		Environment *environment
		Items       []struct{ Field, Store string }
		Paths       []struct{ Path string }
		Withheld    bool
	}
	Stores []storeHealth
}

func (g groups) names() string {
	var out []string
	for _, x := range g.Groups {
		n := strings.TrimPrefix(x.Ref[strings.Index(x.Ref, "/"):], "/")
		if x.Environment != nil {
			n += "@" + x.Environment.Title
		}
		out = append(out, n)
	}
	return strings.Join(out, " ")
}

func TestEntityGroups(t *testing.T) {
	wd := newWorld(t)
	wd.withInstances()
	var g groups
	wd.page(200, "alice", "/api/secrets/entity?entity=component:default/api", &g)
	if g.names() != "api api-prod@PROD api-dev@DEV" || len(g.Groups[0].Paths) != 2 || len(g.Groups[1].Paths) != 1 {
		t.Errorf("%s: %+v", g.names(), g)
	}
	g = groups{}
	wd.page(200, "alice", "/api/secrets/entity?entity=workflow:default/deploy", &g)
	if len(g.Groups) != 1 || len(g.Groups[0].Items) != 2 || len(g.Stores) != 1 || g.Stores[0].Store != prod || g.Stores[0].SignInCommand == "" {
		t.Errorf("%+v", g)
	}
	// Carol sees into no store: only that there is something.
	g = groups{}
	rec := wd.page(200, "carol", "/api/secrets/entity?entity=workflow:default/deploy", &g)
	if len(g.Groups) != 1 || !g.Groups[0].Withheld || len(g.Groups[0].Items) != 0 || len(g.Stores) != 0 || strings.Contains(rec.Body.String(), "github") {
		t.Errorf("%s", rec.Body)
	}
	g = groups{}
	if wd.page(200, "alice", "/api/secrets/entity?entity=workflow:default/plain", &g); len(g.Groups) != 0 {
		t.Errorf("%+v", g)
	}
	wd.page(404, "bob", "/api/secrets/entity?entity=workflow:default/deploy", nil)
	wd.page(400, "bob", "/api/secrets/entity?entity=x", nil)
	wd.page(401, "", "/api/secrets/entity?entity=workflow:default/deploy", nil)
	wd.set(func() { wd.noAuthz = true })
	wd.s.authz.Reset()
	wd.page(503, "alice", "/api/secrets/entity?entity=workflow:default/deploy", nil)
}

func TestTabs(t *testing.T) {
	wd := newWorld(t)
	wd.withInstances()
	wd.s.index.Load(t.Context())
	const base = "/_kigumi/cap/catalog-entity-ui.v1"
	var ext struct {
		Items []struct {
			ID, Module, Element string
			Match               struct{ Kinds []string }
		}
	}
	rec := wd.page(200, "", base+"/extensions", &ext)
	if len(ext.Items) != 2 || !slices.Equal(ext.Items[0].Match.Kinds, []string{"secretstore"}) {
		t.Fatalf("%s", rec.Body)
	}
	for _, k := range []string{"component", "instance", "workflow", "repository", "resource"} {
		if !slices.Contains(ext.Items[1].Match.Kinds, k) {
			t.Errorf("no tab on a %s", k)
		}
	}
	tab := string(assets["tab.js"].body)
	for _, it := range ext.Items {
		if !strings.Contains(tab, `customElements.define("`+it.Element+`"`) {
			t.Errorf("tab.js has no %s", it.Element)
		}
		wd.page(200, "", "/secrets"+it.Module, nil)
	}
	r := httptest.NewRequest("GET", base+"/extensions", nil)
	r.Header.Set("Authorization", "Bearer "+testToken)
	r.Header.Set("If-None-Match", rec.Header().Get("ETag"))
	again := httptest.NewRecorder()
	if contracts.Handler(wd.s).ServeHTTP(again, r); again.Code != http.StatusNotModified {
		t.Errorf("same tabs: %d", again.Code)
	}

	for _, c := range []struct {
		id, ref string
		want    string
	}{
		{"alice", prod, `{"store":{"present":true}}`},
		{"carol", prod, `{"store":{"present":false}}`},
		{"alice", "component:default/api", `{"entity":{"present":true}}`},
		{"bob", "workflow:default/ship", `{"entity":{"present":true}}`},
		{"carol", "workflow:default/ship", `{"entity":{"present":false}}`},
		{"alice", "workflow:default/plain", `{"entity":{"present":false}}`},
	} {
		if rec := wd.page(200, c.id, base+"/presence?entity="+c.ref, nil); !strings.Contains(rec.Body.String(), c.want) {
			t.Errorf("%s on %s: %s", c.id, c.ref, rec.Body)
		}
	}
	// One with secrets in its instances alone has the tab.
	bare := entityOf("Component", "lean", obj{"owner": payments})
	bare["relations"] = []any{obj{"type": "hasInstance", "targetRef": "instance:default/api-prod"}}
	wd.put(bare)
	if rec := wd.page(200, "alice", base+"/presence?entity=component:default/lean", nil); !strings.Contains(rec.Body.String(), "true") {
		t.Errorf("instances alone: %s", rec.Body)
	}
	wd.page(404, "bob", base+"/presence?entity=workflow:default/deploy", nil)
}

func TestPage(t *testing.T) {
	wd := newWorld(t)
	rec := wd.page(200, "alice", "/secrets/", nil)
	if !strings.Contains(rec.Body.String(), `data-api="/api/secrets"`) || !strings.Contains(rec.Header().Get("Content-Security-Policy"), "default-src 'none'") {
		t.Errorf("%v %s", rec.Header(), rec.Body)
	}
	var ss stores
	wd.page(200, "bob", "/api/secrets/stores", &ss)
	if ss.names() == "" {
		t.Error("no stores")
	}
	var l listed
	if wd.page(200, "alice", "/api/secrets/secrets?store="+prod, &l); l.names() == "" {
		t.Error("nothing in the store")
	}
	wd.page(403, "carol", "/api/secrets/secrets?store="+prod, nil)
	wd.page(200, "", "/api/secrets/openapi.yml", nil)
	wd.page(301, "alice", "/secrets", nil)
	for _, p := range []string{"/secrets/assets/none.js", "/secrets/assets/index.html", "/api/secrets/none", "/other"} {
		wd.page(404, "alice", p, nil)
	}
	if rec := wd.do("POST", "/api/secrets/stores", "alice", "{}"); rec.Code != 405 {
		t.Errorf("POST: %d", rec.Code)
	}
}

func TestPicker(t *testing.T) {
	wd := newWorld(t)
	const base = "/_kigumi/cap/picker.v1/pickers"
	type answer struct {
		Items []struct {
			Value, Disabled, Search string
			Missing                 bool
		}
		Notice  string
		Waiting []string
	}
	ask := func(want int, id, q string) (a answer, s string) {
		t.Helper()
		wd.page(want, id, base+q, &a)
		var out []string
		for _, it := range a.Items {
			v := it.Value
			if it.Disabled != "" {
				v += "(off)"
			}
			if it.Missing {
				v += "(missing)"
			}
			out = append(out, v)
		}
		return a, strings.Join(out, " ")
	}
	wd.page(200, "alice", base, nil)
	if _, s := ask(200, "alice", "/secret?store="+prod); s != "repos/(off) apps/(off) github" {
		t.Errorf("%q", s)
	}
	if a, _ := ask(200, "alice", "/secret?store="+prod); a.Items[0].Search != "repos/" || a.Items[2].Search != "" {
		t.Errorf("folders: %+v", a.Items)
	}
	if _, s := ask(200, "alice", "/secret?q=repos/&store="+prod); s != "repos/a" {
		t.Errorf("in a folder: %q", s)
	}
	if _, s := ask(200, "alice", "/secret?field=STORE&values=STORE="+prod+"&q=repos/"); s != "repos/a" {
		t.Errorf("the form's store: %q", s)
	}
	if a, s := ask(200, "alice", "/secret?field=STORE&values=STORE="); s != "" || !slices.Equal(a.Waiting, []string{"STORE"}) {
		t.Errorf("no store yet: %+v", a)
	}
	// Whoever can't see into a store is told nothing of what is in it.
	if a, s := ask(200, "carol", "/secret?store="+prod); s != "" || a.Notice == "" {
		t.Errorf("carol: %+v", a)
	}
	if a, s := ask(200, "bob", "/secret?store="+root); s != "" || !strings.Contains(a.Notice, "no such secret store") {
		t.Errorf("bob: %+v", a)
	}
	if _, s := ask(200, "alice", "/secret/values?value=github&value=gone&value=../x&store="+prod); s != "github gone(missing) ../x(missing)" {
		t.Errorf("lookup: %q", s)
	}
	if _, s := ask(200, "carol", "/secret/values?value=github&store="+prod); s != "github(missing)" {
		t.Errorf("carol's lookup: %q", s)
	}
	ask(404, "alice", "/none?store="+prod)
	ask(400, "alice", "/secret")
	ask(400, "alice", "/secret?store=x")
	ask(400, "alice", "/secret?other=1&store="+prod)
	ask(401, "", "/secret?store="+prod)
	wd.set(func() { wd.down["secret-store-vault"] = true })
	ask(503, "alice", "/secret?q=repos/&store="+prod)
}

func TestOneSecret(t *testing.T) {
	wd := newWorld(t)
	var v secretView
	wd.page(200, "alice", "/api/secrets/secret?key=github&store="+prod, &v)
	if v.Key != "github" || !slices.Equal(v.Properties, []string{"token"}) {
		t.Errorf("%+v", v)
	}
	if rec := wd.page(403, "carol", "/api/secrets/secret?key=github&store="+prod, nil); strings.Contains(rec.Body.String(), "token") {
		t.Errorf("carol: %s", rec.Body)
	}
	wd.page(404, "bob", "/api/secrets/secret?key=x&store="+root, nil)
	wd.page(400, "alice", "/api/secrets/secret?key=../x&store="+prod, nil)
	wd.page(401, "", "/api/secrets/secret?key=github&store="+prod, nil)
}

// TestPageOutages: with what they ask down, the pages say so; they never
// answer that there is nothing.
func TestPageOutages(t *testing.T) {
	for _, path := range []string{"/api/secrets/stores", "/api/secrets/entity?entity=workflow:default/deploy",
		"/_kigumi/cap/catalog-entity-ui.v1/presence?entity=workflow:default/deploy", "/_kigumi/cap/picker.v1/pickers/secret?store=" + prod} {
		wd := newWorld(t)
		wd.set(func() { wd.noAuthz = true })
		wd.page(503, "alice", path, nil)
		wd = newWorld(t)
		wd.core.Close()
		wd.page(503, "alice", path, nil)
	}
	wd := newWorld(t)
	wd.set(func() { wd.down["secret-store-vault"] = true })
	wd.page(502, "alice", "/api/secrets/secrets?store="+prod, nil)
	if rec := wd.page(200, "alice", "/api/secrets/entity?entity=workflow:default/deploy", nil); !strings.Contains(rec.Body.String(), `"unavailable"`) || strings.Contains(rec.Body.String(), `"missing"`) {
		t.Errorf("%s", rec.Body)
	}
}

// failReads makes the catalog fail for the refs, for everyone.
func (wd *world) failReads(refs ...string) {
	wd.set(func() {
		for _, r := range refs {
			if wd.broken == nil {
				wd.broken = map[string]bool{}
			}
			wd.broken[r] = true
		}
	})
}

// TestPartialOutages: what can't be read right now is an error, never left
// out as if it weren't there.
func TestPartialOutages(t *testing.T) {
	wd := newWorld(t)
	wd.withInstances()
	wd.page(200, "alice", "/api/secrets/entity?entity=component:default/api", nil)
	wd.failReads("instance:default/api-prod")
	wd.page(503, "alice", "/api/secrets/entity?entity=component:default/api", nil)

	wd = newWorld(t)
	wd.page(200, "alice", "/api/secrets/secrets?store="+prod, nil)
	wd.failReads("workflow:default/deploy")
	wd.page(503, "alice", "/api/secrets/secrets?store="+prod, nil)

	wd = newWorld(t)
	wd.page(200, "alice", "/api/secrets/stores", nil)
	wd.set(func() { wd.incomplete = true })
	wd.page(503, "alice", "/api/secrets/stores", nil)
}

func TestManyInstances(t *testing.T) {
	wd := newWorld(t)
	web := entityOf("Component", "web", obj{"owner": payments})
	rels := []any{}
	add := func(n int, spec obj) {
		name := fmt.Sprintf("web-%02d", n)
		spec["owner"] = payments
		wd.put(entityOf("Instance", name, spec))
		rels = append(rels, obj{"type": "hasInstance", "targetRef": "instance:default/" + name})
	}
	for n := range 25 { // the first ones name nothing
		add(n, obj{})
	}
	for n := 25; n < 47; n++ {
		add(n, obj{"secretPaths": []any{obj{"store": prod, "path": "apps"}}})
	}
	web["relations"] = rels
	wd.put(web)
	wd.s.index.Forget()
	var g struct {
		Groups []struct{ Ref string }
		More   bool
	}
	if wd.page(200, "alice", "/api/secrets/entity?entity=component:default/web", &g); len(g.Groups) != maxInstances || !g.More {
		t.Errorf("%d groups, more %v", len(g.Groups), g.More)
	}
	if rec := wd.page(200, "alice", "/_kigumi/cap/catalog-entity-ui.v1/presence?entity=component:default/web", nil); !strings.Contains(rec.Body.String(), "true") {
		t.Errorf("%s", rec.Body)
	}
}

func TestLimits(t *testing.T) {
	wd := newWorld(t)
	wd.page(200, "alice", "/api/secrets/secrets?q="+url.QueryEscape(strings.Repeat("\u6771", 128))+"&store="+prod, nil)
	wd.page(400, "alice", "/api/secrets/secrets?q="+strings.Repeat("a", 129)+"&store="+prod, nil)
	wd.page(400, "alice", "/api/secrets/secret?key="+strings.Repeat("a", 513)+"&store="+prod, nil)
	if rec := wd.page(400, "alice", "/api/secrets/secrets?cursor=bad&store="+prod, nil); !strings.Contains(rec.Body.String(), "bad_cursor") {
		t.Errorf("%s", rec.Body)
	}
}

// audited are the audit events after the first ones: who, how it went, and
// where.
func (wd *world) audited(before int) []string {
	wd.flush()
	var out []string
	for _, e := range contracts.AuditEvents()[before:] {
		at, _ := e.Data["path"].(string)
		if of, _ := e.Data["entity"].(string); of != "" {
			at = of
		}
		out = append(out, fmt.Sprintf("%s %s %s", e.Outcome, e.Resource["name"], at))
	}
	slices.Sort(out)
	return out
}

func TestAuditOfPages(t *testing.T) {
	wd := newWorld(t)
	const pick = "/_kigumi/cap/picker.v1/pickers/secret"
	for _, c := range []struct {
		id, path string
		status   int
		want     []string
	}{
		{"carol", pick + "?q=repos/&store=" + prod, 200, []string{"denied payments-prod repos"}},
		{"carol", pick + "/values?value=repos/a&store=" + prod, 200, []string{"denied payments-prod repos"}},
		{"alice", pick + "/values?value=repos/a&value=repos/b&value=github&store=" + prod, 200, []string{"success payments-prod ", "success payments-prod repos"}},
		{"alice", pick + "?store=" + prod, 200, []string{"success payments-prod "}},
		{"alice", "/api/secrets/secret?key=repos/a&store=" + prod, 200, []string{"success payments-prod repos"}},
		{"alice", "/api/secrets/entity?entity=workflow:default/deploy", 200, []string{"success payments-prod workflow:default/deploy"}},
		{"alice", "/_kigumi/cap/secrets.v1/entity-secrets?entity=workflow:default/deploy", 200, []string{"success payments-prod workflow:default/deploy"}},
		{"alice", "/api/secrets/secrets?entity=component:default/api&path=repos&store=" + prod, 400, []string{"denied payments-prod repos"}},
		{"carol", "/api/secrets/entity?entity=workflow:default/deploy", 200, nil},
		{"alice", "/_kigumi/cap/catalog-entity-ui.v1/presence?entity=workflow:default/deploy", 200, nil},
	} {
		before := len(contracts.AuditEvents())
		wd.page(c.status, c.id, c.path, nil)
		if got := wd.audited(before); !slices.Equal(got, c.want) {
			t.Errorf("%s %s: audited %q, want %q", c.id, c.path, got, c.want)
		}
	}
}
