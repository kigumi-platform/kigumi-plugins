package main

import (
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/entitymatch"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/health"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/logs"
)

const testToken = "tok"

var testIdentity = "h." + base64.RawURLEncoding.EncodeToString([]byte(`{"sub":"user:default/alice"}`)) + ".s"

const workflowEntity = `{"kind": "Workflow", "metadata": {"name": "new-service", "namespace": "default"},
 "spec": {"engine": "workflow-dagu", "workflow": "create-service"}}`

const daguDAG = `{"dag": {"paramDefs": [
 {"name": "NAME", "type": "string", "required": true, "minLength": 2, "maxLength": 5, "pattern": "^[a-z]+$"},
 {"name": "ENV", "type": "string", "enum": ["dev", "prod"], "default": "dev", "required": true},
 {"name": "REPLICAS", "type": "integer", "minimum": 1, "maximum": 9, "default": 2},
 {"name": "RATIO", "type": "number"},
 {"name": "PUBLIC", "type": "boolean", "default": false},
 {"type": "string"}]}}`

// world is a fake core and a fake Dagu.
type world struct {
	s *server
	// details are Dagu's details of create-service's runs by id; a run
	// without is aborted with no precondition. detailGets counts the asks.
	details    map[string]string
	detailGets int
	entity     string
	dag        string // what Dagu says of the DAG
	allow      bool
	noPerm     bool
	deny       string // a permission refused even when allow
	// denyUse are the refs workflows.field.use is refused on; useBatches is
	// how many checks of it each call carried.
	denyUse    []string
	downUse    bool // permission.v1 cannot answer a check of workflows.field.use
	useBatches []int
	denied     map[string]bool // more permissions refused even when allow
	// denyRun refuses checks that carry a context; checks is every check
	// asked, as sent.
	denyRun bool
	checks  []map[string]any
	// suspended is whether Dagu has the DAG suspended; suspends what it
	// was asked to set, and suspendAns how it answers.
	suspended  bool
	suspends   []bool
	suspendAns int
	runsTab    bool // the workflows plugin is installed and shows runs
	started    []map[string]any
	startAns   int
	startMsg   string

	// For the watcher: Dagu's finished runs, the catalog's Workflows and
	// whether it has read every source, how often they were listed,
	// whether notify.v1 is installed and how it answers, and what it got.
	runs       string
	workflows  string
	incomplete bool
	noCatalog  bool // core answers that no catalog is installed
	// catalog is more entities the catalog has, by path after
	// /_kigumi/cap/catalog.v1/entities/, read as the user ("403" refuses);
	// catalogAns, when set, is how it answers for them instead. full is
	// what the plugin's own read gets instead of what the user reads, by
	// the same path: what the closed catalog keeps from the user.
	catalog    map[string]string
	catalogAns int
	// regions are the values the regions/regions picker offers, by value:
	// "" for one that may be picked, else why it may not; lookups are what
	// it was asked, pickerAns its status when not 200.
	regions   map[string]string
	lookups   []*http.Request
	pickerAns int
	// ancestors are what the catalog says each entity of catalog is
	// inside, by its ref, for within.
	ancestors map[string][]string
	full      map[string]string
	fullReads atomic.Int32 // entities the plugin read in full (full=true)
	listed    int
	// pluginQueries counts the queries the plugin made for no user.
	pluginQueries int
	// hook answers a Dagu request first when it is set and says it did; the
	// run tests' Dagu is there. daguURL and key are where the plugin finds
	// Dagu, for configuring it again.
	hook      func(w http.ResponseWriter, r *http.Request) bool
	daguURL   string
	key       string
	notifyOff bool
	notifyAns int
	notified  []map[string]any
}

// query is catalog.v1's queryEntities over the entities of wd.catalog the
// user may read, with their tier as an Environment says it and their
// ancestors, for the user testIdentity names; asked as the plugin, for no
// user, over all of them.
func (wd *world) query(t *testing.T, w http.ResponseWriter, r *http.Request) {
	t.Helper()
	plugin := r.Header.Get("X-Kigumi-Identity") == ""
	wd.pluginQueries += map[bool]int{true: 1}[plugin]
	if !plugin && r.Header.Get("X-Kigumi-Identity") != testIdentity {
		t.Errorf("entities queried as %q", r.Header.Get("X-Kigumi-Identity"))
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	if wd.catalogAns != 0 {
		w.WriteHeader(wd.catalogAns)
		return
	}
	var in struct {
		Selector entitymatch.Match `json:"selector"`
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		t.Fatal(err)
	}
	who := &entitymatch.Identity{Ref: "user:default/alice", Groups: []string{"group:default/admins"}}
	if plugin {
		who = nil
	}
	items := []json.RawMessage{}
	for _, k := range slices.Sorted(maps.Keys(wd.catalog)) {
		if wd.catalog[k] == "403" {
			continue
		}
		e, err := entitymatch.FromJSON(json.RawMessage(wd.catalog[k]))
		if err != nil {
			t.Fatal(err)
		}
		e.Tier, e.TierKnown = fmt.Sprint(e.Spec["tier"]), e.Spec["tier"] != nil
		e.ProblemsKnown = true
		e.Ancestors, e.AncestorsKnown = wd.ancestors[strings.ToLower(e.Kind)+":"+cmp.Or(e.Namespace, "default")+"/"+e.Name], true
		if in.Selector.MatchesFor(e, who) {
			items = append(items, json.RawMessage(wd.catalog[k]))
		}
	}
	json.NewEncoder(w).Encode(map[string]any{"items": items, "complete": true})
}

func newWorld(t *testing.T) *world {
	t.Helper()
	wd := &world{entity: workflowEntity, dag: daguDAG, allow: true, runsTab: true, startAns: 200, suspendAns: 200,
		runs: `{"dagRuns": []}`, workflows: `{"items": []}`, notifyAns: 202}
	dagu := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer dagu-key" {
			t.Errorf("Dagu called with %q", r.Header.Get("Authorization"))
		}
		if wd.hook != nil && wd.hook(w, r) {
			return
		}
		switch {
		case r.Method == "GET" && r.URL.Path == "/api/v1/dags/create-service":
			if wd.suspended {
				w.Write([]byte(strings.TrimSuffix(strings.TrimSpace(wd.dag), "}") + `, "suspended": true}`))
				return
			}
			w.Write([]byte(wd.dag))
		case r.Method == "POST" && r.URL.Path == "/api/v1/dags/create-service/suspend":
			var b struct{ Suspend bool }
			json.NewDecoder(r.Body).Decode(&b)
			wd.suspends = append(wd.suspends, b.Suspend)
			if w.WriteHeader(wd.suspendAns); wd.suspendAns == 200 {
				wd.suspended = b.Suspend
			}
		case r.Method == "POST" && r.URL.Path == "/api/v1/dags/create-service/start":
			var b map[string]any
			json.NewDecoder(r.Body).Decode(&b)
			wd.started = append(wd.started, b)
			w.WriteHeader(wd.startAns)
			w.Write([]byte(wd.startMsg))
		case r.Method == "GET" && r.URL.Path == "/api/v1/dag-runs":
			w.Write([]byte(wd.runs))
		case r.Method == "GET" && strings.HasPrefix(r.URL.Path, "/api/v1/dag-runs/create-service/"):
			wd.detailGets++
			id := strings.TrimPrefix(r.URL.Path, "/api/v1/dag-runs/create-service/")
			if d, ok := wd.details[id]; ok {
				if d == "500" {
					w.WriteHeader(http.StatusInternalServerError)
					return
				}
				w.Write([]byte(d))
				return
			}
			fmt.Fprintf(w, `{"dagRunDetails": {"name": "create-service", "dagRunId": %q, "statusLabel": "aborted"}}`, id)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(dagu.Close)
	core := httptest.NewServer(contracts.Core(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := r.Header.Get("X-Kigumi-Identity")
		if id == "" && r.URL.Query().Get("full") == "true" {
			wd.fullReads.Add(1)
		}
		if full, ok := wd.full[strings.TrimPrefix(r.URL.Path, "/_kigumi/cap/catalog.v1/entities/")]; ok && id == "" {
			w.Write([]byte(full))
			return
		}
		switch {
		case r.Method == "POST" && r.URL.Path == "/_kigumi/cap/catalog.v1/entities/query":
			wd.query(t, w, r)
		case r.URL.Path == "/_kigumi/cap/catalog.v1/entities/workflow/default/new-service":
			if id != testIdentity && id != "" && !strings.HasPrefix(subject(id), "serviceaccount:") {
				t.Errorf("catalog called as %q", id)
			}
			if wd.entity == "" {
				http.NotFound(w, r)
				return
			}
			w.Write([]byte(wd.entity))
		case r.URL.Path == "/_kigumi/cap/catalog.v1/entities":
			if id != "" || r.URL.Query().Get("kind") != "workflow" {
				t.Errorf("Workflows listed as %q, kind %q", id, r.URL.Query().Get("kind"))
			}
			if wd.noCatalog {
				w.WriteHeader(http.StatusNotFound)
				w.Write([]byte(`{"error":{"code":"capability_not_found","message":"x"}}`))
				return
			}
			var ans map[string]any
			json.Unmarshal([]byte(wd.workflows), &ans)
			items, _ := ans["items"].([]any)
			ans["total"], ans["complete"] = len(items), !wd.incomplete
			wd.listed++
			json.NewEncoder(w).Encode(ans)
		case r.URL.Path == "/_kigumi/pickers":
			if r.Header.Get("Authorization") != "Bearer "+testToken || id != testIdentity {
				t.Errorf("named pickers asked with %q as %q", r.Header.Get("Authorization"), id)
			}
			w.Write([]byte(`{"items": [{"name": "region", "source": "regions/regions", "params": {"cloud": ["gcp"]}}]}`))
		case strings.HasPrefix(r.URL.Path, "/_kigumi/cap/picker.v1@regions/pickers/regions/values"):
			if r.Header.Get("Authorization") != "Bearer "+testToken || id != testIdentity {
				t.Errorf("picker asked with %q as %q", r.Header.Get("Authorization"), id)
			}
			wd.lookups = append(wd.lookups, r)
			if wd.pickerAns != 0 {
				w.WriteHeader(wd.pickerAns)
				return
			}
			var items []map[string]any
			for _, v := range r.URL.Query()["value"] {
				d, ok := wd.regions[v]
				if !ok {
					items = append(items, map[string]any{"value": v, "missing": true})
					continue
				}
				it := map[string]any{"value": v, "label": v}
				if d != "" {
					it["disabled"] = d
				}
				items = append(items, it)
			}
			json.NewEncoder(w).Encode(map[string]any{"items": items})
		case r.URL.Path == "/_kigumi/providers/notify.v1":
			if wd.notifyOff {
				w.Write([]byte(`{"items": []}`))
				return
			}
			w.Write([]byte(`{"items": [{"name": "notifications", "status": "ready"}]}`))
		case r.Method == "POST" && r.URL.Path == "/_kigumi/cap/notify.v1/notifications":
			if r.Header.Get("Authorization") != "Bearer "+testToken || id != "" {
				t.Errorf("notify.v1 called with %q as %q", r.Header.Get("Authorization"), id)
			}
			var b map[string]any
			json.NewDecoder(r.Body).Decode(&b)
			wd.notified = append(wd.notified, b)
			w.WriteHeader(wd.notifyAns)
		case wd.catalog != nil && strings.HasPrefix(r.URL.Path, "/_kigumi/cap/catalog.v1/entities/") && r.URL.Path != "/_kigumi/cap/catalog.v1/entities/workflow/default/new-service":
			if id != testIdentity && id != "" {
				t.Errorf("catalog called as %q", id)
			}
			e, ok := wd.catalog[strings.TrimPrefix(r.URL.Path, "/_kigumi/cap/catalog.v1/entities/")]
			switch {
			case wd.catalogAns != 0:
				w.WriteHeader(wd.catalogAns)
			case !ok:
				http.NotFound(w, r)
			case e == "403":
				w.WriteHeader(http.StatusForbidden)
			default:
				w.Write([]byte(e))
			}
		case r.URL.Path == "/_kigumi/cap/catalog.v1/entities/component/default/abc":
			w.Write([]byte(`{"kind": "Component", "metadata": {"name": "abc", "namespace": "default"}}`))
		case r.URL.Path == "/_kigumi/cap/catalog.v1/entities/component/default/receipts":
			w.Write([]byte(receiptsEntity))
		case r.URL.Path == "/_kigumi/cap/catalog.v1/entities/component/default/other":
			w.Write([]byte(`{"kind": "Component", "metadata": {"name": "other", "namespace": "default"}}`))
		case r.URL.Path == "/_kigumi/cap/permission.v1/authorize":
			if wd.noPerm {
				w.WriteHeader(http.StatusServiceUnavailable)
				w.Write([]byte(`{"error":{"code":"provider_unavailable","message":"down"}}`))
				return
			}
			var b struct{ Checks []map[string]any }
			json.NewDecoder(r.Body).Decode(&b)
			if wd.downUse && len(useChecks(b.Checks)) > 0 {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			if len(b.Checks) == 0 {
				t.Errorf("no checks")
			}
			results := make([]map[string]any, len(b.Checks))
			use := 0
			for i, c := range b.Checks {
				if c["permission"] == "" {
					t.Errorf("checks %+v", b.Checks)
				}
				_, hasContext := c["context"]
				perm, _ := c["permission"].(string)
				allow := wd.allow && perm != wd.deny && !wd.denied[perm] && !(wd.denyRun && hasContext)
				if perm == "workflows.field.use" {
					use++
					ref, _ := c["resource"].(map[string]any)["ref"].(string)
					allow = allow && !slices.Contains(wd.denyUse, ref)
				}
				results[i] = map[string]any{"allow": allow}
			}
			if use > 0 {
				wd.useBatches = append(wd.useBatches, use)
			}
			wd.checks = append(wd.checks, b.Checks...)
			json.NewEncoder(w).Encode(map[string]any{"results": results})
		case r.URL.Path == "/_kigumi/providers/catalog-entity-ui.v1":
			if !wd.runsTab {
				w.Write([]byte(`{"items": [{"name": "catalog-api-docs", "status": "ready"}]}`))
				return
			}
			w.Write([]byte(`{"items": [{"name": "workflows", "status": "ready"}]}`))
		case r.URL.Path == "/_kigumi/providers/catalog.v1":
			w.Write([]byte(`{"items": [{"name": "catalog", "status": "ready", "mount": "/catalog"}]}`))
		case r.URL.Path == "/_kigumi/cap/catalog-entity-ui.v1@workflows/extensions":
			if r.Header.Get("Kigumi-Match") != "not" {
				w.WriteHeader(http.StatusBadRequest) // asked as the catalog asks
				return
			}
			w.Write([]byte(`{"items": [{"id": "runs-card", "placement": "card", "match": {"kinds": ["workflow"]}},
			 {"id": "workflows", "placement": "tab", "match": {"kinds": ["component", "workflow"]}},
			 {"id": "runs", "placement": "tab", "match": {"kinds": ["component", "workflow"]}}]}`))
		default:
			http.NotFound(w, r)
		}
	})))
	t.Cleanup(core.Close)
	key := filepath.Join(t.TempDir(), "key")
	os.WriteFile(key, []byte("dagu-key\n"), 0o600)
	wd.daguURL, wd.key = dagu.URL, key
	wd.s = newServer(testToken)
	if p, err := openPauses(t.TempDir()); err != nil {
		t.Fatal(err)
	} else {
		wd.s.pauses = p
	}
	wd.s.core = core.URL
	wd.s.authz.Core = core.URL
	wd.s.catalog.Core = core.URL
	wd.s.pickers.Core = core.URL
	cfg, _ := json.Marshal(map[string]any{"url": dagu.URL, "externalUrl": "https://dagu.example.com/", "tokenFile": key,
		"labels": map[string]string{"service": "{name}", "env": "{labels.env}"}})
	if rec := wd.call("PUT", "/_kigumi/config", string(cfg)); rec.Code != 204 {
		t.Fatalf("config: %d %s", rec.Code, rec.Body)
	}
	return wd
}

func (wd *world) call(method, path, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+testToken)
	req.Header.Set("X-Kigumi-Identity", testIdentity)
	req.Header.Set("traceparent", testTraceParent)
	rec := httptest.NewRecorder()
	contracts.Handler(logs.Middleware(wd.s)).ServeHTTP(rec, req) // as main serves it
	return rec
}

// testTraceParent is the trace every test request is in.
const testTraceParent = "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01"

const (
	describePath = "/_kigumi/cap/workflow.v1/workflows/default/new-service"
	startPath    = describePath + "/runs"
	goodStart    = `{"id": "run-1", "values": {"NAME": "abc", "ENV": "prod", "REPLICAS": 3, "PUBLIC": true}}`
)

func TestTokenRequired(t *testing.T) {
	s := newServer(testToken)
	rec := httptest.NewRecorder()
	contracts.Handler(s).ServeHTTP(rec, httptest.NewRequest("GET", "/_kigumi/manifest", nil))
	if rec.Code != 401 {
		t.Errorf("no token: %d", rec.Code)
	}
}

func TestConfig(t *testing.T) {
	for raw, want := range map[string]string{
		`[]`:                     "JSON object",
		`{"labels": {"a": "b"}}`: "url",
		`{"url": "http://x", "externalUrl": "x", "labels": {"a": "b"}}`: "externalUrl",
		`{"url": "http://x", "labels": {"started-by": "b"}}`:            "set by the plugin",
		`{"url": "http://x", "labels": {"A": "b"}}`:                     "label key",
		`{"url": "http://x", "labels": {"a": "b"}, "nope": 1}`:          "nope",
	} {
		if _, err := readConfig([]byte(raw)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", raw, err)
		}
	}
	c, err := readConfig([]byte(`{"url": "http://dagu:8090/", "labels": {"a": "{name}"}}`))
	if err != nil || c.URL != "http://dagu:8090" || c.ExternalURL != c.URL {
		t.Errorf("%+v %v", c, err)
	}
}

func TestDescribe(t *testing.T) {
	wd := newWorld(t)
	rec := wd.call("GET", describePath, "")
	var ans struct {
		Fields   []field
		CanStart bool
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &ans); err != nil || rec.Code != 200 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if len(ans.Fields) != 5 || ans.Fields[0].Name != "NAME" || !ans.CanStart {
		t.Errorf("%+v", ans)
	}
	if b := rec.Body.String(); !strings.Contains(b, `"engineHref":"https://dagu.example.com/dags/create-service"`) {
		t.Errorf("engine: %s", b)
	}
	wd.allow = false
	if b := wd.call("GET", describePath, "").Body.String(); !strings.Contains(b, `"canStart":false`) {
		t.Errorf("denied: %s", b)
	}
	wd.noPerm = true
	if b := wd.call("GET", describePath, "").Body.String(); !strings.Contains(b, `"canStart":false`) {
		t.Errorf("permissions down must deny: %s", b)
	}
}

func TestWorkflowChecks(t *testing.T) {
	wd := newWorld(t)
	wd.entity = ""
	if rec := wd.call("GET", describePath, ""); rec.Code != 404 {
		t.Errorf("unreadable: %d", rec.Code)
	}
	wd.entity = strings.Replace(workflowEntity, `"engine": "workflow-dagu"`, `"engine": "other"`, 1)
	if rec := wd.call("POST", startPath, goodStart); rec.Code != 400 || !strings.Contains(rec.Body.String(), "wrong_engine") {
		t.Errorf("engine: %d %s", rec.Code, rec.Body)
	}
	// Run under another name, the plugin is the engine of that name only.
	wd.s.name = "other"
	if rec := wd.call("GET", describePath, ""); rec.Code != 200 {
		t.Errorf("renamed engine: %d %s", rec.Code, rec.Body)
	}
	wd.s.name = defaultPluginName
	wd.entity = strings.Replace(workflowEntity, `"create-service"`, `"a/b"`, 1)
	if rec := wd.call("GET", describePath, ""); rec.Code != 400 {
		t.Errorf("dag name: %d", rec.Code)
	}
	wd.entity = strings.Replace(workflowEntity, `"create-service"`, `"gone"`, 1)
	if rec := wd.call("GET", describePath, ""); rec.Code != 404 {
		t.Errorf("no such DAG: %d", rec.Code)
	}
	req := httptest.NewRequest("GET", describePath, nil)
	req.Header.Set("Authorization", "Bearer "+testToken)
	rec := httptest.NewRecorder()
	contracts.Handler(wd.s).ServeHTTP(rec, req)
	if rec.Code != 401 {
		t.Errorf("no identity: %d", rec.Code)
	}
	if len(wd.started) != 0 {
		t.Error("started something")
	}
}

func TestStart(t *testing.T) {
	wd := newWorld(t)
	rec := wd.call("POST", startPath, goodStart)
	if rec.Code != 201 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if len(wd.started) != 1 {
		t.Fatal("not started")
	}
	b := wd.started[0]
	var params map[string]any
	json.Unmarshal([]byte(b["params"].(string)), &params)
	if b["dagRunId"] != "run-1" || params["NAME"] != "abc" || params["REPLICAS"] != 3.0 || params["PUBLIC"] != true {
		t.Errorf("%v", b)
	}
	labels, _ := json.Marshal(b["labels"])
	if string(labels) != `["service=new-service","started-by=default/alice","kigumi-workflow=default/new-service"]` {
		t.Errorf("labels %s", labels)
	}
}

func TestStartRefused(t *testing.T) {
	wd := newWorld(t)
	wd.allow = false
	if rec := wd.call("POST", startPath, goodStart); rec.Code != 403 {
		t.Errorf("denied: %d", rec.Code)
	}
	wd.allow, wd.noPerm = true, true
	if rec := wd.call("POST", startPath, goodStart); rec.Code != 503 {
		t.Errorf("permissions down: %d", rec.Code)
	}
	wd.noPerm = false
	for _, body := range []string{`{`, `{"id": "a b", "values": {}}`, `{"id": "x", "values": {}, "more": 1}`} {
		if rec := wd.call("POST", startPath, body); rec.Code != 400 {
			t.Errorf("%s: %d", body, rec.Code)
		}
	}
	if len(wd.started) != 0 {
		t.Error("started something")
	}
}

// receiptsEntity is a production component that prefills fields.
const receiptsEntity = `{"kind": "Component", "metadata": {"name": "receipts", "namespace": "default", "labels": {"env": "prod"}}, "spec": {"replicas": "3"}}`

// prefilled is the Workflow with spec.prefill: NAME from the name, ENV from
// labels.env, REPLICAS from spec.replicas, RATIO from a field receipts lacks,
// PUBLIC from a template that does not parse.
var prefilled = strings.Replace(workflowEntity, `"engine":`,
	`"prefill": {"NAME": "{name}", "ENV": "{labels.env}", "REPLICAS": "{spec.replicas}", "RATIO": "{spec.ratio}", "PUBLIC": "{nmae}"}, "engine":`, 1)

// TestStartTarget: a run for an entity sends the entity as context.target
// and in context.entities,
// and the Workflow's spec.prefill holds the values to it.
func TestStartTarget(t *testing.T) {
	start := func(wd *world, values string) *httptest.ResponseRecorder {
		return wd.call("POST", startPath, `{"id": "run-1", "values": `+values+`, "entity": "component:default/receipts"}`)
	}
	// NAME is 2-5 lowercase letters, so receipts cannot be a NAME: give
	// the Workflow a NAME prefill only where it fits.
	wd := newWorld(t)
	wd.entity = strings.Replace(prefilled, `"NAME": "{name}", `, ``, 1)
	// Missing prefilled values are filled in; RATIO (no value on the
	// target) and PUBLIC (a template that does not parse) stay free.
	rec := start(wd, `{"NAME": "abc", "RATIO": 0.5, "PUBLIC": true}`)
	if rec.Code != 201 || len(wd.started) != 1 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	var params map[string]any
	json.Unmarshal([]byte(wd.started[0]["params"].(string)), &params)
	if params["ENV"] != "prod" || params["REPLICAS"] != 3.0 || params["RATIO"] != 0.5 || params["PUBLIC"] != true {
		t.Errorf("params %v", params)
	}
	ctx, _ := json.Marshal(wd.checks[len(wd.checks)-1]["context"])
	target := map[string]any{"ref": "component:default/receipts"}
	want, _ := json.Marshal(map[string]any{"labels": map[string]string{"service": "new-service", "started-by": "default/alice", "kigumi-workflow": "default/new-service"}, "target": target, "entities": []any{target}, "trigger": "manual"})
	if string(ctx) != string(want) {
		t.Errorf("context %s, want %s", ctx, want)
	}
	// The same values given are fine, typed as the form types them.
	wd.started = nil
	if rec := start(wd, `{"NAME": "abc", "ENV": "prod", "REPLICAS": 3}`); rec.Code != 201 {
		t.Errorf("same values: %d %s", rec.Code, rec.Body)
	}
	// Another value is refused, and Dagu is not asked.
	for values, field := range map[string]string{`{"NAME": "abc", "ENV": "dev"}`: "ENV", `{"NAME": "abc", "REPLICAS": 4}`: "REPLICAS"} {
		wd.started = nil
		rec := start(wd, values)
		if rec.Code != 422 || !strings.Contains(rec.Body.String(), `"`+field+`":"must be \"`) ||
			!strings.Contains(rec.Body.String(), "from component:default/receipts") || len(wd.started) != 0 {
			t.Errorf("%s: %d %s", values, rec.Code, rec.Body)
		}
	}
	// Without an entity there is no target and no prefill.
	wd.checks, wd.started = nil, nil
	if rec := wd.call("POST", startPath, `{"id": "run-1", "values": {"NAME": "abc", "ENV": "dev"}}`); rec.Code != 201 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	last := wd.checks[len(wd.checks)-1]["context"].(map[string]any)
	if _, ok := last["entities"]; ok {
		t.Error("entities without an entity")
	}
	if _, ok := last["target"]; ok {
		t.Error("target without an entity")
	}
}

// TestStartRunContext: the start is checked twice, first without context
// (may the user start this Workflow at all), then with the run's labels as
// context.labels, so a policy can refuse a production run.
func TestStartRunContext(t *testing.T) {
	wd := newWorld(t)
	if rec := wd.call("POST", startPath, goodStart); rec.Code != 201 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if len(wd.checks) != 2 {
		t.Fatalf("checks %v", wd.checks)
	}
	if _, ok := wd.checks[0]["context"]; ok || wd.checks[0]["permission"] != permRunStart {
		t.Errorf("first check %v", wd.checks[0])
	}
	second, _ := json.Marshal(wd.checks[1])
	want := `{"context":{"labels":{"kigumi-workflow":"default/new-service","service":"new-service","started-by":"default/alice"},"trigger":"manual"},"permission":"workflow.run.start",`
	if !strings.HasPrefix(string(second), want) || !strings.Contains(string(second), `"ref":"workflow:default/new-service"`) {
		t.Errorf("second check %s", second)
	}

	wd = newWorld(t)
	wd.denyRun = true
	rec := wd.call("POST", startPath, goodStart)
	if rec.Code != 403 || !strings.Contains(rec.Body.String(), "a policy forbids this run") {
		t.Errorf("run denied: %d %s", rec.Code, rec.Body)
	}
	if len(wd.started) != 0 {
		t.Error("Dagu called for a denied run")
	}
	if rec := wd.call("GET", describePath, ""); rec.Code != 200 || !strings.Contains(rec.Body.String(), `"canStart":true`) {
		t.Errorf("describe must not carry run context: %d %s", rec.Code, rec.Body)
	}
}

func TestRepeatedSubmit(t *testing.T) {
	wd := newWorld(t)
	first := wd.call("POST", startPath, goodStart).Body.String()
	wd.startAns, wd.startMsg = 409, `{"code":"already_exists","message":"dag-run ID run-1 already exists for DAG create-service"}`
	rec := wd.call("POST", startPath, goodStart)
	if rec.Code != 201 || rec.Body.String() != first {
		t.Errorf("%d %s", rec.Code, rec.Body)
	}
	wd.startMsg = `{"message":"singleton: already running"}`
	if rec := wd.call("POST", startPath, goodStart); rec.Code != 502 {
		t.Errorf("another conflict: %d", rec.Code)
	}
}

func TestDaguRefuses(t *testing.T) {
	wd := newWorld(t)
	wd.startAns, wd.startMsg = 400, `{"message":"parameter validation failed"}`
	if rec := wd.call("POST", startPath, goodStart); rec.Code != 422 || !strings.Contains(rec.Body.String(), "parameter validation failed") {
		t.Errorf("%d %s", rec.Code, rec.Body)
	}
	wd.startAns = 403
	if rec := wd.call("POST", startPath, goodStart); rec.Code != 502 {
		t.Errorf("%d", rec.Code)
	}
}

func TestRunLink(t *testing.T) {
	wd := newWorld(t)
	var ans struct {
		Href     string
		External bool
	}
	read := func() {
		t.Helper()
		ans.External = false
		if err := json.Unmarshal(wd.call("POST", startPath, goodStart).Body.Bytes(), &ans); err != nil {
			t.Fatal(err)
		}
	}
	read()
	if ans.Href != "/catalog/workflow/default/new-service/-/workflows/runs#run=workflow-dagu/create-service~run-1" || ans.External {
		t.Errorf("%+v", ans)
	}
	wd.runsTab = false
	read()
	if ans.Href != "https://dagu.example.com/dag-runs/create-service/run-1" || !ans.External {
		t.Errorf("no workflows plugin: %+v", ans)
	}
}

func TestExtensionMatches(t *testing.T) {
	wd := newWorld(t)
	x := extension{}
	var e entity
	json.Unmarshal([]byte(workflowEntity), &e)
	matches := func() bool { return x.Match.Check() == nil && wd.s.selects(t.Context(), &x.Match, &e) }
	x.Match.Kinds = []string{"component"}
	if matches() {
		t.Error("a component tab on a workflow")
	}
	x.Match.Kinds = []string{"WORKFLOW"}
	if !matches() {
		t.Error("kinds match without case")
	}
	x.Match.Not = []entitymatch.Match{{Kinds: []string{"workflow"}}}
	if matches() {
		t.Error("not leaves it out")
	}
	x.Match.Not = []entitymatch.Match{{}}
	if matches() {
		t.Error("a bad not selects nothing")
	}
	if wd.pluginQueries != 0 {
		t.Errorf("the catalog asked %d times for what the entity says", wd.pluginQueries)
	}
}

// What only the catalog knows, within, tiers and problems, it is asked, as
// the plugin, so that match never depends on who looks; me selects nothing,
// with no one to ask for, and a catalog that cannot answer takes nothing.
func TestSelectsAsksTheCatalog(t *testing.T) {
	wd := newWorld(t)
	wd.catalog = map[string]string{"workflow/default/new-service": workflowEntity}
	wd.ancestors = map[string][]string{"workflow:default/new-service": {"system:default/billing", "domain:default/commerce"}}
	var e entity
	json.Unmarshal([]byte(workflowEntity), &e)
	for match, want := range map[string]bool{
		`{"within": ["domain:commerce"]}`:                     true,
		`{"kinds": ["workflow"], "within": ["domain:other"]}`: false,
		`{"not": [{"within": ["system:billing"]}]}`:           false,
		`{"within": ["domain:commerce"], "owners": ["me"]}`:   false,
		`{"problems": "none"}`:                                true,
	} {
		var m entitymatch.Match
		if err := json.Unmarshal([]byte(match), &m); err != nil {
			t.Fatal(err)
		}
		if got := wd.s.selects(t.Context(), &m, &e); got != want {
			t.Errorf("%s: %v, want %v", match, got, want)
		}
	}
	if wd.pluginQueries != 4 {
		t.Errorf("%d queries as the plugin, want 4", wd.pluginQueries)
	}
	wd.catalogAns = http.StatusServiceUnavailable
	if m := (entitymatch.Match{Within: []string{"domain:commerce"}}); wd.s.selects(t.Context(), &m, &e) {
		t.Error("a catalog that cannot answer took it")
	}
}

func TestValidate(t *testing.T) {
	var ans struct {
		DAG struct {
			ParamDefs []field `json:"paramDefs"`
		} `json:"dag"`
	}
	json.Unmarshal([]byte(daguDAG), &ans)
	fields := ans.DAG.ParamDefs[:5]
	for _, c := range []struct {
		name   string
		values map[string]any
		field  string
		want   string
	}{
		{"required", map[string]any{}, "NAME", "required"},
		{"empty is left out", map[string]any{"NAME": ""}, "NAME", "required"},
		{"short", map[string]any{"NAME": "a"}, "NAME", "at least 2"},
		{"long", map[string]any{"NAME": "abcdef"}, "NAME", "at most 5"},
		{"pattern", map[string]any{"NAME": "AB"}, "NAME", "right form"},
		{"type", map[string]any{"NAME": 1.0}, "NAME", "text"},
		{"enum", map[string]any{"NAME": "ab", "ENV": "x"}, "ENV", "choices"},
		{"low", map[string]any{"NAME": "ab", "REPLICAS": 0.0}, "REPLICAS", "at least 1"},
		{"high", map[string]any{"NAME": "ab", "REPLICAS": 10.0}, "REPLICAS", "at most 9"},
		{"integer", map[string]any{"NAME": "ab", "REPLICAS": 1.5}, "REPLICAS", "whole number"},
		{"number", map[string]any{"NAME": "ab", "RATIO": "x"}, "RATIO", "number"},
		{"boolean", map[string]any{"NAME": "ab", "PUBLIC": "yes"}, "PUBLIC", "true or false"},
		{"unknown", map[string]any{"NAME": "ab", "OTHER": 1.0}, "OTHER", "not a field"},
	} {
		_, problems := validate(fields, c.values)
		if !strings.Contains(problems[c.field], c.want) {
			t.Errorf("%s: %v", c.name, problems)
		}
	}
	params, problems := validate(fields, map[string]any{"NAME": "ab", "RATIO": 1.5})
	if len(problems) != 0 || len(params) != 2 {
		t.Errorf("%v %v", params, problems)
	}
}

func TestStartedBy(t *testing.T) {
	enc := func(s string) string { return "h." + base64.RawURLEncoding.EncodeToString([]byte(s)) + ".s" }
	for tok, want := range map[string]string{
		testIdentity:                 "default/alice",
		enc(`{"sub":"user:ns/Bob"}`): "ns/bob",
		enc(`{"sub":"a,b=c"}`):       "",
		"nonsense":                   "",
		"a.!.c":                      "",
	} {
		if got := startedBy(tok); got != want {
			t.Errorf("%s: %q", tok, got)
		}
	}
}

func TestStartLabels(t *testing.T) {
	own := func(labels string) string {
		return strings.Replace(workflowEntity, `"engine":`, `"labels": `+labels+`, "engine":`, 1)
	}
	for labels, want := range map[string]string{
		// Values of the form, defaults, fixed text; config has the last word.
		`{"app": "{values.NAME}", "env": "{values.ENV}", "n": "{values.REPLICAS}", "p": "{values.PUBLIC}", "team": "platform"}`: `["app=abc","env=dev","n=2","p=false","service=new-service","team=platform","started-by=default/alice","kigumi-workflow=default/new-service"]`,
		`{"service": "receipts"}`: `["service=new-service","started-by=default/alice","kigumi-workflow=default/new-service"]`,
		// A field without a value replaces nothing and is left out.
		`{"env": "dev", "x": "{values.NOPE}"}`: `["env=dev","service=new-service","started-by=default/alice","kigumi-workflow=default/new-service"]`,
	} {
		wd := newWorld(t)
		wd.entity = own(labels)
		if rec := wd.call("POST", startPath, `{"id": "run-1", "values": {"NAME": "abc"}}`); rec.Code != 201 {
			t.Fatalf("%s: %d %s", labels, rec.Code, rec.Body)
		}
		if got, _ := json.Marshal(wd.started[0]["labels"]); string(got) != want {
			t.Errorf("%s: %s", labels, got)
		}
	}
	for _, labels := range []string{`"x"`, `{"a": 1}`, `{"A": "b"}`, `{"a": "{nope}"}`, `{"started-by": "bob"}`, `{"a": "not ok"}`} {
		wd := newWorld(t)
		wd.entity = own(labels)
		if rec := wd.call("POST", startPath, goodStart); rec.Code != 422 || !strings.Contains(rec.Body.String(), "bad_label") || len(wd.started) != 0 {
			t.Errorf("%s: %d %s", labels, rec.Code, rec.Body)
		}
	}
}

func TestStartLinksToEntity(t *testing.T) {
	const labelled = `"labels": {"service": "{values.NAME}"}, "engine":`
	start := func(wd *world, entity string) map[string]any {
		t.Helper()
		c := wd.s.cfg.Load()
		cfg, _ := json.Marshal(map[string]any{"url": c.URL, "externalUrl": c.ExternalURL, "tokenFile": c.TokenFile,
			"labels": map[string]string{"workflow": "{name}"}, "entityLabels": map[string]string{"service": "{name}", "env": "{labels.env}"}})
		if err := wd.s.applyConfig(cfg); err != nil {
			t.Fatal(err)
		}
		rec := wd.call("POST", startPath, `{"id": "run-1", "values": {"NAME": "abc"}, "entity": "`+entity+`"}`)
		if rec.Code != 201 {
			t.Fatalf("%d %s", rec.Code, rec.Body)
		}
		var ans map[string]any
		json.Unmarshal(rec.Body.Bytes(), &ans)
		return ans
	}
	wd := newWorld(t)
	wd.entity = strings.Replace(workflowEntity, `"engine":`, labelled, 1)
	const onEntity = "/catalog/component/default/abc/-/workflows/runs#run=workflow-dagu/create-service~run-1"
	if ans := start(wd, "component:default/abc"); ans["href"] != onEntity || ans["external"] != false || ans["runId"] != "create-service~run-1" {
		t.Errorf("%v", ans)
	}
	const onWorkflow = "/catalog/workflow/default/new-service/-/workflows/runs#run=workflow-dagu/create-service~run-1"
	wd = newWorld(t)
	wd.entity = strings.Replace(workflowEntity, `"engine":`, labelled, 1)
	if ans := start(wd, "component:default/other"); ans["href"] != onWorkflow {
		t.Errorf("other: %v", ans)
	}
	// The entity's kind's labels find its runs when there are some, so
	// they say where the run shows, as its Runs tab lists them.
	wd = newWorld(t)
	wd.entity = strings.Replace(workflowEntity, `"engine":`, `"labels": {"comp": "{values.NAME}"}, "engine":`, 1)
	c := wd.s.cfg.Load()
	cfg, _ := json.Marshal(map[string]any{"url": c.URL, "externalUrl": c.ExternalURL, "tokenFile": c.TokenFile,
		"entityLabels": map[string]string{"service": "{name}"}, "kindLabels": map[string]any{"component": map[string]string{"comp": "{name}"}}})
	if err := wd.s.applyConfig(cfg); err != nil {
		t.Fatal(err)
	}
	if rec := wd.call("POST", startPath, `{"id": "run-1", "values": {"NAME": "abc"}, "entity": "component:default/abc"}`); !strings.Contains(rec.Body.String(), `"href":"`+onEntity+`"`) {
		t.Errorf("kind labels: %d %s", rec.Code, rec.Body)
	}
	// An entity the user cannot read, or a malformed ref, is refused, not
	// dropped, and Dagu is not asked.
	for _, entity := range []string{"component:default/gone", "nonsense", "component:default/"} {
		wd := newWorld(t)
		rec := wd.call("POST", startPath, `{"id": "run-1", "values": {"NAME": "abc"}, "entity": "`+entity+`"}`)
		if rec.Code != 422 || !strings.Contains(rec.Body.String(), `"code":"bad_entity"`) || !strings.Contains(rec.Body.String(), "no such entity") || len(wd.started) != 0 {
			t.Errorf("%s: %d %s, started %d", entity, rec.Code, rec.Body, len(wd.started))
		}
		if len(wd.checks) != 0 {
			t.Errorf("%s: checked permissions before the entity", entity)
		}
	}
}

func TestStartNoConfiguredLabels(t *testing.T) {
	wd := newWorld(t)
	c := wd.s.cfg.Load()
	cfg, _ := json.Marshal(map[string]any{"url": c.URL, "externalUrl": c.ExternalURL, "tokenFile": c.TokenFile})
	if err := wd.s.applyConfig(cfg); err != nil {
		t.Fatal(err)
	}
	wd.entity = strings.Replace(workflowEntity, `"engine":`, `"labels": {"a": "b"}, "engine":`, 1)
	rec := wd.call("POST", startPath, goodStart)
	if rec.Code != 201 || !strings.Contains(rec.Body.String(), `"external":true`) {
		t.Errorf("%d %s", rec.Code, rec.Body)
	}
}

func TestProtocol(t *testing.T) {
	fresh := &world{s: newServer(testToken)}
	if rec := fresh.call("GET", "/_kigumi/health", ""); rec.Code != 503 {
		t.Errorf("health before config: %d", rec.Code)
	}
	if rec := fresh.call("PUT", "/_kigumi/config", "[]"); rec.Code != 400 {
		t.Errorf("bad config: %d", rec.Code)
	}
	wd := newWorld(t)
	if rec := wd.call("GET", "/_kigumi/health", ""); rec.Code != 200 {
		t.Errorf("health: %d", rec.Code)
	}
	if rec := wd.call("GET", "/_kigumi/manifest", ""); rec.Code != 200 {
		t.Errorf("manifest: %d", rec.Code)
	}
}

// A DAG that declares KIGUMI_STARTED_BY, KIGUMI_WORKFLOW, KIGUMI_ENTITY,
// KIGUMI_VALUES or TRACEPARENT is told about its run in them: they are not
// fields of its form, and what the form sends for them is refused.
func TestRunParams(t *testing.T) {
	wd := newWorld(t)
	wd.dag = `{"dag": {"paramDefs": [
	 {"name": "NAME", "type": "string", "required": true},
	 {"name": "REPLICAS", "type": "integer", "default": 2},
	 {"name": "PUBLIC", "type": "boolean"},
	 {"name": "KIGUMI_STARTED_BY", "type": "string", "default": ""},
	 {"name": "KIGUMI_WORKFLOW", "type": "string", "default": ""},
	 {"name": "KIGUMI_ENTITY", "type": "string", "default": ""},
	 {"name": "KIGUMI_VALUES", "type": "string", "default": ""},
	 {"name": "TRACEPARENT", "type": "string", "default": ""}]}}`

	rec := wd.call("GET", describePath, "")
	if rec.Code != 200 || strings.Contains(rec.Body.String(), "KIGUMI_") || strings.Contains(rec.Body.String(), "TRACEPARENT") {
		t.Fatalf("form shows run params: %d %s", rec.Code, rec.Body)
	}
	for _, p := range []string{"KIGUMI_STARTED_BY", "TRACEPARENT"} {
		if rec := wd.call("POST", startPath, `{"id": "run-1", "values": {"NAME": "abc", "`+p+`": "x"}}`); rec.Code != 422 {
			t.Errorf("form set run param %s: %d %s", p, rec.Code, rec.Body)
		}
	}
	for entity, want := range map[string]string{"Component:default/abc": "component:default/abc", "": ""} {
		wd.started = nil
		if rec := wd.call("POST", startPath, `{"id": "run-1", "values": {"NAME": "abc"}, "entity": "`+entity+`"}`); rec.Code != 201 {
			t.Fatalf("%d %s", rec.Code, rec.Body)
		}
		var params map[string]any
		json.Unmarshal([]byte(wd.started[0]["params"].(string)), &params)
		if params["KIGUMI_STARTED_BY"] != "user:default/alice" || params["KIGUMI_WORKFLOW"] != "workflow:default/new-service" || params["KIGUMI_ENTITY"] != want || params["NAME"] != "abc" {
			t.Errorf("%s: %v", entity, params)
		}
		// The form's values with their types, defaults included; an
		// optional field left out with no default is not there.
		// The run is in the trace of the request that started it.
		if got := params["TRACEPARENT"]; got != testTraceParent {
			t.Errorf("TRACEPARENT %v, want %s", got, testTraceParent)
		}
		if got := params["KIGUMI_VALUES"]; got != `{"NAME":"abc","REPLICAS":2}` {
			t.Errorf("KIGUMI_VALUES %v", got)
		}
	}
	if rec := wd.call("POST", startPath, `{"id": "run-1", "values": {"KIGUMI_VALUES": "{}", "NAME": "abc"}}`); rec.Code != 422 {
		t.Errorf("form set KIGUMI_VALUES: %d %s", rec.Code, rec.Body)
	}
	wd.started = nil
	if rec := wd.call("POST", startPath, `{"id": "run-1", "values": {"NAME": "x\"<y>", "REPLICAS": 5, "PUBLIC": true}}`); rec.Code != 201 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	var params map[string]any
	json.Unmarshal([]byte(wd.started[0]["params"].(string)), &params)
	var values map[string]any
	if err := json.Unmarshal([]byte(params["KIGUMI_VALUES"].(string)), &values); err != nil || values["NAME"] != `x"<y>` || values["REPLICAS"] != 5.0 || values["PUBLIC"] != true {
		t.Errorf("KIGUMI_VALUES %v %v", params["KIGUMI_VALUES"], err)
	}

	// A DAG that declares none is sent none: Dagu would refuse them.
	wd = newWorld(t)
	wd.call("POST", startPath, goodStart)
	if p := wd.started[0]["params"].(string); strings.Contains(p, "KIGUMI_") {
		t.Errorf("%s", p)
	}
}

// The DAG's schedule is one trigger: its crons, its zone and next runs as
// Dagu works them out, and in words what is not a cron.
func TestDescribeTriggers(t *testing.T) {
	wd := newWorld(t)
	describe := func() map[string]any {
		t.Helper()
		rec := wd.call("GET", describePath, "")
		var ans map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &ans); err != nil || rec.Code != 200 {
			t.Fatalf("%d %s", rec.Code, rec.Body)
		}
		return ans
	}
	if _, ok := describe()["triggers"]; ok {
		t.Error("a DAG without a schedule has triggers")
	}
	upcoming := `[{"time": "2026-11-17T02:00:00+09:00", "scheduleIndex": 0, "timezone": "Asia/Tokyo"},
	 {"time": "2026-11-18T02:00:00+09:00", "scheduleIndex": 0, "timezone": "Asia/Tokyo"},
	 {"time": "2026-11-19T02:00:00+09:00", "scheduleIndex": 0, "timezone": "Asia/Tokyo"},
	 {"time": "2026-11-20T02:00:00+09:00", "scheduleIndex": 0, "timezone": "Asia/Tokyo"},
	 {"time": "2026-11-21T02:00:00+09:00", "scheduleIndex": 0, "timezone": "Asia/Tokyo"},
	 {"time": "2026-11-22T02:00:00+09:00", "scheduleIndex": 0, "timezone": "Asia/Tokyo"}]`
	dag := func(extra, top string) string {
		return `{"dag": {"paramDefs": [], "schedule": [{"expression": "0 2 * * *"}, {"kind": "cron", "expression": "0 9 * * 1", "calendar": "jp"},
		 {"kind": "at", "at": "2026-12-01T09:00:00+09:00"}], "upcomingRuns": ` + upcoming + extra + `}` + top + `}`
	}
	wd.dag = dag("", "")
	want := map[string]any{"id": "schedule", "type": "cron", "title": "Schedule", "canSuspend": true,
		"description": "0 9 * * 1 fires on the business days of calendar jp. Once at 2026-12-01T09:00:00+09:00.",
		"crons":       []any{"0 2 * * *", "0 9 * * 1"}, "timezone": "Asia/Tokyo", "suspended": false, "gated": false,
		"upcoming": []any{"2026-11-17T02:00:00+09:00", "2026-11-18T02:00:00+09:00", "2026-11-19T02:00:00+09:00",
			"2026-11-20T02:00:00+09:00", "2026-11-21T02:00:00+09:00"}}
	if got := describe()["triggers"]; !reflect.DeepEqual(got, []any{want}) {
		t.Errorf("triggers %v,\nwant %v", got, want)
	}
	// Its runs ask the gate about this Workflow.
	wd.dag = dag(`, "preconditions": [{"condition": "kigumi workflow gate default/new-service --run \"$DAG_NAME~$DAG_RUN_ID\" --on-error allow"}]`, "")
	if tr := describe()["triggers"].([]any)[0].(map[string]any); tr["gated"] != true {
		t.Errorf("gated: %v", tr["gated"])
	}
	wd.dag = dag("", "")
	wd.deny = permTriggerManage
	if tr := describe()["triggers"].([]any)[0].(map[string]any); tr["canSuspend"] != false || describe()["canStart"] != true {
		t.Errorf("without %s: %v", permTriggerManage, tr)
	}
	wd.deny, wd.noPerm = "", true
	if tr := describe()["triggers"].([]any)[0].(map[string]any); tr["canSuspend"] != false {
		t.Errorf("permissions down: %v", tr)
	}
	wd.noPerm = false
	// While none of the upcoming runs will start, none are told.
	for name, c := range map[string][2]string{
		"suspended":       {"", `, "suspended": true`},
		"held suspended":  {`, "upcomingRunsHold": "suspended"`, ""},
		"scheduler pause": {`, "upcomingRunsHold": "schedulerPaused"`, ""},
	} {
		wd.dag = dag(c[0], c[1])
		tr := describe()["triggers"].([]any)[0].(map[string]any)
		if _, ok := tr["upcoming"]; ok || tr["suspended"] != (name != "scheduler pause") {
			t.Errorf("%s: %v", name, tr)
		}
		if paused := strings.Contains(tr["description"].(string), "scheduler is paused"); paused != (name == "scheduler pause") {
			t.Errorf("%s: %v", name, tr)
		}
	}
	// Bounds: at most 10 crons, none too long, the words cut.
	entries := []string{`{"expression": "` + strings.Repeat("1", 201) + `"}`}
	for i := range 12 {
		entries = append(entries, fmt.Sprintf(`{"expression": "%d * * * *", "calendar": "%s"}`, i, strings.Repeat("c", 100)))
	}
	wd.dag = `{"dag": {"schedule": [` + strings.Join(entries, ",") + `]}}`
	tr := describe()["triggers"].([]any)[0].(map[string]any)
	if crons := tr["crons"].([]any); len(crons) != 10 || crons[9] != "9 * * * *" {
		t.Errorf("crons %v", crons)
	}
	if d := []rune(tr["description"].(string)); len(d) != 1000 || d[999] != '…' {
		t.Errorf("description of %d runes", len(d))
	}
	if _, ok := tr["timezone"]; ok {
		t.Errorf("zone without upcoming runs: %v", tr)
	}
}

const suspendPath = describePath + "/triggers/schedule/suspended"

// Pausing the schedule suspends the DAG in Dagu, for a user who may, and
// tells the Workflow's team who did; setting what it is changes nothing.
func TestSuspendTrigger(t *testing.T) {
	wd := newWorld(t)
	wd.entity = strings.Replace(workflowEntity, `"metadata": {`, `"metadata": {"title": "New service", `, 1)
	wd.entity = strings.Replace(wd.entity, `"workflow": "create-service"`, `"workflow": "create-service", "owner": "dev"`, 1)
	wd.dag = `{"dag": {"schedule": [{"expression": "0 2 * * *"}], "upcomingRuns": [{"time": "2026-11-17T02:00:00+09:00", "timezone": "Asia/Tokyo"}]}}`
	rec := wd.call("PUT", suspendPath, `{"suspended": true, "reason": "deploy freeze"}`)
	var tr map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &tr); err != nil || rec.Code != 200 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if tr["suspended"] != true || tr["canSuspend"] != true || tr["upcoming"] != nil || !slices.Equal(wd.suspends, []bool{true}) {
		t.Errorf("%v, Dagu asked %v", tr, wd.suspends)
	}
	if p, _ := tr["pause"].(map[string]any); p["outside"] != false || p["by"] != "user:default/alice" || p["reason"] != "deploy freeze" || p["at"] == nil || p["until"] != nil {
		t.Errorf("pause %v", tr["pause"])
	}
	if len(wd.notified) != 1 {
		t.Fatalf("notified %v", wd.notified)
	}
	n := wd.notified[0]
	if n["topic"] != topicTrigger || n["title"] != "New service paused" || n["body"] != "Paused by alice until it is resumed: deploy freeze" ||
		!reflect.DeepEqual(n["to"], []any{"group:default/dev"}) {
		t.Errorf("notified %v", n)
	}
	// Paused again, with another reason and an until: kept and told, but
	// Dagu is not asked again.
	until := time.Now().Add(48 * time.Hour).UTC().Truncate(time.Second)
	rec = wd.call("PUT", suspendPath, `{"suspended": true, "reason": "migration", "until": "`+until.Format(time.RFC3339)+`"}`)
	if rec.Code != 200 || len(wd.suspends) != 1 || len(wd.notified) != 2 || wd.notified[1]["title"] != "New service pause changed" ||
		wd.notified[1]["body"] != "Pause changed by alice until {until}: migration" ||
		wd.notified[1]["timestamps"].(map[string]any)["until"] != until.Format(time.RFC3339) {
		t.Errorf("again: %d %s, Dagu asked %v, notified %v", rec.Code, rec.Body, wd.suspends, wd.notified[1:])
	}
	if r, ok := wd.s.pauses.get("create-service"); !ok || r.Reason != "migration" || r.Until == nil || !r.Until.Equal(until) {
		t.Errorf("kept %+v %v", r, ok)
	}
	rec = wd.call("PUT", suspendPath, `{"suspended": false}`)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"suspended":false`) || strings.Contains(rec.Body.String(), `"pause"`) ||
		!strings.Contains(rec.Body.String(), `"upcoming":["2026-11-17T02:00:00+09:00"]`) ||
		len(wd.notified) != 3 || wd.notified[2]["title"] != "New service resumed" {
		t.Errorf("resume: %d %s %v", rec.Code, rec.Body, wd.notified)
	}
	if _, ok := wd.s.pauses.get("create-service"); ok {
		t.Error("a resumed pause is kept")
	}
	// Resumed again: no change, nobody told.
	if rec := wd.call("PUT", suspendPath, `{"suspended": false}`); rec.Code != 200 || len(wd.suspends) != 2 || len(wd.notified) != 3 {
		t.Errorf("resume again: %d %s, Dagu asked %v", rec.Code, rec.Body, wd.suspends)
	}
	pause := `{"suspended": true, "reason": "x"}`
	ahead := func(d time.Duration) string { return time.Now().Add(d).UTC().Format(time.RFC3339) }
	for name, c := range map[string]struct {
		path, body string
		setup      func()
		code       int
	}{
		"no permission":    {suspendPath, pause, func() { wd.deny = permTriggerManage }, 403},
		"permissions down": {suspendPath, pause, func() { wd.noPerm = true }, 503},
		"other trigger":    {describePath + "/triggers/other/suspended", pause, func() {}, 404},
		"no body":          {suspendPath, `{}`, func() {}, 400},
		"extra field":      {suspendPath, `{"suspended": true, "reason": "x", "x": 1}`, func() {}, 400},
		"no reason":        {suspendPath, `{"suspended": true}`, func() {}, 400},
		"blank reason":     {suspendPath, `{"suspended": true, "reason": "  "}`, func() {}, 400},
		"long reason":      {suspendPath, `{"suspended": true, "reason": "` + strings.Repeat("x", maxPauseReason+1) + `"}`, func() {}, 400},
		"until past":       {suspendPath, `{"suspended": true, "reason": "x", "until": "` + ahead(-time.Minute) + `"}`, func() {}, 400},
		"until far":        {suspendPath, `{"suspended": true, "reason": "x", "until": "` + ahead(91*24*time.Hour) + `"}`, func() {}, 400},
		"resume reason":    {suspendPath, `{"suspended": false, "reason": "x"}`, func() {}, 400},
		"resume until":     {suspendPath, `{"suspended": false, "until": "` + ahead(time.Hour) + `"}`, func() {}, 400},
		"no schedule":      {suspendPath, pause, func() { wd.dag = daguDAG }, 404},
		"unreadable":       {suspendPath, pause, func() { wd.entity = "" }, 404},
		"dagu refuses":     {suspendPath, pause, func() { wd.suspendAns = 500 }, 502},
		"no data dir":      {suspendPath, pause, func() { wd.s.pauses = nil }, 409},
	} {
		saved, entity, dag, pauses := len(wd.suspends), wd.entity, wd.dag, wd.s.pauses
		c.setup()
		if rec := wd.call("PUT", c.path, c.body); rec.Code != c.code {
			t.Errorf("%s: %d %s", name, rec.Code, rec.Body)
		}
		if name != "dagu refuses" && len(wd.suspends) != saved {
			t.Errorf("%s: Dagu asked", name)
		}
		if _, ok := pauses.get("create-service"); ok {
			t.Errorf("%s: a pause is kept", name)
		}
		wd.deny, wd.noPerm, wd.entity, wd.dag, wd.suspendAns, wd.s.pauses = "", false, entity, dag, 200, pauses
	}
	if len(wd.notified) != 3 {
		t.Errorf("told of a change that failed: %v", wd.notified[3:])
	}
	// Paused in Dagu, outside kigumi: shown so, who and why not known.
	wd.suspended = true
	rec = wd.call("GET", describePath, "")
	if !strings.Contains(rec.Body.String(), `"pause":{"outside":true}`) {
		t.Errorf("outside: %s", rec.Body)
	}
}

// TestStartEntityFields: the Workflow's entity fields are read as the user,
// sent as full refs, every one of them even when empty, and given to the
// run's check as context.fields and in context.entities.
func TestStartEntityFields(t *testing.T) {
	const fieldsDAG = `{"dag": {"paramDefs": [
 {"name": "NAME", "type": "string", "required": true},
 {"name": "TO", "type": "string"},
 {"name": "ENV", "type": "string", "default": "dev", "pattern": "^environment:"},
 {"name": "OWNER", "type": "string"},
 {"name": "REPLICAS", "type": "integer"}]}}`
	const fields = `"fields": {"TO": {"entity": {"kinds": ["user", "group"]}, "multiple": true},
 "ENV": {"entity": {"kinds": ["environment"]}}, "OWNER": {"entity": {"kinds": ["group"]}}}, "engine":`
	alice := `{"apiVersion": "kigumi/v1", "kind": "User", "metadata": {"name": "alice", "namespace": "default"}}`
	admins := `{"apiVersion": "kigumi/v1", "kind": "Group", "metadata": {"name": "admins", "namespace": "default"}}`
	dev := `{"apiVersion": "kigumi/v1", "kind": "Environment", "metadata": {"name": "dev", "namespace": "default"}}`
	fresh := func() *world {
		wd := newWorld(t)
		wd.dag = fieldsDAG
		wd.entity = strings.Replace(workflowEntity, `"engine":`, fields, 1)
		wd.catalog = map[string]string{"user/default/alice": alice, "group/default/admins": admins, "environment/default/dev": dev,
			"group/default/secret": "403"}
		return wd
	}
	start := func(wd *world, values string) *httptest.ResponseRecorder {
		return wd.call("POST", startPath, `{"id": "run-1", "values": `+values+`}`)
	}

	wd := fresh()
	if rec := start(wd, `{"NAME": "abc", "TO": "Alice, group:default/admins"}`); rec.Code != 201 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	var params map[string]any
	json.Unmarshal([]byte(wd.started[0]["params"].(string)), &params)
	if want := map[string]any{"NAME": "abc", "TO": "user:default/alice,group:default/admins", "ENV": "environment:default/dev", "OWNER": ""}; !reflect.DeepEqual(params, want) {
		t.Errorf("params %v", params)
	}
	ctx, _ := json.Marshal(wd.checks[len(wd.checks)-1]["context"])
	var cx struct {
		Fields   map[string]json.RawMessage
		Entities []map[string]any
	}
	json.Unmarshal(ctx, &cx)
	var to []map[string]any
	json.Unmarshal(cx.Fields["TO"], &to)
	var env map[string]any
	json.Unmarshal(cx.Fields["ENV"], &env)
	if len(cx.Fields) != 2 || len(to) != 2 || env["ref"] != "environment:default/dev" || len(cx.Entities) != 3 {
		t.Errorf("context %s", ctx)
	}

	// A value that is not an entity the field takes, or one the user may
	// not read, is refused, and Dagu is not asked.
	for values, field := range map[string]string{
		`{"NAME": "abc", "TO": "alice,bob"}`:             "TO",
		`{"NAME": "abc", "ENV": "prod"}`:                 "ENV",
		`{"NAME": "abc", "OWNER": "alice"}`:              "OWNER",
		`{"NAME": "abc", "OWNER": "user:default/alice"}`: "OWNER",
		`{"NAME": "abc", "ENV": 3}`:                      "ENV",
		`{"NAME": "abc", "OWNER": "secret"}`:             "OWNER",
	} {
		wd.started = nil
		rec := start(wd, values)
		if rec.Code != 422 || !strings.Contains(rec.Body.String(), `"`+field+`":`) || len(wd.started) != 0 {
			t.Errorf("%s: %d %s", values, rec.Code, rec.Body)
		}
	}

	// A catalog that cannot answer is not an entity that is not there.
	wd.started, wd.catalogAns = nil, 500
	if rec := start(wd, `{"NAME": "abc"}`); rec.Code != 502 || len(wd.started) != 0 {
		t.Errorf("catalog down: %d %s", rec.Code, rec.Body)
	}

	// A field the DAG does not take as text is the Workflow's mistake.
	for _, bad := range []string{`"NOPE": {"entity": {"kinds": ["user"]}}`, `"REPLICAS": {"entity": {"kinds": ["user"]}}`, `"TO": {"entity": {}}`} {
		wd := fresh()
		wd.entity = strings.Replace(workflowEntity, `"engine":`, `"fields": {`+bad+`}, "engine":`, 1)
		if rec := start(wd, `{"NAME": "abc"}`); rec.Code != 422 || !strings.Contains(rec.Body.String(), "bad_fields") || len(wd.started) != 0 {
			t.Errorf("%s: %d %s", bad, rec.Code, rec.Body)
		}
	}
}

// useChecks are the workflows.field.use checks among checks.
func useChecks(checks []map[string]any) []map[string]any {
	var out []map[string]any
	for _, c := range checks {
		if c["permission"] == "workflows.field.use" {
			out = append(out, c)
		}
	}
	return out
}

// TestStartFieldRequires: a field with requires has each value checked as the
// user, all in one call, with the entity in full as the resource and the
// Workflow, the field and the target as context; a denied value is refused
// for the field with no reason, a check that cannot be answered refuses the
// run, and Dagu is asked in neither case.
func TestStartFieldRequires(t *testing.T) {
	const fieldsDAG = `{"dag": {"paramDefs": [
 {"name": "NAME", "type": "string", "required": true},
 {"name": "ENV", "type": "string"},
 {"name": "TO", "type": "string"}]}}`
	const fields = `"fields": {"ENV": {"entity": {"kinds": ["environment"]}, "requires": "workflows.field.use"},
 "TO": {"entity": {"kinds": ["user"]}, "multiple": true, "requires": "workflows.field.use"}}, "engine":`
	fresh := func() *world {
		wd := newWorld(t)
		wd.dag = fieldsDAG
		wd.entity = strings.Replace(workflowEntity, `"engine":`, fields, 1)
		wd.catalog = map[string]string{
			"environment/default/prod":   `{"apiVersion": "kigumi/v1", "kind": "Environment", "metadata": {"name": "prod", "namespace": "default"}}`,
			"environment/default/dev":    `{"apiVersion": "kigumi/v1", "kind": "Environment", "metadata": {"name": "dev", "namespace": "default"}}`,
			"user/default/alice":         `{"apiVersion": "kigumi/v1", "kind": "User", "metadata": {"name": "alice", "namespace": "default"}}`,
			"user/default/bob":           `{"apiVersion": "kigumi/v1", "kind": "User", "metadata": {"name": "bob", "namespace": "default"}}`,
			"component/default/receipts": receiptsEntity,
		}
		wd.denyUse = []string{"environment:default/prod"}
		return wd
	}
	start := func(wd *world, values string) *httptest.ResponseRecorder {
		return wd.call("POST", startPath, `{"id": "run-1", "values": `+values+`}`)
	}

	wd := fresh()
	if rec := start(wd, `{"NAME": "abc", "ENV": "dev", "TO": "alice,bob"}`); rec.Code != 201 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if !reflect.DeepEqual(wd.useBatches, []int{3}) {
		t.Errorf("the values were asked in calls of %v, want one of 3", wd.useBatches)
	}
	use := useChecks(wd.checks)
	res := use[0]["resource"].(map[string]any)
	cx := use[0]["context"].(map[string]any)
	// Entities by ref: the permission provider reads them in full.
	if res["type"] != "catalog-entity" || res["ref"] != "environment:default/dev" || res["attributes"] != nil ||
		cx["field"] != "ENV" || !strings.HasPrefix(fmt.Sprint(cx["workflow"].(map[string]any)["ref"]), "workflow:default/") {
		t.Errorf("check %v", use[0])
	}
	if _, ok := cx["target"]; ok {
		t.Errorf("a target without one: %v", cx)
	}
	wd.started = nil
	if rec := start(wd, `{"NAME": "abc", "ENV": "prod", "TO": "alice"}`); rec.Code != 422 || !strings.Contains(rec.Body.String(), `you don't have permission to use environment:default/prod for this field`) || len(wd.started) != 0 {
		t.Errorf("denied: %d %s", rec.Code, rec.Body)
	}

	// For an entity, it is the target of the check, by ref.
	wd.denyUse, wd.checks = nil, nil
	if rec := wd.call("POST", startPath, `{"id": "run-2", "values": {"NAME": "abc", "ENV": "dev"}, "entity": "component:default/receipts"}`); rec.Code != 201 {
		t.Fatalf("with a target: %d %s", rec.Code, rec.Body)
	}
	if cx := useChecks(wd.checks)[0]["context"].(map[string]any); cx["target"].(map[string]any)["ref"] != "component:default/receipts" {
		t.Errorf("target: %v", cx)
	}

	// Permissions that cannot be asked are no permission.
	wd = fresh()
	wd.downUse = true
	if rec := start(wd, `{"NAME": "abc", "ENV": "dev"}`); rec.Code != 503 || len(wd.started) != 0 {
		t.Errorf("permissions down: %d %s", rec.Code, rec.Body)
	}

	// A field without requires asks nothing.
	wd = fresh()
	wd.entity = strings.Replace(workflowEntity, `"engine":`, `"fields": {"ENV": {"entity": {"kinds": ["environment"]}}}, "engine":`, 1)
	if rec := start(wd, `{"NAME": "abc", "ENV": "prod"}`); rec.Code != 201 || len(wd.useBatches) != 0 {
		t.Errorf("no requires: %d %s %v", rec.Code, rec.Body, wd.useBatches)
	}
}

// TestStartEntityFieldSelectors: a field's whole entity selector holds,
// as the catalog applies it for the user who starts the run: a tier the
// entity's JSON does not say, and me, which the plugin never works out.
func TestStartEntityFieldSelectors(t *testing.T) {
	const fieldsDAG = `{"dag": {"paramDefs": [
 {"name": "NAME", "type": "string", "required": true},
 {"name": "ENV", "type": "string"},
 {"name": "TEAM", "type": "string"}]}}`
	const fields = `"fields": {"ENV": {"entity": {"kinds": ["environment"], "tiers": ["production"]}},
 "TEAM": {"entity": {"kinds": ["group"], "relations": [{"type": "hasMember", "targets": ["me"]}]}}}, "engine":`
	wd := newWorld(t)
	wd.dag = fieldsDAG
	wd.entity = strings.Replace(workflowEntity, `"engine":`, fields, 1)
	wd.catalog = map[string]string{
		"environment/default/prod": `{"apiVersion": "kigumi/v1", "kind": "Environment", "metadata": {"name": "prod"}, "spec": {"tier": "production"}}`,
		"environment/default/dev":  `{"apiVersion": "kigumi/v1", "kind": "Environment", "metadata": {"name": "dev"}, "spec": {"tier": "development"}}`,
		"group/default/admins": `{"apiVersion": "kigumi/v1", "kind": "Group", "metadata": {"name": "admins"},
			"relations": [{"type": "hasMember", "targetRef": "user:default/alice"}]}`,
		"group/default/ops": `{"apiVersion": "kigumi/v1", "kind": "Group", "metadata": {"name": "ops"},
			"relations": [{"type": "hasMember", "targetRef": "user:default/bob"}]}`,
	}
	start := func(values string) *httptest.ResponseRecorder {
		return wd.call("POST", startPath, `{"id": "run-1", "values": `+values+`}`)
	}
	if rec := start(`{"NAME": "abc", "ENV": "prod", "TEAM": "admins"}`); rec.Code != 201 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	for values, field := range map[string]string{
		`{"NAME": "abc", "ENV": "dev"}`:     "ENV",
		`{"NAME": "abc", "TEAM": "ops"}`:    "TEAM",
		`{"NAME": "abc", "TEAM": "nobody"}`: "TEAM",
	} {
		wd.started = nil
		rec := start(values)
		if rec.Code != 422 || !strings.Contains(rec.Body.String(), `"`+field+`":`) || len(wd.started) != 0 {
			t.Errorf("%s: %d %s", values, rec.Code, rec.Body)
		}
	}
}

// TestStartDependentFields: a field whose where takes the value of another
// takes only what the filled selector selects, one that waits is refused
// with the field it waits on, and the same holds for the target.
func TestStartDependentFields(t *testing.T) {
	const dag = `{"dag": {"paramDefs": [
 {"name": "NAME", "type": "string", "required": true},
 {"name": "TEAM", "type": "string"},
 {"name": "SERVICE", "type": "string"}]}}`
	const fields = `"fields": {"TEAM": {"entity": {"kinds": ["group"]}},
 "SERVICE": {"entity": {"kinds": ["component"]}, "where": {"owners": ["{values.TEAM}"], "names": ["{name}-*"]}}}, "engine":`
	wd := newWorld(t)
	wd.dag = dag
	wd.entity = strings.Replace(workflowEntity, `"engine":`, fields, 1)
	svc := func(name, owner string) string {
		return `{"apiVersion": "kigumi/v1", "kind": "Component", "metadata": {"name": "` + name + `"},
			"relations": [{"type": "ownedBy", "targetRef": "` + owner + `"}]}`
	}
	wd.catalog = map[string]string{
		"group/default/dev":     `{"apiVersion": "kigumi/v1", "kind": "Group", "metadata": {"name": "dev"}}`,
		"group/default/ops":     `{"apiVersion": "kigumi/v1", "kind": "Group", "metadata": {"name": "ops"}}`,
		"component/default/a-1": svc("a-1", "group:default/dev"),
		"component/default/a-2": svc("a-2", "group:default/ops"),
		"component/default/b-1": svc("b-1", "group:default/dev"),
	}
	start := func(values, entity string) *httptest.ResponseRecorder {
		wd.started = nil
		return wd.call("POST", startPath, `{"id": "run-1", "values": `+values+`, "entity": "`+entity+`"}`)
	}
	const target = "component:default/a"
	wd.catalog["component/default/a"] = `{"apiVersion": "kigumi/v1", "kind": "Component", "metadata": {"name": "a"}}`
	if rec := start(`{"NAME": "x", "TEAM": "dev", "SERVICE": "a-1"}`, target); rec.Code != 201 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	for _, c := range []struct{ values, entity, field, why string }{
		{`{"NAME": "x", "TEAM": "dev", "SERVICE": "a-2"}`, target, "SERVICE", "not one this field takes"}, // ops owns it
		{`{"NAME": "x", "TEAM": "dev", "SERVICE": "b-1"}`, target, "SERVICE", "not one this field takes"}, // another name
		{`{"NAME": "x", "SERVICE": "a-1"}`, target, "SERVICE", "depends on TEAM, which is empty"},
		{`{"NAME": "x", "TEAM": "dev", "SERVICE": "a-1"}`, "", "SERVICE", "needs"}, // no target for {name}
	} {
		rec := start(c.values, c.entity)
		if rec.Code != 422 || !strings.Contains(rec.Body.String(), `"`+c.field+`":`) || !strings.Contains(rec.Body.String(), c.why) || len(wd.started) != 0 {
			t.Errorf("%s: %d %s", c.values, rec.Code, rec.Body)
		}
	}
	// Left empty, a field that waits is no problem.
	if rec := start(`{"NAME": "x"}`, target); rec.Code != 201 {
		t.Errorf("empty: %d %s", rec.Code, rec.Body)
	}
}

// TestRunContextByRef: the permission check names the run's entities by
// ref, never by what the user may see: the closed catalog keeps from them
// the refs to entities they may not read, such as a production service's
// Environment, and the permission provider reads them in full, so a freeze
// still stops them. What they can read, such as the run's params, gets only
// their view.
func TestRunContextByRef(t *testing.T) {
	wd := newWorld(t)
	wd.entity = strings.Replace(workflowEntity, `"engine":`, `"prefill": {"NAME": "{spec.nick}"}, "engine":`, 1)
	fullReceipts := strings.Replace(receiptsEntity, `"spec": {`, `"spec": {"environment": "environment:ops/prod", "nick": "zed", `, 1)
	fullWorkflow := strings.Replace(wd.entity, `"engine":`, `"owner": "group:default/hidden", "engine":`, 1)
	wd.full = map[string]string{"component/default/receipts": fullReceipts, "workflow/default/new-service": fullWorkflow}
	rec := wd.call("POST", startPath, `{"id": "run-1", "values": {"NAME": "abc"}, "entity": "component:default/receipts"}`)
	if rec.Code != 201 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	var params map[string]any
	json.Unmarshal([]byte(wd.started[0]["params"].(string)), &params)
	if params["NAME"] != "abc" {
		t.Errorf("the prefill read what the user may not: %v", params)
	}
	full := map[string]any{"ref": "component:default/receipts"}
	for i, c := range wd.checks {
		if c["resource"].(map[string]any)["attributes"] != nil {
			t.Errorf("check %d: attributes %v", i, c["resource"])
		}
	}
	cx := wd.checks[len(wd.checks)-1]["context"].(map[string]any)
	if !reflect.DeepEqual(cx["target"], full) || !reflect.DeepEqual(cx["entities"], []any{full}) {
		t.Errorf("context %v", cx)
	}
	// The plugin needs no read in full of them, nor of what they refer to.
	if n := wd.fullReads.Load(); n != 0 {
		t.Errorf("%d entities read in full", n)
	}
}

// TestStartLabelsReadEntities: a label may read a field of the entity an
// entity field holds, as the user starting the run sees it, never in full;
// with the field empty the label is left out.
func TestStartLabelsReadEntities(t *testing.T) {
	const dag = `{"dag": {"paramDefs": [
 {"name": "NAME", "type": "string", "required": true},
 {"name": "SERVICE", "type": "string"}]}}`
	const spec = `"labels": {"system": "{entities.SERVICE.spec.system|slug}"},
 "fields": {"SERVICE": {"entity": {"kinds": ["component"]}}}, "engine":`
	wd := newWorld(t)
	wd.dag = dag
	wd.entity = strings.Replace(workflowEntity, `"engine":`, spec, 1)
	wd.catalog = map[string]string{
		"component/default/pay": `{"apiVersion": "kigumi/v1", "kind": "Component", "metadata": {"name": "pay"}, "spec": {"system": "Payments Core"}}`,
	}
	wd.full = map[string]string{
		"component/default/pay": `{"apiVersion": "kigumi/v1", "kind": "Component", "metadata": {"name": "pay"}, "spec": {"system": "hidden"}}`,
	}
	for values, want := range map[string]string{
		`{"NAME": "x", "SERVICE": "pay"}`: `["service=new-service","system=payments-core","started-by=default/alice","kigumi-workflow=default/new-service"]`,
		`{"NAME": "x"}`:                   `["service=new-service","started-by=default/alice","kigumi-workflow=default/new-service"]`,
	} {
		wd.started = nil
		if rec := wd.call("POST", startPath, `{"id": "run-1", "values": `+values+`}`); rec.Code != 201 {
			t.Fatalf("%s: %d %s", values, rec.Code, rec.Body)
		}
		if got, _ := json.Marshal(wd.started[0]["labels"]); string(got) != want {
			t.Errorf("%s: %s", values, got)
		}
	}
}

// DaguReachable says how the latest call to Dagu went; Dagu away leaves
// the plugin ready, saying so.
func TestDaguReachable(t *testing.T) {
	wd := newWorld(t)
	cond := func() health.Condition {
		t.Helper()
		var a health.Answer
		rec := wd.call("GET", "/_kigumi/health", "")
		json.Unmarshal(rec.Body.Bytes(), &a)
		if rec.Code != 200 {
			t.Errorf("health %d %s", rec.Code, rec.Body)
		}
		for _, c := range a.Conditions {
			if c.Type == "DaguReachable" {
				return c
			}
		}
		t.Fatalf("no DaguReachable: %+v", a)
		return health.Condition{}
	}
	ctx := context.Background()
	ask := func() { wd.s.describe(ctx, &call{cfg: wd.s.cfg.Load(), dag: "create-service"}) }
	ask()
	if c := cond(); c.Status != health.True || c.Reason != "Answered" {
		t.Errorf("answered: %+v", c)
	}
	for code, reason := range map[int]string{401: "Refused", 403: "Refused", 502: "Failing"} {
		wd.hook = func(w http.ResponseWriter, r *http.Request) bool { w.WriteHeader(code); return true }
		ask()
		if c := cond(); c.Status != health.False || c.Reason != reason {
			t.Errorf("HTTP %d: %+v", code, c)
		}
	}
	// Not found is Dagu answering.
	wd.hook = func(w http.ResponseWriter, r *http.Request) bool { w.WriteHeader(404); return true }
	ask()
	if c := cond(); c.Status != health.True {
		t.Errorf("404: %+v", c)
	}
	wd.s.observeDagu(ctx, 0, errors.New("dial tcp: connection refused"))
	if c := cond(); c.Status != health.False || c.Reason != "Unreachable" || !strings.Contains(c.Message, "connection refused") {
		t.Errorf("unreachable: %+v", c)
	}
	// A caller that gave up tells nothing about Dagu.
	gone, cancel := context.WithCancel(ctx)
	cancel()
	wd.s.observeDagu(gone, 0, context.Canceled)
	if c := cond(); c.Reason != "Unreachable" {
		t.Errorf("cancelled call changed it: %+v", c)
	}
}

// TestDaguReachableKicks: Dagu going away or coming back, as any call
// sees it, has the Workflows' status reported at once; a call that finds
// it as it was does not.
func TestDaguReachableKicks(t *testing.T) {
	wd := newWorld(t)
	ctx := context.Background()
	kicked := func() bool {
		select {
		case <-wd.s.statusKick:
			return true
		default:
			return false
		}
	}
	for _, step := range []struct {
		name string
		code int
		err  error
		kick bool
	}{
		{"answered, as assumed", 200, nil, false},
		{"gone", 0, errors.New("dial tcp: connection refused"), true},
		{"still gone", 0, errors.New("timeout"), false},
		{"failing, still down", 502, nil, false},
		{"back", 404, nil, true},
		{"refused", 401, nil, true},
		{"back again", 200, nil, true},
	} {
		wd.s.observeDagu(ctx, step.code, step.err)
		if got := kicked(); got != step.kick {
			t.Errorf("%s: kicked %v, want %v", step.name, got, step.kick)
		}
	}
	gone, cancel := context.WithCancel(ctx)
	cancel()
	wd.s.observeDagu(gone, 0, context.Canceled)
	if kicked() || wd.s.daguDown.Load() {
		t.Error("a caller that gave up changed what is known of Dagu")
	}
}

// TestStartPickerFields: a picker field's values are checked with its picker
// as the user starting the run, the parameters filled from the entity the
// run is for, and the run is refused for a value the picker would not give
// and when it cannot answer.
func TestStartPickerFields(t *testing.T) {
	const pickerDAG = `{"dag": {"paramDefs": [
 {"name": "NAME", "type": "string", "required": true},
 {"name": "REGION", "type": "string"},
 {"name": "ZONE", "type": "string", "default": "eu-west-1"},
 {"name": "REPLICAS", "type": "integer"}]}}`
	const fields = `"fields": {"REGION": {"picker": {"source": "regions/regions", "params": {"cloud": "aws"}, "depends": ["NAME"]}, "multiple": true},
 "ZONE": {"picker": {"name": "region"}}}, "engine":`
	fresh := func() *world {
		wd := newWorld(t)
		wd.dag = pickerDAG
		wd.entity = strings.Replace(workflowEntity, `"engine":`, fields, 1)
		wd.regions = map[string]string{"eu-west-1": "", "us-east-1": "", "cn-north-1": "Not offered here"}
		return wd
	}
	start := func(wd *world, values string) *httptest.ResponseRecorder {
		return wd.call("POST", startPath, `{"id": "run-1", "values": `+values+`}`)
	}

	wd := fresh()
	if rec := start(wd, `{"NAME": "abc", "REGION": " us-east-1 , eu-west-1,us-east-1"}`); rec.Code != 201 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	var params map[string]any
	json.Unmarshal([]byte(wd.started[0]["params"].(string)), &params)
	if params["REGION"] != "us-east-1,eu-west-1" || params["ZONE"] != "eu-west-1" {
		t.Errorf("params %v", params)
	}
	if len(wd.lookups) != 2 {
		t.Fatalf("lookups %d", len(wd.lookups))
	}
	if q := wd.lookups[0].URL.Query(); q.Get("cloud") != "aws" || q.Get("values") != "NAME=abc" || len(q["value"]) != 2 {
		t.Errorf("REGION asked %v", q)
	}
	if q := wd.lookups[1].URL.Query(); q.Get("cloud") != "gcp" || q.Get("value") != "eu-west-1" {
		t.Errorf("ZONE, the named picker, asked %v", q)
	}

	// A value the picker does not give, or would not offer here, is refused,
	// and Dagu is not asked.
	for values, field := range map[string]string{
		`{"NAME": "abc", "REGION": "mars-1"}`:           "REGION",
		`{"NAME": "abc", "REGION": "eu-west-1,mars-1"}`: "REGION",
		`{"NAME": "abc", "REGION": "cn-north-1"}`:       "REGION",
		`{"NAME": "abc", "ZONE": "mars-1"}`:             "ZONE",
		`{"NAME": "abc", "REGION": 3}`:                  "REGION",
	} {
		wd.started = nil
		rec := start(wd, values)
		if rec.Code != 422 || !strings.Contains(rec.Body.String(), `"`+field+`":`) || len(wd.started) != 0 {
			t.Errorf("%s: %d %s", values, rec.Code, rec.Body)
		}
	}
	// A value with a space cannot be read back from Dagu to check a retry.
	wd.regions["eu west"] = ""
	wd.started = nil
	if rec := start(wd, `{"NAME": "abc", "REGION": "eu west"}`); rec.Code != 422 || !strings.Contains(rec.Body.String(), "spaces") || len(wd.started) != 0 {
		t.Errorf("space: %d %s", rec.Code, rec.Body)
	}

	// A picker that cannot answer, or cannot name values, refuses the run.
	for _, ans := range []int{503, 404} {
		wd.started, wd.pickerAns = nil, ans
		if rec := start(wd, `{"NAME": "abc", "REGION": "eu-west-1"}`); rec.Code != 502 || len(wd.started) != 0 {
			t.Errorf("picker %d: %d %s", ans, rec.Code, rec.Body)
		}
	}

	// A field the DAG does not take as text, or a depends it has no param
	// for, is the Workflow's mistake.
	for _, bad := range []string{
		`"NOPE": {"picker": {"name": "region"}}`,
		`"REPLICAS": {"picker": {"name": "region"}}`,
		`"REGION": {"picker": {"name": "region", "depends": ["GONE"]}}`,
		`"REGION": {"picker": {"name": "region", "params": {"a": "b"}}}`,
	} {
		wd := fresh()
		wd.entity = strings.Replace(workflowEntity, `"engine":`, `"fields": {`+bad+`}, "engine":`, 1)
		if rec := start(wd, `{"NAME": "abc"}`); rec.Code != 422 || !strings.Contains(rec.Body.String(), "bad_fields") || len(wd.started) != 0 {
			t.Errorf("%s: %d %s", bad, rec.Code, rec.Body)
		}
	}
}
