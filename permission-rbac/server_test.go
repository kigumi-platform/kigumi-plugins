package main

import (
	"context"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/catalog"

	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/health"
)

func configured(t *testing.T) *rig {
	t.Helper()
	r := newRig(t)
	r.configure(t, map[string]string{"p.yaml": testPolicies}, "")
	return r
}

func TestTokenRequiredOnEveryRoute(t *testing.T) {
	r := configured(t)
	routes := [][2]string{
		{"GET", "/_kigumi/manifest"}, {"GET", "/_kigumi/health"}, {"PUT", "/_kigumi/config"},
		{"POST", "/_kigumi/cap/permission.v1/authorize"}, {"GET", "/_kigumi/nothing"},
		{"GET", "/permissions/"}, {"GET", "/permissions"}, {"GET", "/api/permissions/policies"},
		{"POST", "/api/permissions/policies"}, {"GET", "/other"},
	}
	for _, rt := range routes {
		for _, tok := range []string{"", "wrong"} {
			rec := call(r.s, rt[0], rt[1], "{}", tok)
			if rec.Code != 401 || errCode(t, rec) != "unauthorized" {
				t.Errorf("%s %s token %q: %d %s", rt[0], rt[1], tok, rec.Code, rec.Body)
			}
		}
	}
	// A bearer token without the scheme or with a bad scheme.
	rec := call(r.s, "GET", "/_kigumi/health", "", "", "Authorization", testToken)
	if rec.Code != 401 {
		t.Errorf("no scheme: %d", rec.Code)
	}
}

func TestManifest(t *testing.T) {
	r := newRig(t)
	rec := call(r.s, "GET", "/_kigumi/manifest", "", testToken)
	if rec.Code != 200 {
		t.Fatal(rec.Code)
	}
	var m struct {
		Name     string
		Provides []string
		Optional []string
		Mount    string
		Runtime  struct{ LocalFs bool }
		UI       struct {
			Entry string
			Nav   struct{ Label string }
		}
		ConfigSchema map[string]any
		API          struct{ OpenAPI string }
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &m); err != nil {
		t.Fatal(err)
	}
	if m.API.OpenAPI != "/openapi.yml" {
		t.Errorf("api.openapi = %q", m.API.OpenAPI)
	}
	if m.Name != testPlugin || strings.Join(m.Provides, ",") != "permission.v1,entity-validator.v1" || strings.Join(m.Optional, ",") != "catalog.v1,entity-status.v1" || m.Mount != "/permissions" ||
		!m.Runtime.LocalFs || m.UI.Entry != "/" || m.UI.Nav.Label != "Permissions" || m.ConfigSchema["type"] != "object" {
		t.Errorf("manifest = %+v", m)
	}
	// The name follows KIGUMI_PLUGIN_NAME.
	s := newServer("rbac-2", testToken, "http://x", nil)
	var m2 struct{ Name string }
	json.Unmarshal(call(s, "GET", "/_kigumi/manifest", "", testToken).Body.Bytes(), &m2)
	if m2.Name != "rbac-2" {
		t.Errorf("name = %q", m2.Name)
	}
}

func TestHealthAndConfig(t *testing.T) {
	r := newRig(t)
	health := func() int { return call(r.s, "GET", "/_kigumi/health", "", testToken).Code }
	if health() != 503 {
		t.Fatal("healthy before config")
	}
	for _, bad := range []string{`{}`, `{"sources":[]}`, `not json`, `{"sources":[{"files":{"dir":"/x"}}],"extra":1}`} {
		rec := call(r.s, "PUT", "/_kigumi/config", bad, testToken)
		if rec.Code != 400 || errCode(t, rec) != "invalid_config" {
			t.Errorf("%q: %d %s", bad, rec.Code, rec.Body)
		}
	}
	if health() != 503 {
		t.Fatal("healthy after only invalid configs")
	}
	// A directory that does not exist: configured but no snapshot, so 503.
	rec := call(r.s, "PUT", "/_kigumi/config", `{"sources":[{"files":{"dir":"/nonexistent-dir-xyz"}}]}`, testToken)
	if rec.Code != 204 || health() != 503 {
		t.Fatalf("missing dir: %d health %d", rec.Code, health())
	}
	dir := t.TempDir()
	write(t, dir+"/p.yaml", testPolicies)
	rec = call(r.s, "PUT", "/_kigumi/config", fmt.Sprintf(`{"sources":[{"files":{"dir":%q}}]}`, dir), testToken)
	if rec.Code != 204 || health() != 200 {
		t.Fatalf("good dir: %d health %d", rec.Code, health())
	}
}

// Its conditions say whether policies are loaded and whether the latest
// ones were taken; a reload with problems keeps it ready on the ones before.
func TestHealthConditions(t *testing.T) {
	r := newRig(t)
	cond := func(typ string) health.Condition {
		t.Helper()
		var a health.Answer
		json.Unmarshal(call(r.s, "GET", "/_kigumi/health", "", testToken).Body.Bytes(), &a)
		for _, c := range a.Conditions {
			if c.Type == typ {
				return c
			}
		}
		return health.Condition{}
	}
	if c := cond(health.Configured); c.Status != health.False {
		t.Errorf("before config: %+v", c)
	}
	call(r.s, "PUT", "/_kigumi/config", `{"sources":[{"files":{"dir":"/nonexistent-dir-xyz"}}]}`, testToken)
	if c := cond("PoliciesLoaded"); c.Status != health.False || c.Reason != "NotLoaded" {
		t.Errorf("missing dir: %+v", c)
	}
	dir := t.TempDir()
	write(t, dir+"/p.yaml", testPolicies)
	call(r.s, "PUT", "/_kigumi/config", fmt.Sprintf(`{"sources":[{"files":{"dir":%q}}]}`, dir), testToken)
	if c := cond("PoliciesLoaded"); c.Status != health.True {
		t.Errorf("loaded: %+v", c)
	}
	if c := cond("PoliciesValid"); c.Status != health.True {
		t.Errorf("valid: %+v", c)
	}
	write(t, dir+"/p.yaml", "kind: Nope\n")
	r.s.current().loader.Reload(context.Background())
	if c := cond("PoliciesValid"); c.Status != health.False || c.Reason != "ReloadRefused" {
		t.Errorf("refused reload: %+v", c)
	}
	if code := call(r.s, "GET", "/_kigumi/health", "", testToken).Code; code != 200 {
		t.Errorf("refused reload made it not ready: %d", code)
	}
}

// A new config stops the old poll loop, starts a new one, and the plugin is not
// ready until the new loader has a snapshot.
func TestConfigRestart(t *testing.T) {
	r := newRig(t)
	ft := &fakeTicks{ch: make(chan time.Time)}
	r.s.newTicker = ft.newTicker
	good, bad := t.TempDir(), t.TempDir()
	write(t, good+"/p.yaml", roleDoc("one"))
	write(t, bad+"/p.yaml", "kind: Nope\n")
	health := func() int { return call(r.s, "GET", "/_kigumi/health", "", testToken).Code }

	r.push(t, good, `,"pollInterval":"3s"`)
	if health() != 200 || ft.interval != 3*time.Second {
		t.Fatalf("health %d interval %v", health(), ft.interval)
	}
	oldLoader := r.s.current().loader
	// Restart onto a directory that never loads: not ready again.
	r.push(t, bad, "")
	if health() != 503 {
		t.Fatal("ready with a new config whose policies do not load")
	}
	if r.s.current().loader == oldLoader {
		t.Fatal("loader not replaced")
	}
	// The old loop is gone: ticks reach only the new loader. Make the old
	// directory change and tick; the new loader must stay without a snapshot.
	write(t, good+"/q.yaml", roleDoc("two"))
	ft.ch <- time.Now()
	ft.ch <- time.Now()
	if health() != 503 {
		t.Fatal("old directory leaked into the new loader")
	}
	// Fixing the new directory and ticking makes it ready.
	write(t, bad+"/p.yaml", roleDoc("fixed"))
	ft.ch <- time.Now()
	ft.ch <- time.Now()
	if health() != 200 {
		t.Fatal("not ready after fix")
	}
}

type checkJSON = map[string]any

func authorize(r *rig, tok, body string) (int, map[string]any) {
	// As the catalog asks, from the trust root: its attributes are taken
	// as they are.
	hdr := []string{trustRootHeader, "true"}
	if tok != "" {
		hdr = append(hdr, "X-Kigumi-Identity", tok)
	}
	rec := call(r.s, "POST", "/_kigumi/cap/permission.v1/authorize", body, testToken, hdr...)
	var out map[string]any
	json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out
}

func codeOf(out map[string]any) string {
	e, _ := out["error"].(map[string]any)
	c, _ := e["code"].(string)
	return c
}

func TestAuthorize(t *testing.T) {
	r := configured(t)
	admin := r.token(t, "User:default/root", "Group:default/admins")
	plain := r.token(t, "user:default/bob")
	mallory := r.token(t, "user:default/mallory")

	prod := `{"type":"catalog-entity","ref":"component:default/pay","attributes":{"spec":{"lifecycle":"production"}}}`
	dev := `{"type":"catalog-entity","ref":"component:default/pay","attributes":{"spec":{"lifecycle":"dev"}}}`
	cases := []struct {
		name   string
		tok    string
		body   string
		want   []authorizeResult
		status int
	}{
		{"admin group gets everything", admin, `{"checks":[{"permission":"anything.at.all"}]}`,
			[]authorizeResult{{true, "rolebinding/admins"}}, 200},
		{"plain user reads, nothing else, in order", plain,
			`{"checks":[{"permission":"catalog.entity.read","resource":` + dev + `},{"permission":"catalog.entity.delete"},{"permission":"catalog.entity.read"}]}`,
			[]authorizeResult{{true, "rolebinding/everyone-views"}, {false, "default-deny"}, {true, "rolebinding/everyone-views"}}, 200},
		{"deny rule with condition", mallory, `{"checks":[{"permission":"catalog.entity.read","resource":` + prod + `},{"permission":"catalog.entity.read","resource":` + dev + `}]}`,
			[]authorizeResult{{false, "policy/lockdown#0"}, {true, "rolebinding/everyone-views"}}, 200},
		{"deny rule reading the context", mallory, `{"checks":[{"permission":"catalog.entity.read","resource":` + dev + `,"context":{"labels":{"env":"prod"}}},{"permission":"catalog.entity.read","resource":` + dev + `,"context":{"labels":{"env":"stg"}}},{"permission":"catalog.entity.read"}]}`,
			[]authorizeResult{{false, "policy/lockdown#1"}, {true, "rolebinding/everyone-views"}, {true, "rolebinding/everyone-views"}}, 200},
		{"resource attributes optional", plain, `{"checks":[{"permission":"catalog.entity.read","resource":{"type":"catalog-entity","ref":"component:default/x"}}]}`,
			[]authorizeResult{{true, "rolebinding/everyone-views"}}, 200},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := call(r.s, "POST", "/_kigumi/cap/permission.v1/authorize", tc.body, testToken, "X-Kigumi-Identity", tc.tok, "X-Kigumi-Caller", "kigumi", trustRootHeader, "true")
			if rec.Code != tc.status {
				t.Fatalf("%d %s", rec.Code, rec.Body)
			}
			var out struct{ Results []authorizeResult }
			if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
				t.Fatal(err)
			}
			if fmt.Sprint(out.Results) != fmt.Sprint(tc.want) {
				t.Errorf("results = %v, want %v", out.Results, tc.want)
			}
		})
	}
}

func TestAuthorizeErrors(t *testing.T) {
	r := configured(t)
	good := r.token(t, "user:default/bob")
	expired := mint(t, tokenSpec{sub: "user:default/bob", exp: -time.Hour, key: r.key})
	wrongAud := mint(t, tokenSpec{sub: "user:default/bob", aud: "catalog-fs", key: r.key})
	wrongAlg := mint(t, tokenSpec{sub: "user:default/bob", method: jwtHS256(), key: []byte("k")})
	unknownKid := mint(t, tokenSpec{sub: "user:default/bob", kid: "rotated-away", key: r.key})

	many := func(n int) string {
		return `{"checks":[` + strings.TrimSuffix(strings.Repeat(`{"permission":"a.b"},`, n), ",") + `]}`
	}
	large := func(n int) string {
		return `{"checks":[{"permission":"a.b","resource":{"type":"x","ref":"y","attributes":{"a":"` + strings.Repeat("x", n) + `"}}}]}`
	}
	ok := `{"checks":[{"permission":"a.b"}]}`
	cases := []struct {
		name   string
		tok    string
		body   string
		status int
		code   string
	}{
		{"no identity", "", ok, 400, "identity_required"},
		{"garbage identity", "xyz", ok, 401, "invalid_identity"},
		{"expired", expired, ok, 401, "invalid_identity"},
		{"wrong aud", wrongAud, ok, 401, "invalid_identity"},
		{"wrong alg", wrongAlg, ok, 401, "invalid_identity"},
		{"unknown kid after refetch", unknownKid, ok, 401, "invalid_identity"},
		{"not json", good, `nope`, 400, "bad_request"},
		{"trailing data", good, ok + ` {}`, 400, "bad_request"},
		{"no checks", good, `{"checks":[]}`, 400, "bad_request"},
		{"missing checks", good, `{}`, 400, "bad_request"},
		{"1001 checks", good, many(1001), 400, "bad_request"},
		{"1000 checks", good, many(1000), 200, ""},
		{"bad permission names the index", good, `{"checks":[{"permission":"a.b"},{"permission":"Bad_Name"}]}`, 400, "bad_request"},
		{"single segment permission", good, `{"checks":[{"permission":"read"}]}`, 400, "bad_request"},
		{"resource without ref", good, `{"checks":[{"permission":"a.b","resource":{"type":"x"}}]}`, 400, "bad_request"},
		{"7 MB", good, large(7 << 20), 200, ""},
		{"over 8 MB", good, large(8 << 20), 413, "too_large"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			code, out := authorize(r, tc.tok, tc.body)
			if code != tc.status || codeOf(out) != tc.code {
				t.Errorf("%d %v, want %d %s", code, out, tc.status, tc.code)
			}
		})
	}
	if _, out := authorize(r, good, `{"checks":[{"permission":"a.b"},{"permission":"Bad_Name"}]}`); !strings.Contains(fmt.Sprint(out), "checks[1]") {
		t.Errorf("message does not name the index: %v", out)
	}

	t.Run("identity keys unavailable", func(t *testing.T) {
		r2 := newRig(t)
		r2.configure(t, map[string]string{"p.yaml": testPolicies}, "")
		r2.core.setDown(true)
		code, out := authorize(r2, r2.token(t, "user:default/bob"), ok)
		if code != 503 || codeOf(out) != "identity_unavailable" {
			t.Errorf("%d %v", code, out)
		}
	})
	t.Run("policies not loaded", func(t *testing.T) {
		r2 := newRig(t)
		code, out := authorize(r2, r2.token(t, "user:default/bob"), ok)
		if code != 503 || codeOf(out) != "policies_unavailable" {
			t.Errorf("not configured: %d %v", code, out)
		}
		r2.push(t, "/nonexistent-dir-xyz", "")
		code, out = authorize(r2, r2.token(t, "user:default/bob"), ok)
		if code != 503 || codeOf(out) != "policies_unavailable" {
			t.Errorf("no snapshot: %d %v", code, out)
		}
	})
	t.Run("wrong method", func(t *testing.T) {
		if rec := call(r.s, "GET", "/_kigumi/cap/permission.v1/authorize", "", testToken); rec.Code != http.StatusNotFound {
			t.Errorf("GET: %d", rec.Code)
		}
	})
}

func TestResourceGrantsFromConfig(t *testing.T) {
	r := newRig(t)
	r.configure(t, map[string]string{"p.yaml": testPolicies + `---
apiVersion: rbac.kigumi/v1
kind: Role
metadata: {name: handle}
spec: {permissions: []}
---
apiVersion: rbac.kigumi/v1
kind: RoleBinding
metadata: {name: bob-handle}
spec: {role: handle, subjects: [user:default/bob]}
`}, `,"resourceGrants":{"allowedPermissions":["catalog.entity.update"]}`)
	tok := r.token(t, "user:default/bob")
	res := `{"type":"catalog-entity","ref":"component:default/x","attributes":{"metadata":{"access":[{"role":"handle","permissions":["catalog.entity.*"]}]}}}`
	_, out := authorize(r, tok, `{"checks":[{"permission":"catalog.entity.update","resource":`+res+`},{"permission":"catalog.entity.delete","resource":`+res+`}]}`)
	got := fmt.Sprint(out["results"])
	if !strings.Contains(got, "map[allow:true reason:resource-access#0]") || !strings.Contains(got, "map[allow:false reason:default-deny]") {
		t.Errorf("results = %s", got)
	}
}

// An entity as catalog-fs serves it, with metadata.access, grants through a
// handle role the way the README describes.
func TestCatalogShapedEntityAccessGrants(t *testing.T) {
	r := newRig(t)
	r.configure(t, map[string]string{"p.yaml": `apiVersion: rbac.kigumi/v1
kind: Role
metadata: {name: handle}
spec: {permissions: []}
---
apiVersion: rbac.kigumi/v1
kind: RoleBinding
metadata: {name: bob-handle}
spec: {role: handle, subjects: [user:default/bob]}
`}, `,"resourceGrants":{"allowedPermissions":["catalog.entity.read"]}`)
	entity := `{"apiVersion":"kigumi/v1","kind":"Component","metadata":{"name":"granted-svc","namespace":"default",` +
		`"labels":{},"annotations":{},"tags":[],"access":[{"role":"handle","permissions":["catalog.entity.read"]}]},` +
		`"spec":{"type":"service"},"relations":[]}`
	res := `{"type":"catalog-entity","ref":"component:default/granted-svc","attributes":` + entity + `}`
	body := `{"checks":[{"permission":"catalog.entity.read","resource":` + res + `},{"permission":"catalog.entity.update","resource":` + res + `}]}`
	_, out := authorize(r, r.token(t, "user:default/bob"), body)
	got := fmt.Sprint(out["results"])
	if !strings.Contains(got, "map[allow:true reason:resource-access#0]") || !strings.Contains(got, "map[allow:false reason:default-deny]") {
		t.Errorf("results = %s", got)
	}
	_, out = authorize(r, r.token(t, "user:default/alice"), body)
	if got := fmt.Sprint(out["results"]); strings.Contains(got, "allow:true") {
		t.Errorf("alice has no handle role: %s", got)
	}
}

func TestRepushNeverOpensUnavailableWindow(t *testing.T) {
	r := newRig(t)
	dir := r.configure(t, map[string]string{"p.yaml": testPolicies}, "")
	tok := r.token(t, "user:default/alice")
	stop := make(chan struct{})
	var wg sync.WaitGroup
	var bad atomic.Int32
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				if code, _ := authorize(r, tok, `{"checks":[{"permission":"catalog.entity.read"}]}`); code == 503 {
					bad.Add(1)
				}
			}
		}()
	}
	for i := 0; i < 50; i++ {
		r.push(t, dir, "")
	}
	close(stop)
	wg.Wait()
	if bad.Load() != 0 {
		t.Errorf("%d authorize calls answered 503 during re-push", bad.Load())
	}
}

func TestStartupEmptyConfigWaitsQuietly(t *testing.T) {
	capture := func(raw string) (*rig, string) {
		r := newRig(t)
		var logs bytes.Buffer
		old := slog.Default()
		slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
		defer slog.SetDefault(old)
		applyStartupConfig(r.s, raw)
		return r, logs.String()
	}
	for _, raw := range []string{"", "  ", "{}", " {} \n"} {
		r, logs := capture(raw)
		if strings.Contains(logs, "level=ERROR") {
			t.Errorf("%q logged an error: %s", raw, logs)
		}
		if code := call(r.s, "GET", "/_kigumi/health", "", testToken).Code; code != 503 {
			t.Errorf("%q: health %d before config", raw, code)
		}
		r.configure(t, map[string]string{"p.yaml": testPolicies}, "")
		if code := call(r.s, "GET", "/_kigumi/health", "", testToken).Code; code != 200 {
			t.Errorf("%q: health %d after config", raw, code)
		}
	}
	// A non-empty invalid config is still an error.
	if _, logs := capture(`{"sources":`); !strings.Contains(logs, "level=ERROR") {
		t.Errorf("invalid config not logged: %q", logs)
	}
}

// The OpenAPI document named by api.openapi is served under the API prefix,
// without a permission check, and describes the policies endpoint.
func TestOpenAPIDocument(t *testing.T) {
	r := configured(t)
	rec := call(r.s, "GET", "/api/permissions/openapi.yml", "", testToken, "X-Forwarded-Prefix", "/permissions")
	if rec.Code != 200 || rec.Header().Get("Content-Type") != "application/yaml" || !strings.Contains(rec.Body.String(), "/policies:") {
		t.Errorf("openapi: %d %q %.80s", rec.Code, rec.Header().Get("Content-Type"), rec.Body)
	}
	if rec := call(r.s, "POST", "/api/permissions/openapi.yml", "", testToken, "X-Forwarded-Prefix", "/permissions"); rec.Code == 200 {
		t.Errorf("POST openapi: %d", rec.Code)
	}
}

// A catalog change of a namespace rbac reads kicks a reload; one of
// another namespace, or with no catalog source, does not; a burst makes
// one.
func TestCatalogChangedKicks(t *testing.T) {
	s := newServer("rbac", "tok", "", nil)
	kicked := func() bool {
		select {
		case <-s.kick:
			return true
		default:
			return false
		}
	}
	ch := catalog.Change{Kind: "policy.rbac.kigumi", KindName: "Policy", Namespace: "default", Name: "p", Change: catalog.Updated}
	s.catalogChanged(ch)
	if kicked() {
		t.Error("kicked before any config")
	}
	s.cur = &running{cfg: &config{}}
	s.catalogChanged(ch)
	if kicked() {
		t.Error("kicked without a catalog source")
	}
	s.cur = &running{cfg: &config{CatalogNamespaces: []string{"default"}}}
	s.catalogChanged(catalog.Change{Kind: "policy.rbac.kigumi", Namespace: "other", Name: "p", Change: catalog.Updated})
	if kicked() {
		t.Error("kicked for another namespace")
	}
	s.catalogChanged(ch)
	s.catalogChanged(ch)
	if !kicked() || kicked() {
		t.Error("a burst did not kick once")
	}
	s.catalogChanged(catalog.Change{Change: catalog.Relist})
	if !kicked() {
		t.Error("relist did not kick")
	}
	s.cur = &running{cfg: &config{CatalogNamespaces: []string{}}}
	s.catalogChanged(catalog.Change{Kind: "policy.rbac.kigumi", Namespace: "any", Name: "p", Change: catalog.Updated})
	if !kicked() {
		t.Error("every namespace did not kick")
	}
}

// From a caller outside the trust root, the catalog entities a check is
// about are read from the catalog, in full, whatever the caller sent: as
// the resource, and in the context as an entity or {"ref": ...}. One the
// catalog has not is judged by its ref alone; a catalog that cannot answer
// fails the request closed.
func TestEntitiesReadFromCatalog(t *testing.T) {
	r := newRig(t)
	r.configure(t, map[string]string{"p.yaml": `apiVersion: rbac.kigumi/v1
kind: Policy
metadata: {name: p}
spec:
  rules:
    - effect: allow
      subjects: ["*"]
      permissions: [catalog.entity.read]
      resources: {types: [catalog-entity]}
      when: ownerDepth >= 0
    - effect: allow
      subjects: ["*"]
      permissions: [workflow.run.start]
      when: >-
        context.target.spec.lifecycle == "dev" && context.entities.all(e, e.?spec.?lifecycle.orValue("") == "dev") &&
        context.?fields.?TO.orValue([]).all(e, e.?spec.?lifecycle.orValue("") == "dev")
`}, "")
	r.s.core = &coreClient{base: r.core.srv.URL, token: testToken}
	r.core.mu.Lock()
	r.core.entities = map[string]string{
		"component/default/pay": `{"apiVersion":"kigumi/v1","kind":"Component","metadata":{"name":"pay","namespace":"default"},"spec":{"owner":"group:default/dev","lifecycle":"dev"}}`,
		"component/default/db":  `{"apiVersion":"kigumi/v1","kind":"Component","metadata":{"name":"db","namespace":"default"},"spec":{"lifecycle":"production"}}`,
	}
	r.core.mu.Unlock()
	bob := r.token(t, "user:default/bob", "group:default/dev")
	ask := func(body string) (int, string) {
		t.Helper()
		rec := call(r.s, "POST", "/_kigumi/cap/permission.v1/authorize", body, testToken, "X-Kigumi-Identity", bob, "X-Kigumi-Caller", "app")
		var out struct{ Results []authorizeResult }
		json.Unmarshal(rec.Body.Bytes(), &out)
		return rec.Code, fmt.Sprint(out.Results)
	}
	// A caller's attributes count for nothing: the catalog's do.
	forged := `{"type":"catalog-entity","ref":"component:default/db","attributes":{"spec":{"owner":"group:default/dev"}}}`
	if code, got := ask(`{"checks":[{"permission":"catalog.entity.read","resource":{"type":"catalog-entity","ref":"component:default/pay"}},{"permission":"catalog.entity.read","resource":` + forged + `}]}`); code != 200 || got != "[{true policy/p#0} {false default-deny}]" {
		t.Errorf("resource: %d %s", code, got)
	}
	// Context entities, as refs or as (forged) entities.
	start := func(target, entities string) string {
		return `{"checks":[{"permission":"workflow.run.start","context":{"target":` + target + `,"entities":` + entities + `,"labels":{"ref":"x"}}}]}`
	}
	for body, want := range map[string]string{
		start(`{"ref":"component:default/pay"}`, `[{"ref":"component:default/pay"}]`):                                                                   "[{true policy/p#1}]",
		start(`{"ref":"component:default/pay"}`, `[{"apiVersion":"kigumi/v1","kind":"Component","metadata":{"name":"db"},"spec":{"lifecycle":"dev"}}]`): "[{false default-deny}]",
		start(`{"ref":"component:default/gone"}`, `[]`):                                                                                                 "[{false default-deny}]",
		// A run's fields, by name, deeper in.
		strings.Replace(start(`{"ref":"component:default/pay"}`, `[]`), `"labels"`, `"fields":{"TO":[{"ref":"component:default/pay"}]},"labels"`, 1): "[{true policy/p#1}]",
		strings.Replace(start(`{"ref":"component:default/pay"}`, `[]`), `"labels"`, `"fields":{"TO":[{"ref":"component:default/db"}]},"labels"`, 1):  "[{false default-deny}]",
	} {
		if code, got := ask(body); code != 200 || got != want {
			t.Errorf("%s: %d %s, want %s", body, code, got, want)
		}
	}
	// What could pass for an entity without being swapped for the
	// catalog's is refused, not judged.
	for _, cx := range []string{
		`{"target":{"ref":"component:default/pay","spec":{"lifecycle":"dev"}}}`,
		`{"target":{"kind":"Component","metadata":{"labels":{"tier":"dev"}},"spec":{"lifecycle":"dev"}}}`,
		`{"a":{"b":{"c":{"d":{"e":{"ref":"component:default/db"}}}}}}`,
		`{"a":[[[[[1]]]]]}`,
	} {
		if code, _ := ask(`{"checks":[{"permission":"workflow.run.start","context":` + cx + `}]}`); code != http.StatusBadRequest {
			t.Errorf("%s: %d, want 400", cx, code)
		}
	}
	r.core.mu.Lock()
	reads := strings.Join(r.core.entityReads, "\n")
	r.core.mu.Unlock()
	if !strings.Contains(reads, "component/default/pay full=true identity=\n") || strings.Contains(reads, "identity=ey") {
		t.Errorf("read not in full as the trust root:\n%s", reads)
	}
	// From the trust root, what it sends is taken as it is.
	rec := call(r.s, "POST", "/_kigumi/cap/permission.v1/authorize", `{"checks":[{"permission":"catalog.entity.read","resource":`+forged+`}]}`, testToken, "X-Kigumi-Identity", bob, trustRootHeader, "true")
	if !strings.Contains(rec.Body.String(), `"allow":true`) {
		t.Errorf("trust root: %s", rec.Body)
	}
	// A catalog that cannot answer: 503, never a guess.
	r.core.setDown(true)
	if code, _ := ask(`{"checks":[{"permission":"catalog.entity.read","resource":{"type":"catalog-entity","ref":"component:default/pay"}}]}`); code != http.StatusServiceUnavailable {
		t.Errorf("catalog down: %d", code)
	}
}
