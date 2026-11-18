package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/entitymatch"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/entitytemplate"
)

const testToken = "tok"

func call(s *server, method, path, body string, hdr ...string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+testToken)
	for i := 0; i+1 < len(hdr); i += 2 {
		req.Header.Set(hdr[i], hdr[i+1])
	}
	rec := httptest.NewRecorder()
	contracts.Handler(s).ServeHTTP(rec, req)
	return rec
}

const goodConfig = `{"url": "http://dagu:8090/", "labels": {"service": "{name}", "env": "{labels.env}"}}`

func TestTokenRequired(t *testing.T) {
	s := newServer(testToken)
	for _, path := range []string{"/catalog-dagu/assets/runs.js", "/_kigumi/cap/catalog-entity-ui.v1/extensions", "/api/catalog-dagu/runs"} {
		for _, tok := range []string{"", "Bearer wrong"} {
			req := httptest.NewRequest("GET", path, nil)
			if tok != "" {
				req.Header.Set("Authorization", tok)
			}
			rec := httptest.NewRecorder()
			contracts.Handler(s).ServeHTTP(rec, req)
			if rec.Code != 401 {
				t.Errorf("%s token %q: %d", path, tok, rec.Code)
			}
		}
	}
}

func TestManifestConfigHealth(t *testing.T) {
	s := newServer(testToken)
	var m struct {
		Name, Mount                string
		Provides, Requires, Public []string
	}
	if err := json.Unmarshal(call(s, "GET", "/_kigumi/manifest", "").Body.Bytes(), &m); err != nil {
		t.Fatal(err)
	}
	if m.Name != "catalog-dagu" || m.Mount != "/catalog-dagu" || len(m.Provides) != 1 || m.Provides[0] != "catalog-entity-ui.v1" ||
		len(m.Requires) != 1 || m.Requires[0] != "catalog.v1" || len(m.Public) != 1 || m.Public[0] != "/assets/" {
		t.Errorf("manifest = %+v", m)
	}
	if rec := call(s, "GET", "/_kigumi/health", ""); rec.Code != 503 {
		t.Errorf("health before config: %d", rec.Code)
	}
	for bad, want := range map[string]string{
		`{"url": "http://x", "labels": {"a": "b"}, "kindLabels": {"workflow": {}}}`:            "kindLabels.workflow",
		`{"url": "http://x", "labels": {"a": "b"}, "kindLabels": {"Workflow": {"a": "b"}}}`:    "lowercase kind",
		`{"url": "http://x", "labels": {"a": "b"}, "kindLabels": {"workflow": {"a": "{no}"}}}`: "kindLabels.workflow.a",
		"":                            "JSON object",
		"[]":                          "JSON object",
		`{"x":1}`:                     "unknown field",
		"{} {}":                       "trailing data",
		`{"labels": {"a": "{name}"}}`: "url",
		`{"url": "ftp://x", "labels": {"a": "{name}"}}`:                 "url",
		`{"url": "http://x?y", "labels": {"a": "{name}"}}`:              "url",
		`{"url": "http://x", "externalUrl": "x", "labels": {"a": "b"}}`: "externalUrl",
		`{"url": "http://x"}`: "at least one label",
		`{"url": "http://x", "labels": {"Bad Key": "{name}"}}`:              "not a Dagu label key",
		`{"url": "http://x", "labels": {"a": "{nope}"}}`:                    "unknown field {nope}",
		`{"url": "http://x", "labels": {"a": "{name"}}`:                     "without '}'",
		`{"url": "http://x", "labels": {"a": "name}"}}`:                     "without '{'",
		`{"url": "http://x", "labels": {"a": ""}}`:                          "empty",
		`{"url": "http://x", "labels": {"a": "b"}, "refresh": "soon"}`:      "refresh: want",
		`{"url": "http://x", "labels": {"a": "b"}, "refresh": "500ms"}`:     "refresh: want",
		`{"url": "http://x", "labels": {"a": "b"}, "runningRefresh": "2h"}`: "runningRefresh: want",
	} {
		if rec := call(s, "PUT", "/_kigumi/config", bad); rec.Code != 400 || !strings.Contains(rec.Body.String(), want) {
			t.Errorf("config %q: %d %s", bad, rec.Code, rec.Body)
		}
	}
	if rec := call(s, "PUT", "/_kigumi/config", goodConfig); rec.Code != 204 {
		t.Fatalf("config: %d %s", rec.Code, rec.Body)
	}
	if rec := call(s, "GET", "/_kigumi/health", ""); rec.Code != 200 {
		t.Errorf("health: %d", rec.Code)
	}
	c := s.state.Load().cfg
	if c.refresh != (refresh{Idle: 15, Running: 5}) {
		t.Errorf("default refresh = %+v", c.refresh)
	}
	call(s, "PUT", "/_kigumi/config", `{"url": "http://x", "labels": {"a": "b"}, "refresh": "5m", "runningRefresh": "0s"}`)
	if r := s.state.Load().cfg.refresh; r != (refresh{Idle: 300, Running: 0}) {
		t.Errorf("refresh = %+v", r)
	}
	call(s, "PUT", "/_kigumi/config", goodConfig)
	c = s.state.Load().cfg
	if c.URL != "http://dagu:8090" || c.ExternalURL != "http://dagu:8090" || len(c.labels) != 2 || c.labels[0].key != "env" {
		t.Errorf("config = %+v", c)
	}
}

func TestExtensions(t *testing.T) {
	s := newServer(testToken)
	if rec := call(s, "GET", "/_kigumi/cap/catalog-entity-ui.v1/extensions", ""); rec.Code != 200 || !strings.Contains(rec.Body.String(), `"items":[]`) {
		t.Errorf("before config: %d %s", rec.Code, rec.Body)
	}
	call(s, "PUT", "/_kigumi/config", goodConfig)
	rec := call(s, "GET", "/_kigumi/cap/catalog-entity-ui.v1/extensions", "")
	var out struct {
		Items []struct {
			ID, Placement, Module, Element string
			Kit                            bool
			Match                          entitymatch.Match
		}
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if len(out.Items) != 2 || out.Items[0].ID != "runs" || out.Items[0].Placement != "card" || out.Items[1].Element != "catalog-dagu-workflows" ||
		!out.Items[1].Kit || len(out.Items[0].Match.Kinds) != 1 || out.Items[0].Match.Kinds[0] != "component" {
		t.Errorf("extensions = %+v", out)
	}
	tag := rec.Header().Get("ETag")
	if rec := call(s, "GET", "/_kigumi/cap/catalog-entity-ui.v1/extensions", "", "If-None-Match", tag); rec.Code != 304 {
		t.Errorf("If-None-Match: %d", rec.Code)
	}
	call(s, "PUT", "/_kigumi/config", `{"url": "http://x", "labels": {"a": "{name}"}, "match": {"kinds": ["resource"]}}`)
	rec = call(s, "GET", "/_kigumi/cap/catalog-entity-ui.v1/extensions", "", "If-None-Match", tag)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"kinds":["resource"]`) {
		t.Errorf("after a new match: %d %s", rec.Code, rec.Body)
	}

	// A match with not goes only to a catalog that applies it, under
	// another ETag.
	call(s, "PUT", "/_kigumi/config", `{"url": "http://x", "labels": {"a": "{name}"}, "match": {"kinds": ["component"], "not": [{"types": ["library"]}]}}`)
	with := call(s, "GET", "/_kigumi/cap/catalog-entity-ui.v1/extensions", "", "Kigumi-Match", "not")
	if !strings.Contains(with.Body.String(), `"not":[{"types":["library"]}]`) || with.Header().Get("Vary") != "Kigumi-Match" {
		t.Errorf("with not: %s", with.Body)
	}
	without := call(s, "GET", "/_kigumi/cap/catalog-entity-ui.v1/extensions", "")
	if !strings.Contains(without.Body.String(), `"items":[]`) || without.Header().Get("ETag") == with.Header().Get("ETag") {
		t.Errorf("without not: %s", without.Body)
	}
	if rec := call(s, "PUT", "/_kigumi/config", `{"url": "http://x", "labels": {"a": "{name}"}, "match": {"not": [{}]}}`); rec.Code != 400 || !strings.Contains(rec.Body.String(), "match.not[0]") {
		t.Errorf("an empty not entry: %d %s", rec.Code, rec.Body)
	}
}

func TestAssets(t *testing.T) {
	s := newServer(testToken)
	rec := call(s, "GET", "/catalog-dagu/assets/runs.js", "")
	if rec.Code != 200 || !strings.Contains(rec.Header().Get("Content-Type"), "javascript") ||
		!strings.Contains(rec.Body.String(), `"catalog-dagu-workflows"`) {
		t.Errorf("runs.js: %d %s", rec.Code, rec.Header())
	}
	if rec := call(s, "GET", "/catalog-dagu/assets/nope.js", ""); rec.Code != 404 {
		t.Errorf("missing asset: %d", rec.Code)
	}
}

// lastReschedule is the body of the last reschedule the fake Dagu got.
var lastReschedule string

// extraRunLabels are more labels the fake Dagu's runs have, and
// extraEntities more entities the fake catalog has, by path after
// /_kigumi/cap/catalog.v1/entities/.
var (
	extraRunLabels []string
	extraEntities  map[string]string
	// fullEntities are what the plugin reads in full instead, by the same
	// path.
	fullEntities map[string]string
)

// checksSeen is every permission check the fake core got, as sent.
var checksSeen []map[string]any

// fakes starts a catalog that knows two entities and a Dagu that answers
// the runs it is asked for, recording the request.
func fakes(t *testing.T) (s *server, dagu *[]*http.Request) {
	t.Helper()
	catalog := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+testToken ||
			r.Header.Get("X-Kigumi-Identity") == "" && !strings.HasPrefix(r.URL.Path, "/_kigumi/cap/catalog.v1/entities/") {
			http.Error(w, "no", 401)
			return
		}
		// The plugin's own read, in full: what the closed catalog keeps from
		// the user.
		if full, ok := fullEntities[strings.TrimPrefix(r.URL.Path, "/_kigumi/cap/catalog.v1/entities/")]; ok && r.Header.Get("X-Kigumi-Identity") == "" {
			w.Write([]byte(full))
			return
		}
		switch r.URL.Path {
		case "/_kigumi/cap/permission.v1/authorize":
			// Identity "nobody" is denied, "nologs" may do all but read
			// logs, "noperm" finds no provider, "down" a provider that
			// cannot answer, "frozen" may not act on a run labelled
			// env=prod; anyone else may.
			raw, _ := io.ReadAll(r.Body)
			var all struct{ Checks []map[string]any }
			json.Unmarshal(raw, &all)
			checksSeen = append(checksSeen, all.Checks...)
			var body struct {
				Checks []struct {
					Permission string
					Resource   struct {
						Type, Ref  string
						Attributes struct{ Metadata struct{ Name string } }
					}
				}
			}
			json.Unmarshal(raw, &body)
			for _, c := range body.Checks {
				if !strings.HasPrefix(c.Permission, "workflow.run.") && c.Permission != permLogRead || c.Resource.Type != "catalog-entity" ||
					!strings.HasSuffix(c.Resource.Ref, "/"+c.Resource.Attributes.Metadata.Name) {
					http.Error(w, "bad checks", 400)
					return
				}
			}
			answer := func(allow bool) {
				res := make([]map[string]bool, len(body.Checks))
				for i, c := range body.Checks {
					ctx, _ := all.Checks[i]["context"].(map[string]any)
					labels, _ := ctx["labels"].(map[string]any)
					frozen := r.Header.Get("X-Kigumi-Identity") == "frozen" && labels["env"] == "prod"
					res[i] = map[string]bool{"allow": allow && !frozen && (c.Permission != permLogRead || r.Header.Get("X-Kigumi-Identity") != "nologs")}
				}
				json.NewEncoder(w).Encode(map[string]any{"results": res})
			}
			switch r.Header.Get("X-Kigumi-Identity") {
			case "nobody":
				answer(false)
			case "noperm":
				w.WriteHeader(404)
				w.Write([]byte(`{"error":{"code":"capability_not_found","message":"no provider"}}`))
			case "down":
				w.WriteHeader(503)
			default:
				answer(true)
			}
		case "/_kigumi/cap/catalog.v1/entities/component/default/receipts":
			w.Write([]byte(`{"kind": "Component", "metadata": {"name": "receipts", "namespace": "default", "labels": {"env": "Prod"}}, "spec": {"owner": "team-a"}}`))
		case "/_kigumi/cap/catalog.v1/entities/workflow/default/deploy":
			w.Write([]byte(`{"kind": "Workflow", "metadata": {"name": "deploy", "namespace": "default", "labels": {"env": "prod"}}, "spec": {"owner": "team-a"}}`))
		case "/_kigumi/cap/catalog.v1/entities/component/default/bare":
			w.Write([]byte(`{"kind": "Component", "metadata": {"name": "bare"}}`))
		case "/_kigumi/cap/catalog.v1/entities/component/default/odd":
			w.Write([]byte(`{"kind": "Component", "metadata": {"name": "odd", "labels": {"env": "prod,team=x"}}}`))
		default:
			if e, ok := extraEntities[strings.TrimPrefix(r.URL.Path, "/_kigumi/cap/catalog.v1/entities/")]; ok {
				if e == "403" {
					w.WriteHeader(http.StatusForbidden)
				} else {
					w.Write([]byte(e))
				}
				return
			}
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(catalog.Close)
	var seen []*http.Request
	d := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, r)
		if r.Method == "GET" && strings.HasPrefix(r.URL.Path, "/api/v1/dag-runs/") && r.Header.Get("Authorization") == "Bearer dagu-key" {
			// A run read, with the read key.
			if body, ok := runReads[strings.TrimPrefix(r.URL.Path, "/api/v1/dag-runs/")]; ok {
				w.Write([]byte(body))
			} else {
				http.NotFound(w, r)
			}
			return
		}
		if r.URL.Path != "/api/v1/dag-runs" {
			// A run action, with the actions key. Retrying r1 is refused
			// as Dagu refuses a retry of a running run.
			switch {
			case r.Header.Get("Authorization") != "Bearer dagu-ops":
				http.Error(w, `{"code":"unauthorized"}`, 401)
			case strings.HasSuffix(r.URL.Path, "/retry"):
				if b, _ := io.ReadAll(r.Body); string(b) != `{"dagRunId":"r1"}` && string(b) != `{"dagRunId":"f1"}` {
					http.Error(w, `{"message":"bad retry body"}`, 500)
					return
				}
				w.WriteHeader(409)
				w.Write([]byte(`{"code":"conflict","message":"the run is still running"}`))
			case strings.HasSuffix(r.URL.Path, "/reschedule"):
				b, _ := io.ReadAll(r.Body)
				lastReschedule = string(b)
				w.Write([]byte(`{}`))
			case r.Method == "DELETE":
				w.WriteHeader(204)
			default:
				w.Write([]byte(`{}`))
			}
			return
		}
		if r.Header.Get("Authorization") != "Bearer dagu-key" {
			http.Error(w, `{"code":"unauthorized"}`, 401)
			return
		}
		id := "r1"
		if r.URL.Query().Get("dagRunId") == "f1" {
			id = "f1" // a run of TestActionFields
		}
		labels, _ := json.Marshal(append([]string{"env=prod", "service=receipts", "team=team-team-a", "started-by=default/alice"}, extraRunLabels...))
		w.Write([]byte(`{"dagRuns": [{"name": "deploy receipts", "dagRunId": "` + id + `", "status": 4, "statusLabel": "succeeded",
			"startedAt": "2026-11-06T20:37:56+09:00", "finishedAt": "2026-11-06T20:37:57+09:00", "triggerType": "manual",
			"labels": ` + string(labels) + `}], "nextCursor": "abc="}`))
	}))
	t.Cleanup(d.Close)
	tokenFile := filepath.Join(t.TempDir(), "token")
	os.WriteFile(tokenFile, []byte("dagu-key\n"), 0o600)
	s = newServer(testToken)
	s.core = catalog.URL
	s.authz.Core = catalog.URL
	cfg := `{"url": "` + d.URL + `", "externalUrl": "https://dagu.example.com/", "tokenFile": "` + tokenFile + `",
		"labels": {"service": "{name}", "env": "{labels.env}", "team": "team-{spec.owner}"}}`
	if rec := call(s, "PUT", "/_kigumi/config", cfg); rec.Code != 204 {
		t.Fatalf("config: %s", rec.Body)
	}
	return s, &seen
}

func TestRuns(t *testing.T) {
	s, seen := fakes(t)
	rec := call(s, "GET", "/api/catalog-dagu/runs?ref=component:default/receipts&limit=5&cursor=xyz%3D", "", "X-Kigumi-Identity", "id")
	if rec.Code != 200 {
		t.Fatalf("runs: %d %s", rec.Code, rec.Body)
	}
	var ans runsAnswer
	json.Unmarshal(rec.Body.Bytes(), &ans)
	if ans.Selector != "env=prod,service=receipts,team=team-team-a" || ans.Next != "abc=" || len(ans.Runs) != 1 ||
		ans.Refresh != (refresh{Idle: 15, Running: 5}) || ans.Runs[0].Status != "succeeded" || ans.Runs[0].URL != "https://dagu.example.com/dag-runs/deploy%20receipts/r1" {
		t.Errorf("answer = %+v", ans)
	}
	q := (*seen)[0].URL.Query()
	if (*seen)[0].URL.Path != "/api/v1/dag-runs" || q.Get("labels") != ans.Selector || q.Get("limit") != "5" || q.Get("cursor") != "xyz=" {
		t.Errorf("Dagu asked %s", (*seen)[0].URL)
	}
}

// An entity without the fields gets no runs, and Dagu is not asked: an
// empty filter would list every run.
func TestRunsNoLabels(t *testing.T) {
	s, seen := fakes(t)
	rec := call(s, "GET", "/api/catalog-dagu/runs?ref=component:default/bare", "", "X-Kigumi-Identity", "id")
	// bare has a name, so service is set; the others are left out.
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"selector":"service=bare"`) {
		t.Errorf("bare: %d %s", rec.Code, rec.Body)
	}
	s.applyConfig([]byte(`{"url": "http://127.0.0.1:1", "labels": {"env": "{labels.env}"}}`))
	*seen = nil
	rec = call(s, "GET", "/api/catalog-dagu/runs?ref=component:default/bare", "", "X-Kigumi-Identity", "id")
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"selector":"","runs":[]`) || len(*seen) != 0 {
		t.Errorf("no labels: %d %s, Dagu asked %d times", rec.Code, rec.Body, len(*seen))
	}
}

// A value that would change Dagu's filter (a comma, a glob) is refused.
func TestRunsBadValue(t *testing.T) {
	s, seen := fakes(t)
	rec := call(s, "GET", "/api/catalog-dagu/runs?ref=component:default/odd", "", "X-Kigumi-Identity", "id")
	if rec.Code != 422 || !strings.Contains(rec.Body.String(), "not a Dagu label value") || len(*seen) != 0 {
		t.Errorf("odd: %d %s", rec.Code, rec.Body)
	}
}

func TestRunsErrors(t *testing.T) {
	s, _ := fakes(t)
	for path, want := range map[string]int{
		"/api/catalog-dagu/runs?ref=nope":                                    400,
		"/api/catalog-dagu/runs?ref=component:default/receipts&limit=0":      400,
		"/api/catalog-dagu/runs?ref=component:default/receipts&limit=51":     400,
		"/api/catalog-dagu/runs?ref=component:default/receipts&cursor=a%26b": 400,
		"/api/catalog-dagu/runs?ref=component:default/missing":               404,
	} {
		if rec := call(s, "GET", path, "", "X-Kigumi-Identity", "id"); rec.Code != want {
			t.Errorf("%s: %d, want %d", path, rec.Code, want)
		}
	}
	if rec := call(s, "GET", "/api/catalog-dagu/runs?ref=component:default/receipts", ""); rec.Code != 401 {
		t.Errorf("no identity: %d", rec.Code)
	}
	if rec := call(s, "POST", "/api/catalog-dagu/runs?ref=component:default/receipts", "", "X-Kigumi-Identity", "id"); rec.Code != 405 {
		t.Errorf("POST: %d", rec.Code)
	}
	// A token Dagu refuses.
	s.state.Load().cfg.TokenFile = filepath.Join(t.TempDir(), "missing")
	if rec := call(s, "GET", "/api/catalog-dagu/runs?ref=component:default/receipts", "", "X-Kigumi-Identity", "id"); rec.Code != 502 ||
		!strings.Contains(rec.Body.String(), "token file") {
		t.Errorf("missing token file: %d %s", rec.Code, rec.Body)
	}
}

func TestTemplates(t *testing.T) {
	e := &entity{}
	e.Kind = "Component"
	e.Metadata.Name = "receipts"
	e.Metadata.Namespace = "payments-prod"
	e.Metadata.Annotations = map[string]string{"argocd/app": "Receipts-App"}
	e.Spec = map[string]any{"owner": "team-a", "replicas": 3}
	for tmpl, want := range map[string]string{
		"{name}":                   "receipts",
		"{namespace}/{name}":       "payments-prod/receipts",
		"ci-{name}":                "ci-receipts",
		"{kind}":                   "component",
		"{spec.owner}":             "team-a",
		"{annotations.argocd/app}": "receipts-app",
		"{spec.replicas}":          "", // not a string: missing
		"{labels.env}":             "",
		"fixed":                    "fixed",
	} {
		tp, err := entitytemplate.Parse(tmpl)
		if err != nil {
			t.Fatalf("%s: %v", tmpl, err)
		}
		sel, ok, err := selector([]label{{"k", tp}}, e)
		if err != nil || ok != (want != "") || (ok && sel != "k="+want) {
			t.Errorf("%s: %q %v %v", tmpl, sel, ok, err)
		}
	}
}

// Runs need workflow.run.read on the entity; without a permission provider
// everyone who may read the entity may see them.
func TestRunsPermission(t *testing.T) {
	s, seen := fakes(t)
	// "noperm" last: that no provider answers is believed for a while.
	for _, tc := range []struct {
		id   string
		want int
	}{{"nobody", 403}, {"down", 503}, {"id", 200}, {"noperm", 200}} {
		id, want := tc.id, tc.want
		*seen = nil
		rec := call(s, "GET", "/api/catalog-dagu/runs?ref=component:default/receipts", "", "X-Kigumi-Identity", id)
		if rec.Code != want || (want != 200) != (len(*seen) == 0) {
			t.Errorf("%s: %d %s, Dagu asked %d times", id, rec.Code, rec.Body, len(*seen))
		}
	}
}

func TestKindLabels(t *testing.T) {
	// There is no form here: values.<field> is not a field.
	if _, err := readConfig([]byte(`{"url": "http://x", "labels": {"service": "{values.x}"}}`)); err == nil || !strings.Contains(err.Error(), "unknown field") {
		t.Errorf("values field: %v", err)
	}
	c, err := readConfig([]byte(`{"url": "http://x", "labels": {"service": "{name}"}, "kindLabels": {"workflow": {"workflow": "{name}"}}}`))
	if err != nil {
		t.Fatal(err)
	}
	for kind, want := range map[string]string{"Component": "service=a", "Workflow": "workflow=a"} {
		e := &entity{}
		e.Kind = kind
		e.Metadata.Name = "a"
		if sel, _, err := selector(c.labelsOf(e), e); err != nil || sel != want {
			t.Errorf("%s: %q %v", kind, sel, err)
		}
	}
}

func TestPresence(t *testing.T) {
	s, seen := fakes(t)
	const path = "/_kigumi/cap/catalog-entity-ui.v1/presence?entity="
	for _, tc := range []struct {
		ref, id string
		code    int
		want    string
	}{
		{"component:default/receipts", "id", 200, `{"items":{"runs":{"present":true},"workflows":{"present":true}}}`},
		{"component:default/receipts", "nobody", 200, `{"items":{"runs":{"present":false},"workflows":{"present":false}}}`}, // may not see runs
		{"component:default/odd", "id", 200, `{"items":{"runs":{"present":false},"workflows":{"present":false}}}`},          // labels Dagu cannot filter by
		{"component:default/receipts", "down", 503, ""},                                                                     // permissions unknown: shown
		{"nope", "id", 400, ""},
	} {
		*seen = nil
		rec := call(s, "GET", path+tc.ref, "", "X-Kigumi-Identity", tc.id)
		if rec.Code != tc.code || tc.want != "" && strings.TrimSpace(rec.Body.String()) != tc.want {
			t.Errorf("%s as %s: %d %s", tc.ref, tc.id, rec.Code, rec.Body)
		}
	}
	call(s, "GET", path+"component:default/receipts", "", "X-Kigumi-Identity", "id")
	if q := (*seen)[len(*seen)-1].URL.Query(); q.Get("limit") != "1" {
		t.Errorf("asked Dagu for %s runs", q.Get("limit"))
	}
	rec := call(s, "GET", "/_kigumi/cap/catalog-entity-ui.v1/extensions", "", "Kigumi-Match", "not")
	if strings.Count(rec.Body.String(), `"presence":true`) != 2 {
		t.Errorf("extensions do not declare presence: %s", rec.Body)
	}
}
