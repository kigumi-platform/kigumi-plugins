package main

import (
	"cmp"
	"encoding/json"
	"fmt"
	"io"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/workflowfields"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/entitytemplate"
)

const testToken = "tok"

const workflowEntity = `{"kind": "Workflow", "metadata": {"name": "new-service", "namespace": "default", "title": "Create a service"},
 "spec": {"type": "scaffold", "engine": "workflow-dagu", "workflow": "create-service",
  "steps": [{"title": "Service", "fields": ["NAME", "GONE"]}, {"title": "Empty", "fields": ["GONE"]}, {"title": "Deploy", "fields": ["ENV", "NAME"]}]}}`

type world struct {
	s        *server
	body     string // the last run asked for
	targeted bool   // the catalog has a Workflow with targets too
	// catalogDown has the catalog fail to list.
	catalogDown bool
	startAt     int
	triggers    string // the engine's triggers of new-service, JSON
	engineHref  string // where the engine says the workflow is, JSON
	providers   string // core's workflow.v1 providers, JSON; "" is an error
	// fields is new-service's spec.fields, JSON. entities are more the
	// catalog has, by the path after /_kigumi/cap/catalog.v1/entities/
	// ("403" is one the user may not read); the plugin's own read, without
	// an identity, gets the same, and may read any entity. queried is what queryEntities was asked,
	// each with its identity, and queryAns, when set, its answer.
	fields   string
	entities map[string]string
	queried  []map[string]any
	queryAns string
	// targetedDef, when set, is the targeted Workflow instead of targetedEntity.
	targetedDef string
	queryCode   int
	// permission.v1: denyUse are the refs workflows.field.use is refused on,
	// permDown has it fail, and permitted is every batch of checks it was
	// asked, as it was sent.
	denyUse   []string
	permDown  bool
	permitted [][]map[string]any
	// permsAns is core's list of the declared permissions, JSON; "" is an error.
	permsAns string
	// hook, when set, answers a call to core first, true when it did.
	hook func(w http.ResponseWriter, r *http.Request) bool
}

func newWorld(t *testing.T) *world {
	t.Helper()
	wd := &world{startAt: 201}
	core := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if wd.hook != nil && wd.hook(w, r) {
			return
		}
		switch r.URL.Path { // a Workflow's picker fields, asked as the plugin
		case "/_kigumi/pickers":
			w.Write([]byte(`{"items": [{"name": "region", "source": "regions/regions", "params": {}}]}`))
			return
		case "/_kigumi/cap/picker.v1@regions/pickers":
			w.Write([]byte(`{"items": [{"id": "regions", "label": "Regions", "params": [{"name": "cloud"}]}]}`))
			return
		case "/_kigumi/cap/picker.v1@ghost/pickers":
			w.WriteHeader(http.StatusNotFound)
			w.Write([]byte(`{"error": {"code": "capability_not_found", "message": "ghost"}}`))
			return
		case "/_kigumi/cap/picker.v1@down/pickers":
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		if r.URL.Path == "/_kigumi/permissions" { // plugins ask as themselves
			if r.Header.Get("Authorization") != "Bearer "+testToken || wd.permsAns == "" {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			w.Write([]byte(wd.permsAns))
			return
		}
		entity, isEntity := wd.entities[strings.TrimPrefix(r.URL.Path, "/_kigumi/cap/catalog.v1/entities/")]
		if r.Header.Get("X-Kigumi-Identity") != "user-token" && !(r.Method == "GET" && strings.HasPrefix(r.URL.Path, "/_kigumi/cap/catalog.v1/entities/") && r.Header.Get("X-Kigumi-Identity") == "") {
			t.Errorf("%s not called as the user", r.URL.Path)
		}
		switch {
		case isEntity && entity == "403":
			w.WriteHeader(http.StatusForbidden)
		case isEntity:
			w.Write([]byte(entity))
		case r.Method == "POST" && r.URL.Path == "/_kigumi/cap/catalog.v1/entities/query":
			var b map[string]any
			json.NewDecoder(r.Body).Decode(&b)
			wd.queried = append(wd.queried, b)
			if wd.queryCode != 0 {
				w.WriteHeader(wd.queryCode)
			}
			w.Write(withRows(t, narrowed([]byte(wd.queryAns), b["selector"]), b["rows"] == true))
		case r.URL.Path == "/_kigumi/cap/catalog.v1/entities":
			if r.URL.Query().Get("kind") != "Workflow" {
				t.Errorf("kind %q", r.URL.Query().Get("kind"))
			}
			if wd.catalogDown {
				w.WriteHeader(http.StatusServiceUnavailable)
				w.Write([]byte(`{"error": {"code": "provider_unavailable", "message": "down"}}`))
				return
			}
			// One per page, so a listing must read them all.
			items := []string{workflowEntity, `{"metadata": {"name": "another", "namespace": "ops"}, "spec": {}}`}
			if wd.targeted {
				items = append(items, cmp.Or(wd.targetedDef, targetedEntity))
			}
			offset, _ := strconv.Atoi(r.URL.Query().Get("offset"))
			page := items[min(offset, len(items)):min(offset+1, len(items))]
			fmt.Fprintf(w, `{"items": [%s], "total": %d, "complete": true}`, strings.Join(page, ","), len(items))
		case r.URL.Path == "/_kigumi/cap/catalog.v1/entities/workflow/ops/restart":
			w.Write([]byte(targetedEntity))
		case r.URL.Path == "/_kigumi/cap/catalog.v1/entities/component/default/receipts":
			w.Write([]byte(serviceEntity))
		case r.URL.Path == "/_kigumi/cap/catalog.v1/entities/component/default/db":
			w.Write([]byte(databaseEntity))
		case r.URL.Path == "/_kigumi/cap/permission.v1/authorize":
			if wd.permDown || r.Header.Get("Authorization") != "Bearer "+testToken {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			var in struct{ Checks []map[string]any }
			json.NewDecoder(r.Body).Decode(&in)
			wd.permitted = append(wd.permitted, in.Checks)
			results := make([]map[string]bool, len(in.Checks))
			for i, c := range in.Checks {
				ref, _ := c["resource"].(map[string]any)["ref"].(string)
				results[i] = map[string]bool{"allow": c["permission"] == "workflows.field.use" && !slices.Contains(wd.denyUse, ref)}
			}
			json.NewEncoder(w).Encode(map[string]any{"results": results})
		case r.URL.Path == "/_kigumi/cap/workflow.v1@workflow-dagu/workflows/ops/restart":
			w.Write([]byte(`{"fields": [{"name": "NAME", "type": "string"}], "canStart": true}`))
		case r.URL.Path == "/_kigumi/cap/catalog.v1/entities/workflow/default/new-service":
			e := workflowEntity
			if wd.fields != "" {
				e = strings.Replace(e, `"engine":`, `"fields": `+wd.fields+`, "engine":`, 1)
			}
			w.Write([]byte(e))
		case r.URL.Path == "/_kigumi/cap/workflow.v1@workflow-dagu/workflows/default/new-service":
			triggers := ""
			if wd.triggers != "" {
				triggers = `, "triggers": ` + wd.triggers
			}
			if wd.engineHref != "" {
				triggers += `, "engineHref": ` + wd.engineHref
			}
			w.Write([]byte(`{"fields": [{"name": "NAME", "type": "string"}, {"name": "ENV", "type": "string"}, {"name": "EXTRA", "type": "boolean"}], "canStart": true` + triggers + `}`))
		case r.URL.Path == "/_kigumi/providers/workflow.v1":
			if wd.providers == "" { // an error, whatever its body says
				w.WriteHeader(http.StatusServiceUnavailable)
				w.Write([]byte(`{"items": [{"name": "workflow-dagu", "title": "Wrong"}]}`))
				return
			}
			w.Write([]byte(wd.providers))
		case r.URL.Path == "/_kigumi/cap/workflow.v1@workflow-dagu/workflows/default/new-service/triggers/schedule/suspended" && r.Method == "PUT":
			b, _ := io.ReadAll(r.Body)
			wd.body = string(b)
			w.Write([]byte(`{"id": "schedule", "type": "cron", "suspended": true, "canSuspend": true}`))
		case r.URL.Path == "/_kigumi/cap/workflow.v1@workflow-dagu/workflows/default/new-service/runs" && r.Method == "POST":
			b, _ := io.ReadAll(r.Body)
			wd.body = string(b)
			w.WriteHeader(wd.startAt)
			if wd.startAt != 201 {
				w.Write([]byte(`{"error": {"code": "invalid_values", "message": "bad", "fields": {"NAME": "required"}}}`))
				return
			}
			w.Write([]byte(`{"id": "run-1", "href": "/x", "external": false}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(core.Close)
	wd.s = newServer(testToken)
	wd.s.core = core.URL
	wd.s.authz.Core = core.URL
	return wd
}

func (wd *world) call(method, path, body, ctype string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+testToken)
	req.Header.Set("X-Kigumi-Identity", "user-token")
	req.Header.Set("X-Forwarded-Prefix", "/workflows")
	if ctype != "" {
		req.Header.Set("Content-Type", ctype)
	}
	rec := httptest.NewRecorder()
	contracts.Handler(wd.s).ServeHTTP(rec, req)
	return rec
}

const apiPath = "/api/workflows/workflows"

func TestTokenRequired(t *testing.T) {
	rec := httptest.NewRecorder()
	contracts.Handler(newServer(testToken)).ServeHTTP(rec, httptest.NewRequest("GET", "/_kigumi/manifest", nil))
	if rec.Code != 401 {
		t.Errorf("%d", rec.Code)
	}
}

func TestPages(t *testing.T) {
	wd := newWorld(t)
	for path, want := range map[string]int{"/workflows/": 200, "/workflows/default/new-service": 200, "/workflows/a/b/c": 404, "/workflows/assets/workflows.js": 200, "/workflows/assets/nope": 404} {
		if rec := wd.call("GET", path, "", ""); rec.Code != want {
			t.Errorf("%s: %d", path, rec.Code)
		}
	}
	if rec := wd.call("GET", "/workflows/", "", ""); !strings.Contains(rec.Header().Get("Content-Security-Policy"), "default-src 'none'") {
		t.Error("no CSP")
	}
}

func TestList(t *testing.T) {
	var ans struct{ Items []listItem }
	rec := newWorld(t).call("GET", apiPath, "", "")
	if err := json.Unmarshal(rec.Body.Bytes(), &ans); err != nil || len(ans.Items) != 2 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if ans.Items[0].Title != "another" || ans.Items[1].Title != "Create a service" || ans.Items[0].Type != "" || ans.Items[1].Type != "scaffold" {
		t.Errorf("%+v", ans.Items)
	}
}

// TestListCatalogDown: a catalog that cannot list is an error, not an
// empty list.
func TestListCatalogDown(t *testing.T) {
	wd := newWorld(t)
	wd.catalogDown = true
	rec := wd.call("GET", apiPath, "", "")
	if rec.Code != 502 || !strings.Contains(rec.Body.String(), "catalog_error") {
		t.Errorf("%d %s", rec.Code, rec.Body)
	}
}

func TestCategories(t *testing.T) {
	wd := newWorld(t)
	list := func() (ans struct {
		Categories []category `json:"categories"`
	}) {
		rec := wd.call("GET", apiPath, "", "")
		if rec.Code != 200 {
			t.Fatalf("%d %s", rec.Code, rec.Body)
		}
		json.Unmarshal(rec.Body.Bytes(), &ans)
		return ans
	}
	if c := list().Categories; c == nil || len(c) != 0 {
		t.Errorf("without config: %v", c)
	}
	if err := wd.s.applyConfig([]byte(`{"categories": [{"type": "scaffold", "title": "Scaffold"}, {"type": "cicd", "title": "CI/CD"}]}`)); err != nil {
		t.Fatal(err)
	}
	if c := list().Categories; len(c) != 2 || c[0].Type != "scaffold" || c[1].Title != "CI/CD" {
		t.Errorf("%v", c)
	}
	for bad, want := range map[string]string{
		`{"categories": [{"type": "CI/CD", "title": "x"}]}`:                          "not a type",
		`{"categories": [{"type": "a", "title": " "}]}`:                              "title",
		`{"categories": [{"type": "a", "title": "x"}, {"type": "a", "title": "y"}]}`: "twice",
		`{"categories": [{"type": "a", "title": "x", "nope": 1}]}`:                   "nope",
	} {
		if err := wd.s.applyConfig([]byte(bad)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", bad, err)
		}
	}
}

func TestForm(t *testing.T) {
	rec := newWorld(t).call("GET", apiPath+"/default/new-service", "", "")
	var ans struct {
		Workflow listItem
		Pages    []page
		CanStart bool
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &ans); err != nil || rec.Code != 200 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	var got []string
	for _, p := range ans.Pages {
		s := p.Title + ":"
		for _, f := range p.Fields {
			s += " " + f["name"].(string)
		}
		got = append(got, s)
	}
	if strings.Join(got, "|") != "Service: NAME|Deploy: ENV|Other: EXTRA" || !ans.CanStart || ans.Workflow.Title != "Create a service" {
		t.Errorf("%v %+v", got, ans)
	}
	if strings.Contains(rec.Body.String(), "triggers") {
		t.Errorf("triggers without any: %s", rec.Body)
	}
}

// The engine's triggers are passed on as workflow.v1 documents them, no
// more of them than it allows.
func TestFormTriggers(t *testing.T) {
	wd := newWorld(t)
	one := `{"id": "schedule", "type": "cron", "title": "Nightly", "description": "d", "crons": ["0 2 * * *"],
	 "timezone": "Asia/Tokyo", "suspended": true, "canSuspend": true, "gated": true, "upcoming": ["2026-11-17T02:00:00+09:00"], "secret": "x",
	 "pause": {"outside": false, "by": "user:default/alice", "at": "2026-11-16T10:00:00Z", "reason": "migration", "until": "2026-11-17T09:00:00Z", "secret": "x"}}`
	wd.triggers = "[" + one + strings.Repeat(`, {"id": "t", "type": "cron", "suspended": false}`, 60) + "]"
	rec := wd.call("GET", apiPath+"/default/new-service", "", "")
	var ans struct{ Triggers []map[string]any }
	if err := json.Unmarshal(rec.Body.Bytes(), &ans); err != nil || rec.Code != 200 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	want := map[string]any{"id": "schedule", "type": "cron", "title": "Nightly", "description": "d", "crons": []any{"0 2 * * *"},
		"timezone": "Asia/Tokyo", "suspended": true, "canSuspend": true, "gated": true, "upcoming": []any{"2026-11-17T02:00:00+09:00"},
		"pause": map[string]any{"outside": false, "by": "user:default/alice", "at": "2026-11-16T10:00:00Z", "reason": "migration", "until": "2026-11-17T09:00:00Z"}}
	if len(ans.Triggers) != maxTriggers || !reflect.DeepEqual(ans.Triggers[0], want) {
		t.Errorf("%d triggers, first %v", len(ans.Triggers), ans.Triggers[0])
	}
	if got := ans.Triggers[1]; !reflect.DeepEqual(got, map[string]any{"id": "t", "type": "cron", "suspended": false, "canSuspend": false}) {
		t.Errorf("second %v", got)
	}
}

func TestPagesWithoutSteps(t *testing.T) {
	got := pages(nil, []field{{"name": "A"}, {"name": "B"}})
	if len(got) != 1 || got[0].Title != onlyPage || len(got[0].Fields) != 2 {
		t.Errorf("%+v", got)
	}
	if got := pages(nil, nil); len(got) != 0 {
		t.Errorf("no fields: %+v", got)
	}
}

func TestStart(t *testing.T) {
	wd := newWorld(t)
	const body = `{"id": "run-1", "values": {"NAME": "abc"}}`
	rec := wd.call("POST", apiPath+"/default/new-service/runs", body, "application/json")
	if rec.Code != 201 || wd.body != body || !strings.Contains(rec.Body.String(), `"href": "/x"`) {
		t.Errorf("%d %s, sent %s", rec.Code, rec.Body, wd.body)
	}
	wd.startAt = 422
	if rec := wd.call("POST", apiPath+"/default/new-service/runs", body, "application/json"); rec.Code != 422 {
		t.Errorf("the engine's answer: %d", rec.Code)
	}
	wd.body = ""
	if rec := wd.call("POST", apiPath+"/default/new-service/runs", body, "text/plain"); rec.Code != 415 || wd.body != "" {
		t.Errorf("not JSON: %d", rec.Code)
	}
}

func TestAPIErrors(t *testing.T) {
	wd := newWorld(t)
	for _, c := range []struct {
		method, path string
		want         int
	}{
		{"GET", apiPath + "/default/gone", 404},
		{"DELETE", apiPath, 404},
		{"GET", apiPath + "/default/new-service/runs", 404},
	} {
		if rec := wd.call(c.method, c.path, "", ""); rec.Code != c.want {
			t.Errorf("%s %s: %d", c.method, c.path, rec.Code)
		}
	}
	req := httptest.NewRequest("GET", apiPath, nil)
	req.Header.Set("Authorization", "Bearer "+testToken)
	req.Header.Set("X-Forwarded-Prefix", "/workflows")
	rec := httptest.NewRecorder()
	contracts.Handler(wd.s).ServeHTTP(rec, req)
	if rec.Code != 401 {
		t.Errorf("no user: %d", rec.Code)
	}
}

const (
	targetedEntity = `{"metadata": {"name": "restart", "namespace": "ops"}, "spec": {"type": "operations", "engine": "workflow-dagu",
 "targets": [{"kinds": ["resource"]}, {"kinds": ["component"], "types": ["service"]}],
 "prefill": {"NAME": "{name}", "ENV": "{labels.env}", "EXTRA": "{labels.nope}"}}}`
	serviceEntity  = `{"kind": "Component", "metadata": {"name": "receipts", "namespace": "default", "title": "Receipts", "labels": {"env": "prod"}}, "spec": {"type": "service"}}`
	databaseEntity = `{"kind": "Component", "metadata": {"name": "db", "namespace": "default"}, "spec": {"type": "database"}}`
	tabConfig      = `{"entityTab": {"match": {"kinds": ["component"]}}}`
)

func TestEntityList(t *testing.T) {
	wd := newWorld(t)
	wd.targeted = true
	if err := wd.s.applyConfig([]byte(tabConfig)); err != nil {
		t.Fatal(err)
	}
	var ans struct{ Items []listItem }
	rec := wd.call("GET", apiPath+"?entity=component:default/receipts", "", "")
	if err := json.Unmarshal(rec.Body.Bytes(), &ans); err != nil || len(ans.Items) != 1 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if ans.Items[0].Href != "/workflows/ops/restart?entity=component%3Adefault%2Freceipts" {
		t.Errorf("href %s", ans.Items[0].Href)
	}
	// The tab matches it, no workflow does.
	rec = wd.call("GET", apiPath+"?entity=component:default/db", "", "")
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"items":[]`) {
		t.Errorf("%d %s", rec.Code, rec.Body)
	}
	// Without an entity all are listed, without links.
	rec = wd.call("GET", apiPath, "", "")
	if strings.Contains(rec.Body.String(), `"href"`) || !strings.Contains(rec.Body.String(), `"restart"`) {
		t.Errorf("%s", rec.Body)
	}
	for ref, code := range map[string]int{"nope": 400, "component:default": 400, "component:a/../b": 400, "component:default/gone": 404} {
		if rec := wd.call("GET", apiPath+"?entity="+ref, "", ""); rec.Code != code {
			t.Errorf("%s: %d %s", ref, rec.Code, rec.Body)
		}
	}
}

func TestEntityConfigHasLastWord(t *testing.T) {
	wd := newWorld(t)
	wd.targeted = true
	const path = apiPath + "?entity=component:default/receipts"
	if rec := wd.call("GET", path, "", ""); rec.Code != 404 {
		t.Errorf("no tab: %d", rec.Code)
	}
	wd.s.applyConfig([]byte(`{"entityTab": {"match": {"kinds": ["api"]}}}`))
	if rec := wd.call("GET", path, "", ""); rec.Code != 404 {
		t.Errorf("tab elsewhere: %d", rec.Code)
	}
}

func TestEntityForm(t *testing.T) {
	wd := newWorld(t)
	wd.targeted = true
	wd.s.applyConfig([]byte(tabConfig))
	var ans struct {
		Prefill map[string]string
		Entity  string
	}
	rec := wd.call("GET", apiPath+"/ops/restart?entity=component:default/receipts", "", "")
	if err := json.Unmarshal(rec.Body.Bytes(), &ans); err != nil || rec.Code != 200 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if len(ans.Prefill) != 2 || ans.Prefill["NAME"] != "receipts" || ans.Prefill["ENV"] != "prod" || ans.Entity != "Receipts" {
		t.Errorf("%+v", ans)
	}
	if rec := wd.call("GET", apiPath+"/ops/restart?entity=component:default/db", "", ""); rec.Code != 404 {
		t.Errorf("not a target: %d", rec.Code)
	}
	rec = wd.call("GET", apiPath+"/ops/restart", "", "")
	if !strings.Contains(rec.Body.String(), `"prefill":{}`) {
		t.Errorf("%s", rec.Body)
	}
}

func TestBadTargets(t *testing.T) {
	var e entity
	json.Unmarshal([]byte(`{"spec": {"targets": "all", "prefill": 1}}`), &e)
	x := &target{entitytemplate.Entity{Kind: "Component"}}
	if e.appliesTo(x, nil) || len(e.prefill(x)) != 0 {
		t.Error("read")
	}
}

func TestExtensions(t *testing.T) {
	wd := newWorld(t)
	const path = "/_kigumi/cap/catalog-entity-ui.v1/extensions"
	wd.s.applyConfig([]byte(`{}`))
	if rec := wd.call("GET", path, "", ""); strings.Contains(rec.Body.String(), "workflows-tab") {
		t.Errorf("no tab: %s", rec.Body)
	}
	wd.s.applyConfig([]byte(tabConfig))
	rec := wd.call("GET", path, "", "")
	if !strings.Contains(rec.Body.String(), `"element":"workflows-tab"`) || !strings.Contains(rec.Body.String(), `"kinds":["component"]`) {
		t.Errorf("%s", rec.Body)
	}
	req := httptest.NewRequest("GET", path, nil)
	req.Header.Set("Authorization", "Bearer "+testToken)
	req.Header.Set("If-None-Match", rec.Header().Get("ETag"))
	again := httptest.NewRecorder()
	contracts.Handler(wd.s).ServeHTTP(again, req)
	if again.Code != 304 {
		t.Errorf("%d", again.Code)
	}
	if err := wd.s.applyConfig([]byte(`{"entityTab": {}}`)); err == nil {
		t.Error("a tab without a match")
	}
	if err := wd.s.applyConfig([]byte(`{"entityTab": {"match": {"not": [{}]}}}`)); err == nil || !strings.Contains(err.Error(), "entityTab.match.not[0]") {
		t.Errorf("an empty not entry: %v", err)
	}

	// A match with not goes only to a catalog that applies it, under
	// another ETag.
	wd.s.applyConfig([]byte(`{"entityTab": {"match": {"kinds": ["component"], "not": [{"types": ["library"]}]}}}`))
	ask := func(hdr ...string) *httptest.ResponseRecorder {
		req := httptest.NewRequest("GET", path, nil)
		req.Header.Set("Authorization", "Bearer "+testToken)
		for i := 0; i+1 < len(hdr); i += 2 {
			req.Header.Set(hdr[i], hdr[i+1])
		}
		rec := httptest.NewRecorder()
		contracts.Handler(wd.s).ServeHTTP(rec, req)
		return rec
	}
	with := ask("Kigumi-Match", "not")
	if !strings.Contains(with.Body.String(), `"not":[{"types":["library"]}]`) || with.Header().Get("Vary") != "Kigumi-Match" {
		t.Errorf("with not: %s", with.Body)
	}
	without := ask()
	if strings.Contains(without.Body.String(), "workflows-tab") || without.Header().Get("ETag") == with.Header().Get("ETag") {
		t.Errorf("without not: %s", without.Body)
	}
}

// A prefill template that does not parse, a typo among them, is left to the
// user rather than filled with nothing; the rest are filled.
func TestPrefillTemplates(t *testing.T) {
	var e entity
	json.Unmarshal([]byte(`{"metadata": {"name": "w"}, "spec": {"prefill": {"TYPO": "{nmae}", "BRACE": "a}", "NESTED": "{spec.a.b}",
 "NS": "{namespace}/{name}", "KIND": "{kind}", "GONE": "{spec.a.nope}"}}}`), &e)
	x := &target{entitytemplate.Entity{Kind: "Component", Spec: map[string]any{"a": map[string]any{"b": "deep"}}}}
	x.Metadata.Name = "receipts"
	got := e.prefill(x)
	want := map[string]string{"NESTED": "deep", "NS": "default/receipts", "KIND": "component"}
	if !maps.Equal(got, want) {
		t.Errorf("prefill: %v, want %v", got, want)
	}
}

func TestTargetsNot(t *testing.T) {
	svc := &target{entitytemplate.Entity{Kind: "Component", Spec: map[string]any{"type": "service"}}}
	lib := &target{entitytemplate.Entity{Kind: "Component", Spec: map[string]any{"type": "library"}}}
	for targets, want := range map[string][2]bool{
		`[{"kinds": ["component"], "not": [{"types": ["library"]}]}]`:         {true, false},
		`[{"kinds": ["component"], "not": [{}]}]`:                             {false, false}, // a bad not selects nothing
		`[{"kinds": ["component"], "not": [{}]}, {"types": ["library"]}]`:     {false, true},
		`[{"kinds": ["component"], "colour": "red"}]`:                         {false, false}, // a misspelt key selects nothing, not every component
		`[{"kinds": ["component"], "colour": "red"}, {"types": ["library"]}]`: {false, true},
	} {
		var e entity
		json.Unmarshal([]byte(`{"spec": {"targets": `+targets+`}}`), &e)
		if got := [2]bool{e.appliesTo(svc, nil), e.appliesTo(lib, nil)}; got != want {
			t.Errorf("%s: %v, want %v", targets, got, want)
		}
	}
}

func TestProtocol(t *testing.T) {
	wd := &world{s: newServer(testToken)}
	for _, c := range []struct {
		method, path, body string
		want               int
	}{
		{"GET", "/_kigumi/manifest", "", 200},
		{"GET", "/_kigumi/health", "", 503},
		{"PUT", "/_kigumi/config", "[]", 400},
		{"PUT", "/_kigumi/config", "{}", 204},
		{"GET", "/_kigumi/health", "", 200},
	} {
		if rec := wd.call(c.method, c.path, c.body, "application/json"); rec.Code != c.want {
			t.Errorf("%s %s: %d %s, want %d", c.method, c.path, rec.Code, rec.Body, c.want)
		}
	}
}

func TestPresence(t *testing.T) {
	wd := newWorld(t)
	wd.targeted = true
	wd.s.applyConfig([]byte(tabConfig))
	const path = "/_kigumi/cap/catalog-entity-ui.v1/presence?entity="
	for ref, want := range map[string]string{
		"component:default/receipts": `{"items":{"workflows":{"present":true}}}`,
		"component:default/db":       `{"items":{"workflows":{"present":false}}}`, // the tab matches it, no workflow does
	} {
		rec := wd.call("GET", path+ref, "", "")
		if rec.Code != 200 || strings.TrimSpace(rec.Body.String()) != want {
			t.Errorf("%s: %d %s, want %s", ref, rec.Code, rec.Body, want)
		}
	}
	for ref, code := range map[string]int{"": 400, "nope": 400, "component:default/gone": 404} {
		if rec := wd.call("GET", path+ref, "", ""); rec.Code != code {
			t.Errorf("%q: %d, want %d", ref, rec.Code, code)
		}
	}
	if rec := wd.call("GET", "/_kigumi/cap/catalog-entity-ui.v1/extensions", "", ""); !strings.Contains(rec.Body.String(), `"presence":true`) {
		t.Errorf("the tab does not declare presence: %s", rec.Body)
	}
}

// A trigger's pause or resume goes to the engine, as JSON only, and its
// answer comes back.
func TestSuspendTrigger(t *testing.T) {
	wd := newWorld(t)
	path := apiPath + "/default/new-service/triggers/schedule/suspended"
	const body = `{"suspended": true}`
	rec := wd.call("PUT", path, body, "application/json")
	if rec.Code != 200 || wd.body != body || !strings.Contains(rec.Body.String(), `"suspended": true`) {
		t.Errorf("%d %s, sent %s", rec.Code, rec.Body, wd.body)
	}
	if rec := wd.call("PUT", path, body, "text/plain"); rec.Code != 415 {
		t.Errorf("not JSON: %d", rec.Code)
	}
	for _, p := range []string{apiPath + "/default/new-service/triggers/a%2Fb/suspended", apiPath + "/default/new-service/triggers/" + strings.Repeat("x", 129) + "/suspended"} {
		if rec := wd.call("PUT", p, body, "application/json"); rec.Code != 404 {
			t.Errorf("%s: %d", p, rec.Code)
		}
	}
	if rec := wd.call("POST", path, body, "application/json"); rec.Code != 404 {
		t.Errorf("POST: %d", rec.Code)
	}
}

// The engine is named by its plugin's title as core gives it, else its
// name, and linked only by a web address.
func TestFormEngine(t *testing.T) {
	wd := newWorld(t)
	wd.providers = `{"items": [{"name": "other", "title": "Other"}, {"name": "workflow-dagu", "title": "Dagu (prod)", "status": "ready"}]}`
	for in, want := range map[string]string{
		`"https://dagu.example/dags/x"`: `"engine":{"title":"Dagu (prod)","href":"https://dagu.example/dags/x"}`,
		`"javascript:alert(1)"`:         `"engine":{"title":"Dagu (prod)"}`,
		`"//evil.example/x"`:            `"engine":{"title":"Dagu (prod)"}`,
		`"https:///x"`:                  `"engine":{"title":"Dagu (prod)"}`,
		``:                              `"engine":{"title":"Dagu (prod)"}`,
	} {
		wd.engineHref = in
		if body := wd.call("GET", apiPath+"/default/new-service", "", "").Body.String(); !strings.Contains(body, want) {
			t.Errorf("%s: %s", in, body)
		}
	}
	wd.engineHref = ""
	for providers, want := range map[string]string{
		`{"items": [{"name": "other", "title": "Other"}]}`:    "workflow-dagu",
		`{"items": [{"name": "workflow-dagu", "title": ""}]}`: "workflow-dagu",
		``:     "workflow-dagu",
		`nope`: "workflow-dagu",
	} {
		wd.providers = providers
		if body := wd.call("GET", apiPath+"/default/new-service", "", "").Body.String(); !strings.Contains(body, `"engine":{"title":"`+want+`"}`) {
			t.Errorf("%s: %s", providers, body)
		}
	}
}

// TestEntityFields: the form marks the Workflow's entity fields with the
// field picker, which is named by the plugin's own name; the options
// endpoint it had is gone.
func TestEntityFields(t *testing.T) {
	wd := newWorld(t)
	wd.fields = `{"ENV": {"entity": {"kinds": ["Environment"], "tiers": ["production"]}}, "NAME": {"entity": {"kinds": ["user", "group"], "owners": ["my-groups"], "not": [{"types": ["bot"]}]}, "multiple": true, "maxItems": 3}}`
	marks := func() map[string]string {
		rec := wd.call("GET", apiPath+"/default/new-service", "", "")
		if rec.Code != 200 {
			t.Fatalf("%d %s", rec.Code, rec.Body)
		}
		var form struct{ Pages []page }
		json.Unmarshal(rec.Body.Bytes(), &form)
		marks := map[string]string{}
		for _, p := range form.Pages {
			for _, f := range p.Fields {
				b, _ := json.Marshal(f["entity"])
				marks[f["name"].(string)] = string(b)
			}
		}
		return marks
	}
	if want := map[string]string{"NAME": `{"maxItems":3,"multiple":true,"source":"workflows/field"}`, "ENV": `{"maxItems":1,"multiple":false,"source":"workflows/field"}`, "EXTRA": "null"}; !reflect.DeepEqual(marks(), want) {
		t.Errorf("marks %v", marks())
	}
	wd.s.name = "flows"
	if m := marks()["ENV"]; !strings.Contains(m, `"source":"flows/field"`) {
		t.Errorf("renamed plugin: %s", m)
	}

	// The endpoint that listed options is not routed.
	for _, path := range []string{"/default/new-service/fields/NAME/options", "/default/new-service/fields/NAME/options?q=a"} {
		if rec := wd.call("GET", apiPath+path, "", ""); rec.Code != 404 {
			t.Errorf("%s: %d %s", path, rec.Code, rec.Body)
		}
	}

	// A field whose where takes the values of others says which, as the controls are named.
	wd.fields = `{"ENV": {"entity": {"kinds": ["environment"]}}, "NAME": {"entity": {"kinds": ["group"]}, "where": {"owners": ["{values.ENV}"], "labels": {"x": "{values.EXTRA}"}}}}`
	if want := map[string]string{"ENV": `{"maxItems":1,"multiple":false,"source":"flows/field"}`, "NAME": `{"depends":["ENV","EXTRA"],"maxItems":1,"multiple":false,"source":"flows/field"}`, "EXTRA": "null"}; !reflect.DeepEqual(marks(), want) {
		t.Errorf("depends: %v", marks())
	}
	wd.fields = `{"ENV": {"entity": {}}}`
	if rec := wd.call("GET", apiPath+"/default/new-service", "", ""); rec.Code != 422 || !strings.Contains(rec.Body.String(), "bad_workflow") {
		t.Errorf("bad fields: %d %s", rec.Code, rec.Body)
	}
}

// TestPickerFields: the form marks the Workflow's picker fields with their
// picker, its parameters filled in from the entity the run is for, or which
// template cannot be filled in.
func TestPickerFields(t *testing.T) {
	wd := newWorld(t)
	wd.fields = `{"ENV": {"picker": {"name": "region", "depends": ["NAME"]}}, "NAME": {"picker": {"source": "regions/regions", "params": {"cloud": ["aws", "gcp"]}}, "multiple": true}}`
	rec := wd.call("GET", apiPath+"/default/new-service", "", "")
	var form struct{ Pages []page }
	if err := json.Unmarshal(rec.Body.Bytes(), &form); err != nil || rec.Code != 200 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	marks := map[string]string{}
	for _, p := range form.Pages {
		for _, f := range p.Fields {
			b, _ := json.Marshal(f["picker"])
			marks[f["name"].(string)] = string(b)
		}
	}
	want := map[string]string{
		"ENV":   `{"depends":["NAME"],"maxItems":1,"multiple":false,"name":"region"}`,
		"NAME":  `{"maxItems":10,"multiple":true,"params":{"cloud":"aws,gcp"},"source":"regions/regions"}`,
		"EXTRA": "null",
	}
	if !reflect.DeepEqual(marks, want) {
		t.Errorf("marks %v", marks)
	}

	fields := []field{{"name": "R"}}
	pf, err := workflowfields.ParsePickers(map[string]any{"fields": map[string]any{"R": map[string]any{"picker": map[string]any{"source": "a/b", "params": map[string]any{"svc": "{name}", "team": "{labels.team}"}}}}})
	if err != nil {
		t.Fatal(err)
	}
	x := &target{}
	x.Metadata.Name, x.Metadata.Labels = "receipts", map[string]string{"team": "pay"}
	markPickerFields(fields, pf, x)
	if b, _ := json.Marshal(fields[0]["picker"]); string(b) != `{"maxItems":1,"multiple":false,"params":{"svc":"receipts","team":"pay"},"source":"a/b"}` {
		t.Errorf("filled %s", b)
	}
	x.Metadata.Labels = nil
	markPickerFields(fields, pf, x)
	if b, _ := json.Marshal(fields[0]["picker"]); string(b) != `{"maxItems":1,"multiple":false,"source":"a/b","unfilled":"{labels.team}"}` {
		t.Errorf("unfilled %s", b)
	}
}

// withRows is a queryEntities answer with, when rows were asked for, each
// item's row as a catalog would give it, which the field picker shows as
// it is: the entity's ref, its name and, for a limited one, that it is.
func withRows(t *testing.T, ans []byte, rows bool) []byte {
	var page map[string]any
	if !rows || json.Unmarshal(ans, &page) != nil {
		return ans
	}
	items, _ := page["items"].([]any)
	for _, it := range items {
		e, _ := it.(map[string]any)
		if e == nil || e["row"] != nil {
			continue
		}
		raw, _ := json.Marshal(e)
		ref, ok := workflowfields.EntityRef(raw)
		if !ok {
			continue
		}
		md, _ := e["metadata"].(map[string]any)
		row := map[string]any{"value": ref, "label": md["name"]}
		for _, mark := range []string{"limited", "starred"} {
			if e[mark] == true {
				row[mark] = true
			}
		}
		e["row"] = row
	}
	out, err := json.Marshal(page)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// narrowed is a queryEntities answer to a question about one value (a
// selector with names) narrowed by its kinds, names and namespaces, written
// out (no patterns), as a catalog would.
func narrowed(ans []byte, selector any) []byte {
	sel, _ := selector.(map[string]any)
	var page map[string]any
	if sel == nil || sel["names"] == nil || json.Unmarshal(ans, &page) != nil {
		return ans
	}
	has := func(key, v string) bool {
		list, ok := sel[key].([]any)
		if !ok {
			return true
		}
		for _, x := range list {
			if s, _ := x.(string); strings.EqualFold(s, v) {
				return true
			}
		}
		return false
	}
	items, _ := page["items"].([]any)
	kept := []any{}
	for _, it := range items {
		raw, _ := json.Marshal(it)
		ref, ok := workflowfields.EntityRef(raw)
		if !ok {
			continue
		}
		kind, rest, _ := strings.Cut(ref, ":")
		ns, name, _ := strings.Cut(rest, "/")
		if has("kinds", kind) && has("namespaces", ns) && has("names", name) {
			kept = append(kept, it)
		}
	}
	page["items"] = kept
	out, _ := json.Marshal(page)
	return out
}

// An entry the tab cannot tell alone, with tiers, problems, me, my-groups or
// a filter, is asked of the catalog as the user, pinned to the entity, once a
// request and only when its kinds take the entity; one the catalog cannot
// answer takes nothing.
func TestEntityListTargetsAskTheCatalog(t *testing.T) {
	wd := newWorld(t)
	wd.targeted = true
	wd.targetedDef = `{"metadata": {"name": "restart", "namespace": "ops"}, "spec": {"type": "operations", "engine": "workflow-dagu",
		"targets": [{"kinds": ["component"], "tiers": ["production"]}, {"kinds": ["resource"], "owners": ["me"]}]}}`
	if err := wd.s.applyConfig([]byte(tabConfig)); err != nil {
		t.Fatal(err)
	}
	listed := func() int {
		t.Helper()
		wd.queried = nil
		var ans struct{ Items []listItem }
		rec := wd.call("GET", apiPath+"?entity=component:default/receipts", "", "")
		if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &ans) != nil {
			t.Fatalf("%d %s", rec.Code, rec.Body)
		}
		return len(ans.Items)
	}
	wd.queryAns = `{"items": [` + serviceEntity + `], "complete": true}`
	if n := listed(); n != 1 {
		t.Errorf("the catalog takes it: %d listed", n)
	}
	want := `[{"limit":100,"selector":{"kinds":["component"],"names":["receipts"],"namespaces":["default"],"tiers":["production"]}}]`
	if got, _ := json.Marshal(wd.queried); string(got) != want {
		t.Errorf("asked\n%s\nwant\n%s", got, want)
	}
	wd.queryAns = `{"items": [], "complete": true}`
	if n := listed(); n != 0 {
		t.Errorf("the catalog does not take it: %d listed", n)
	}
	wd.queryCode, wd.queryAns = http.StatusServiceUnavailable, `{"error": {"code": "provider_unavailable", "message": "down"}}`
	if n := listed(); n != 0 {
		t.Errorf("the catalog cannot answer: %d listed", n)
	}
}
