package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

const testToken = "test-token"

// world is the plugin with a fake core: the catalog's entities by path
// after /_kigumi/cap/catalog.v1/entities/, which only bob may not read
// when hidden, and each deploy tool's answers by entity ref.
type world struct {
	s       *server
	mu      sync.Mutex
	hidden  map[string]bool // entity paths bob may not read
	sources map[string]map[string]string
	down    map[string]int // a source answering this status
	noList  bool           // core cannot list the sources
	asked   []string       // source calls, "plugin ref"
	// asPlugin takes calls without a user, as core makes them for the
	// plugin itself, which may not read the entity path denied.
	asPlugin bool
	denied   string
}

var catalogFixture = map[string]string{
	"component/default/receipts": `{"apiVersion": "kigumi/v1", "kind": "Component", "metadata": {"name": "receipts", "namespace": "default"}, "spec": {"type": "service"},
		"relations": [{"type": "hasInstance", "targetRef": "instance:default/receipts-dev"}, {"type": "hasInstance", "targetRef": "instance:default/receipts-prod"}, {"type": "hasInstance", "targetRef": "instance:default/receipts-qa"}]}`,
	"component/default/solo":  `{"apiVersion": "kigumi/v1", "kind": "Component", "metadata": {"name": "solo", "namespace": "default"}, "spec": {"type": "service", "environment": "kigumi-system/prod"}}`,
	"component/default/quiet": `{"apiVersion": "kigumi/v1", "kind": "Component", "metadata": {"name": "quiet", "namespace": "default"}, "spec": {"type": "service"}}`,
	"group/default/dev":       `{"apiVersion": "kigumi/v1", "kind": "Group", "metadata": {"name": "dev", "namespace": "default"}, "spec": {}}`,
	"instance/default/receipts-prod": `{"apiVersion": "kigumi/v1", "kind": "Instance", "metadata": {"name": "receipts-prod", "namespace": "default", "title": "Receipts (prod)"},
		"spec": {"instanceOf": "component:default/receipts", "environment": "environment:kigumi-system/prod"}}`,
	"instance/default/receipts-dev": `{"apiVersion": "kigumi/v1", "kind": "Instance", "metadata": {"name": "receipts-dev", "namespace": "default"},
		"spec": {"instanceOf": "component:default/receipts", "environment": "environment:kigumi-system/dev"}}`,
	"instance/default/receipts-qa": `{"apiVersion": "kigumi/v1", "kind": "Instance", "metadata": {"name": "receipts-qa", "namespace": "default"},
		"spec": {"instanceOf": "component:default/receipts", "environment": "environment:kigumi-system/qa"}}`,
	"environment/kigumi-system/prod": `{"apiVersion": "kigumi/v1", "kind": "Environment", "metadata": {"name": "prod", "namespace": "kigumi-system", "title": "Production"}, "spec": {"tier": "production"}}`,
	"environment/kigumi-system/dev":  `{"apiVersion": "kigumi/v1", "kind": "Environment", "metadata": {"name": "dev", "namespace": "kigumi-system", "title": "Development"}, "spec": {"tier": "development"}}`,
	"environment/kigumi-system/qa":   `{"apiVersion": "kigumi/v1", "kind": "Environment", "metadata": {"name": "qa", "namespace": "kigumi-system", "title": "QA"}, "spec": {"tier": "testing"}}`,
}

func dep(id, version, status string) string {
	return `{"id": "` + id + `", "version": "` + version + `", "status": "` + status + `", "startedAt": "2026-11-30T10:00:00Z"}`
}

func newWorld(t *testing.T) *world {
	t.Helper()
	wd := &world{s: newServer(testToken), hidden: map[string]bool{"instance/default/receipts-qa": true}, down: map[string]int{},
		sources: map[string]map[string]string{
			"dagu": {
				"instance:default/receipts-prod": `{"source": {"title": "Dagu"}, "current": ` + dep("d~2", "1.4.2", "succeeded") + `, "items": [` + dep("d~3", "1.5.0", "failed") + `, ` + dep("d~2", "1.4.2", "succeeded") + `], "nextCursor": "c1"}`,
				"instance:default/receipts-qa":   `{"source": {"title": "Dagu"}, "current": ` + dep("q~1", "1.5.0", "succeeded") + `, "items": [` + dep("q~1", "1.5.0", "succeeded") + `]}`,
				"component:default/solo":         `{"source": {"title": "Dagu"}, "items": [` + dep("s~1", "0.1.0", "in_progress") + `]}`,
			},
			"argo": {
				"component:default/receipts":    `{"source": {"title": "Argo CD"}, "current": ` + dep("p~4", "rev 4", "succeeded") + `, "health": {"status": "healthy"}, "items": [` + dep("p~4", "rev 4", "succeeded") + `]}`,
				"instance:default/receipts-dev": `{"source": {"title": "Argo CD", "url": "https://argo.example.com/applications/receipts-dev"}, "current": ` + dep("a~9", "1.5.0-rc.1", "succeeded") + `, "health": {"status": "degraded", "message": "1 of 2 pods ready"}, "sync": {"status": "out_of_sync"}, "items": [` + dep("a~9", "1.5.0-rc.1", "succeeded") + `]}`,
			},
		}}
	core := httptest.NewServer(http.HandlerFunc(wd.serveCore))
	t.Cleanup(core.Close)
	wd.s.core = core.URL
	if err := wd.s.applyConfig([]byte(`{}`)); err != nil {
		t.Fatal(err)
	}
	return wd
}

// set changes what the core answers.
func (wd *world) set(f func()) {
	wd.mu.Lock()
	defer wd.mu.Unlock()
	f()
}

func (wd *world) serveCore(w http.ResponseWriter, r *http.Request) {
	wd.mu.Lock()
	defer wd.mu.Unlock()
	if r.Header.Get("Authorization") != "Bearer "+testToken {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	user := r.Header.Get("X-Kigumi-Identity")
	p := r.URL.Path
	switch {
	case p == "/_kigumi/providers/"+sourceCapability:
		if wd.noList {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.Write([]byte(`{"items": [{"name": "dagu"}, {"name": "argo"}]}`))
	case strings.HasPrefix(p, "/_kigumi/cap/catalog.v1/entities/"):
		path := strings.TrimPrefix(p, "/_kigumi/cap/catalog.v1/entities/")
		body, ok := catalogFixture[path]
		if !ok || user == "" && (!wd.asPlugin || path == wd.denied) || user == "bob" && wd.hidden[path] {
			http.NotFound(w, r)
			return
		}
		w.Write([]byte(body))
	case strings.HasPrefix(p, "/_kigumi/cap/"+sourceCapability+"@"):
		plugin, _, _ := strings.Cut(strings.TrimPrefix(p, "/_kigumi/cap/"+sourceCapability+"@"), "/")
		ref := r.URL.Query().Get("entity")
		wd.asked = append(wd.asked, plugin+" "+ref+" "+r.URL.Query().Get("cursor"))
		if code := wd.down[plugin]; code != 0 {
			w.WriteHeader(code)
			w.Write([]byte(`{"error": {"code": "source_unavailable", "message": "the tool is down"}}`))
			return
		}
		if body, ok := wd.sources[plugin][ref]; ok {
			w.Write([]byte(body))
			return
		}
		w.Write([]byte(`{"source": {"title": "` + plugin + `"}, "items": []}`))
	default:
		http.NotFound(w, r)
	}
}

// get asks the plugin's API, or any path, as user ("" for none).
func (wd *world) get(path, user string) *httptest.ResponseRecorder {
	req := httptest.NewRequest("GET", path, nil)
	req.Header.Set("Authorization", "Bearer "+testToken)
	req.Header.Set("X-Forwarded-Prefix", defaultPrefix)
	if user != "" {
		req.Header.Set("X-Kigumi-Identity", user)
	}
	rec := httptest.NewRecorder()
	contracts.Handler(wd.s).ServeHTTP(rec, req)
	return rec
}

// call is a request to the plugin's protocol, as core makes it.
func (wd *world) call(method, path, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+testToken)
	rec := httptest.NewRecorder()
	contracts.Handler(wd.s).ServeHTTP(rec, req)
	return rec
}

// TestProtocol: the manifest, health before and after config, and config.
func TestProtocol(t *testing.T) {
	wd := &world{s: newServer(testToken)}
	var m struct {
		Name     string
		Provides []string
		Optional []string
	}
	decodeBody(t, wd.call("GET", "/_kigumi/manifest", ""), &m)
	if m.Name != "deployments" || strings.Join(m.Provides, ",") != "catalog-entity-ui.v1,badge.v1,fact-source.v1" || m.Optional[0] != sourceCapability {
		t.Errorf("manifest %+v", m)
	}
	if rec := wd.call("GET", "/_kigumi/health", ""); rec.Code != 503 {
		t.Errorf("health before config: %d", rec.Code)
	}
	if rec := wd.call("PUT", "/_kigumi/config", `{"entityTab": {}}`); rec.Code != 400 {
		t.Errorf("bad config: %d", rec.Code)
	}
	if rec := wd.call("PUT", "/_kigumi/config", `{"entityTab": {"match": {"kinds": ["instance"]}}}`); rec.Code != 204 {
		t.Errorf("config: %d %s", rec.Code, rec.Body)
	}
	if rec := wd.call("GET", "/_kigumi/health", ""); rec.Code != 200 {
		t.Errorf("health: %d", rec.Code)
	}
}

func decodeBody(t *testing.T, rec *httptest.ResponseRecorder, v any) {
	t.Helper()
	if err := json.Unmarshal(rec.Body.Bytes(), v); err != nil {
		t.Fatalf("%d %s: %v", rec.Code, rec.Body, err)
	}
}

type sourceView struct {
	Plugin, Title, URL, NextCursor, Error string
	Current                               *struct{ ID, Version string }
	Health, Sync                          *struct{ Status string }
	Items                                 []struct{ ID, Version, Status string }
}

// TestDeployments: each deploy tool that says something of the entity, in
// core's order, with what is live and its page; one with nothing is left
// out; the next page of one; one that is down is there with why.
func TestDeployments(t *testing.T) {
	wd := newWorld(t)
	var got struct{ Sources []sourceView }
	rec := wd.get("/api/deployments/deployments?ref=instance:default/receipts-prod", "alice")
	decodeBody(t, rec, &got)
	if rec.Code != 200 || len(got.Sources) != 1 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	d := got.Sources[0]
	if d.Plugin != "dagu" || d.Title != "Dagu" || d.Current.Version != "1.4.2" || len(d.Items) != 2 || d.Items[0].Status != "failed" || d.NextCursor != "c1" {
		t.Errorf("dagu %+v", d)
	}
	rec = wd.get("/api/deployments/deployments?ref=instance:default/receipts-prod&source=dagu&cursor=c1", "alice")
	if rec.Code != 200 || !strings.Contains(strings.Join(wd.asked, "|"), "dagu instance:default/receipts-prod c1") {
		t.Errorf("next page: %d %s, asked %q", rec.Code, rec.Body, wd.asked)
	}
	wd.down["dagu"] = http.StatusBadGateway
	rec = wd.get("/api/deployments/deployments?ref=instance:default/receipts-prod", "alice")
	decodeBody(t, rec, &got)
	if rec.Code != 200 || len(got.Sources) != 1 || got.Sources[0].Error != "the tool is down" {
		t.Errorf("down: %d %s", rec.Code, rec.Body)
	}
	for path, want := range map[string]int{
		"/api/deployments/deployments?ref=instance:default/receipts-qa":                        404, // bob may not read it
		"/api/deployments/deployments?ref=group:default/dev":                                   404, // no tab
		"/api/deployments/deployments?ref=bad":                                                 400,
		"/api/deployments/deployments?ref=instance:default/receipts-prod&cursor=x":             400, // a cursor needs its source
		"/api/deployments/deployments?ref=instance:default/receipts-prod&source=nope&cursor=x": 404,
	} {
		if rec := wd.get(path, "bob"); rec.Code != want {
			t.Errorf("%s: %d %s, want %d", path, rec.Code, rec.Body, want)
		}
	}
	if rec := wd.get("/api/deployments/deployments?ref=instance:default/receipts-prod", ""); rec.Code != 401 {
		t.Errorf("no user: %d", rec.Code)
	}
	wd.noList = true
	if rec := wd.get("/api/deployments/deployments?ref=instance:default/receipts-prod", "alice"); rec.Code != 503 {
		t.Errorf("no list: %d %s", rec.Code, rec.Body)
	}
}

// TestEnvironments: a component's instances the user may read, by tier,
// production first, each with what each tool says is live; an instance a
// tool knows nothing of has no sources; one with no instances, no rows.
func TestEnvironments(t *testing.T) {
	wd := newWorld(t)
	var got struct {
		Rows []struct {
			Ref, Title  string
			Environment *struct{ Ref, Title, Tier string }
			Sources     []sourceView
		}
	}
	rec := wd.get("/api/deployments/environments?ref=component:default/receipts", "alice")
	decodeBody(t, rec, &got)
	var order []string
	for _, r := range got.Rows {
		order = append(order, r.Ref)
	}
	if rec.Code != 200 || strings.Join(order, " ") != "instance:default/receipts-prod instance:default/receipts-qa instance:default/receipts-dev" {
		t.Fatalf("%d %v %s", rec.Code, order, rec.Body)
	}
	prod, dev := got.Rows[0], got.Rows[2]
	if prod.Title != "Receipts (prod)" || prod.Environment.Tier != "production" || prod.Environment.Title != "Production" ||
		len(prod.Sources) != 1 || prod.Sources[0].Current.Version != "1.4.2" || len(prod.Sources[0].Items) != 2 {
		t.Errorf("prod %+v", prod)
	}
	if len(dev.Sources) != 1 || dev.Sources[0].Plugin != "argo" || dev.Sources[0].Health.Status != "degraded" || dev.Sources[0].Sync.Status != "out_of_sync" || dev.Sources[0].URL == "" {
		t.Errorf("dev %+v", dev)
	}
	// bob may not read the QA instance: no row for it.
	rec = wd.get("/api/deployments/environments?ref=component:default/receipts", "bob")
	decodeBody(t, rec, &got)
	if len(got.Rows) != 2 {
		t.Errorf("bob: %s", rec.Body)
	}
	// What deploys it as a whole, an app of apps, is the component's own.
	var own struct{ Sources []sourceView }
	decodeBody(t, wd.get("/api/deployments/deployments?ref=component:default/receipts", "alice"), &own)
	if len(own.Sources) != 1 || own.Sources[0].Plugin != "argo" || own.Sources[0].Current.Version != "rev 4" {
		t.Errorf("as a whole: %+v", own.Sources)
	}
	rec = wd.get("/api/deployments/environments?ref=component:default/solo", "alice")
	if rec.Code != 200 || strings.TrimSpace(rec.Body.String()) != `{"rows":[]}` {
		t.Errorf("solo: %d %s", rec.Code, rec.Body)
	}
}

// TestPresence: the tab shows where a tool says something of the entity,
// or of one of its instances; not on an entity outside the tab.
func TestPresence(t *testing.T) {
	wd := newWorld(t)
	for ref, want := range map[string]string{
		"component:default/receipts":    `{"items":{"deployments":{"present":true}}}`,
		"component:default/solo":        `{"items":{"deployments":{"present":true}}}`,
		"component:default/quiet":       `{"items":{"deployments":{"present":false}}}`,
		"instance:default/receipts-dev": `{"items":{"deployments":{"present":true}}}`,
		"group:default/dev":             `{"items":{}}`,
	} {
		rec := wd.get("/_kigumi/cap/catalog-entity-ui.v1/presence?entity="+ref, "alice")
		if rec.Code != 200 || strings.TrimSpace(rec.Body.String()) != want {
			t.Errorf("%s: %d %s, want %s", ref, rec.Code, rec.Body, want)
		}
	}
}

// A tool the user may not see deployments of says only that, in the tab;
// it is no part of the grid, and when every tool says so there is no tab.
// A partial answer's warnings go on to the tab.
func TestForbiddenAndWarnings(t *testing.T) {
	wd := newWorld(t)
	wd.sources["dagu"]["instance:default/receipts-prod"] = `{"source": {"title": "Dagu"}, "items": [` + dep("d~2", "1.4.2", "succeeded") + `], "warnings": ["jenkins is unreachable"]}`
	var got struct {
		Sources []struct {
			Plugin    string
			Forbidden bool
			Warnings  []string
			Items     []json.RawMessage
		}
	}
	decodeBody(t, wd.get("/api/deployments/deployments?ref=instance:default/receipts-prod", "alice"), &got)
	if len(got.Sources) != 1 || strings.Join(got.Sources[0].Warnings, "") != "jenkins is unreachable" {
		t.Errorf("warnings: %+v", got.Sources)
	}
	wd.down["argo"] = http.StatusForbidden
	decodeBody(t, wd.get("/api/deployments/deployments?ref=component:default/receipts", "alice"), &got)
	if len(got.Sources) != 1 || got.Sources[0].Plugin != "argo" || !got.Sources[0].Forbidden || len(got.Sources[0].Items) != 0 {
		t.Errorf("forbidden: %+v", got.Sources)
	}
	var grid struct {
		Rows []struct{ Sources []sourceView }
	}
	decodeBody(t, wd.get("/api/deployments/environments?ref=component:default/receipts", "alice"), &grid)
	for _, r := range grid.Rows {
		for _, src := range r.Sources {
			if src.Plugin == "argo" {
				t.Errorf("forbidden source in the grid: %+v", src)
			}
		}
	}
	wd.down["dagu"] = http.StatusForbidden
	for _, ref := range []string{"component:default/receipts", "instance:default/receipts-dev"} {
		rec := wd.get("/_kigumi/cap/catalog-entity-ui.v1/presence?entity="+ref, "alice")
		if strings.TrimSpace(rec.Body.String()) != `{"items":{"deployments":{"present":false}}}` {
			t.Errorf("%s: %s", ref, rec.Body)
		}
	}
}

func TestExtensions(t *testing.T) {
	wd := newWorld(t)
	rec := wd.get("/_kigumi/cap/catalog-entity-ui.v1/extensions", "")
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"kinds":["instance","component","resource"]`) || !strings.Contains(rec.Body.String(), `"kit":true`) {
		t.Errorf("%d %s", rec.Code, rec.Body)
	}
	for _, cfg := range []string{`[]`, `{"entityTab": {}}`, `{"nope": 1}`, `{"entityTab": {"match": {"filter": "true"}}}`} {
		if err := wd.s.applyConfig([]byte(cfg)); err == nil {
			t.Errorf("%s: accepted", cfg)
		}
	}
}

// The tab's module is loaded without a session: the manifest makes its
// assets public, and they are served.
func TestAssetsPublic(t *testing.T) {
	wd := &world{s: newServer(testToken)}
	var m struct{ Public []string }
	decodeBody(t, wd.call("GET", "/_kigumi/manifest", ""), &m)
	if len(m.Public) != 1 || m.Public[0] != "/assets/" {
		t.Errorf("public %v", m.Public)
	}
	req := httptest.NewRequest("GET", defaultPrefix+"/assets/tab.js", nil)
	req.Header.Set("Authorization", "Bearer "+testToken)
	rec := httptest.NewRecorder()
	wd.s.ServeHTTP(rec, req)
	if rec.Code != 200 || !strings.Contains(rec.Header().Get("Content-Type"), "javascript") {
		t.Errorf("tab.js: %d %s", rec.Code, rec.Header())
	}
}

// The tab's badge: going before failed before degraded, over the entity
// and its instances; nothing when all is well or there is no tab.
func TestStatusBadge(t *testing.T) {
	wd := newWorld(t)
	for ref, want := range map[string]string{
		"component:default/receipts": `{"items":{"status":{"icon":"cloud","label":"The latest deployment failed","subject":"Deployment","text":"Failed","tone":"danger"}}}`,
		"component:default/solo":     `{"items":{"status":{"icon":"cloud","label":"A deployment is going","subject":"Deployment","text":"In progress","tone":"info"}}}`,
		"component:default/quiet":    `{"items":{}}`,
		"group:default/dev":          `{"items":{}}`,
		"":                           `{"items":{}}`,
	} {
		rec := wd.get("/_kigumi/cap/badge.v1/badges?entity="+ref, "alice")
		if rec.Code != 200 || strings.TrimSpace(rec.Body.String()) != want {
			t.Errorf("%q: %d %s, want %s", ref, rec.Code, rec.Body, want)
		}
	}
	wd.sources["dagu"]["instance:default/receipts-prod"] = `{"source": {"title": "Dagu"}, "items": [` + dep("d~2", "1.4.2", "succeeded") + `]}`
	if got := strings.TrimSpace(wd.get("/_kigumi/cap/badge.v1/badges?entity=component:default/receipts", "alice").Body.String()); got != `{"items":{"status":{"icon":"cloud","label":"Live version is degraded","subject":"Deployment","text":"Degraded","tone":"warning"}}}` {
		t.Errorf("degraded: %s", got)
	}
}
