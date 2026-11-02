package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// fakeCatalog is a core answering catalog.v1 entity listings.
type fakeCatalog struct {
	mu       sync.Mutex
	entities []map[string]any
	status   int    // non-zero: answer this status instead
	code     string // error code for status
	requests []string
	headers  []http.Header
	pageSize int // when set, serve at most this many items per page
	srv      *httptest.Server
}

func newFakeCatalog(t *testing.T) *fakeCatalog {
	t.Helper()
	f := &fakeCatalog{}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeCatalog) client() *coreClient { return &coreClient{base: f.srv.URL, token: "tok"} }

func (f *fakeCatalog) set(es ...map[string]any) { f.mu.Lock(); f.entities = es; f.mu.Unlock() }

func (f *fakeCatalog) fail(status int, code string) {
	f.mu.Lock()
	f.status, f.code = status, code
	f.mu.Unlock()
}

func (f *fakeCatalog) seen() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.requests...)
}

func (f *fakeCatalog) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.requests = append(f.requests, r.URL.RequestURI())
	f.headers = append(f.headers, r.Header.Clone())
	if r.URL.Path != "/_kigumi/cap/catalog.v1/entities" {
		http.NotFound(w, r)
		return
	}
	if f.status != 0 {
		w.WriteHeader(f.status)
		json.NewEncoder(w).Encode(map[string]any{"error": map[string]string{"code": f.code, "message": "x"}})
		return
	}
	q := r.URL.Query()
	var match []map[string]any
	for _, e := range f.entities {
		md := e["metadata"].(map[string]any)
		if !strings.EqualFold(e["kind"].(string), q.Get("kind")) || md["namespace"] != q.Get("namespace") {
			continue
		}
		match = append(match, e)
	}
	// A misbehaving catalog may also return entities of other namespaces.
	for _, e := range f.entities {
		if e["leak"] == true && strings.EqualFold(e["kind"].(string), q.Get("kind")) {
			match = append(match, e)
		}
	}
	offset, _ := strconv.Atoi(q.Get("offset"))
	limit, _ := strconv.Atoi(q.Get("limit"))
	if f.pageSize > 0 && f.pageSize < limit {
		limit = f.pageSize
	}
	items := []map[string]any{}
	for i := offset; i < len(match) && i < offset+limit; i++ {
		items = append(items, match[i])
	}
	json.NewEncoder(w).Encode(map[string]any{"items": items, "total": len(match)})
}

func ent(kind, ns, name string, spec map[string]any) map[string]any {
	return map[string]any{"apiVersion": "kigumi/v1", "kind": kind,
		"metadata": map[string]any{"name": name, "namespace": ns, "labels": map[string]string{}},
		"spec":     spec, "relations": []any{}}
}

func roleEnt(ns, name string) map[string]any {
	return ent("Role", ns, name, map[string]any{"permissions": []string{"a.b"}})
}

func catLoader(f *fakeCatalog, ns []string, dirs ...string) *loader {
	l := newLoader(dirs...)
	l.catalog = &catalogFetcher{core: f.client(), namespaces: ns}
	return l
}

func TestCatalogMergedWithFiles(t *testing.T) {
	f := newFakeCatalog(t)
	f.set(roleEnt("kigumi-system", "from-cat"),
		ent("RoleBinding", "kigumi-system", "b", map[string]any{"role": "from-cat", "subjects": []string{"user:default/alice"}, "when": "true"}),
		ent("Policy", "kigumi-system", "p", map[string]any{"rules": []any{map[string]any{"effect": "deny", "subjects": []string{"*"}, "permissions": []string{"a.b"}}}}))
	dir := t.TempDir()
	write(t, dir+"/a.yaml", roleDoc("from-file"))
	l := catLoader(f, []string{"kigumi-system"}, dir)
	l.Reload()
	set := l.Current()
	if set == nil {
		t.Fatalf("no snapshot; problems %v", l.Problems())
	}
	if set.Roles["from-file"] == nil || set.Roles["from-cat"] == nil || len(set.Bindings) != 1 || len(set.Policies) != 1 {
		t.Fatalf("set = %+v", set)
	}
	r := set.Roles["from-cat"]
	if r.Source != "catalog:role:kigumi-system/from-cat" || r.Line != 0 || len(r.Permissions) != 1 {
		t.Errorf("role = %+v", r.Meta)
	}
	if set.Bindings[0].Source != "catalog:rolebinding:kigumi-system/b" || set.Bindings[0].WhenLine != 0 || set.Bindings[0].WhenProg == nil {
		t.Errorf("binding = %+v", set.Bindings[0])
	}
	// A system call: bearer token, no identity.
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, h := range f.headers {
		if h.Get("Authorization") != "Bearer tok" || h.Get("X-Kigumi-Identity") != "" {
			t.Fatalf("headers = %v", h)
		}
	}
}

func TestCatalogOnlyRequestsConfiguredNamespaces(t *testing.T) {
	f := newFakeCatalog(t)
	leak := roleEnt("team-x", "leaked")
	leak["leak"] = true
	f.set(roleEnt("kigumi-system", "ok"), roleEnt("team-x", "sneaky"), leak)
	l := catLoader(f, []string{"kigumi-system"})
	l.Reload()
	set := l.Current()
	if set == nil {
		t.Fatalf("problems %v", l.Problems())
	}
	if len(set.Roles) != 1 || set.Roles["ok"] == nil {
		t.Errorf("roles = %v", set.Roles)
	}
	reqs := f.seen()
	if len(reqs) != 3 {
		t.Fatalf("requests = %v", reqs)
	}
	for _, r := range reqs {
		if !strings.Contains(r, "namespace=kigumi-system") || !strings.Contains(r, "limit=1000") {
			t.Errorf("request %q", r)
		}
	}
	for _, k := range []string{"kind=role&", "kind=rolebinding&", "kind=policy&"} {
		found := false
		for _, r := range reqs {
			found = found || strings.Contains(r, k)
		}
		if !found {
			t.Errorf("no request for %s: %v", k, reqs)
		}
	}
}

func TestCatalogPaging(t *testing.T) {
	f := newFakeCatalog(t)
	f.pageSize = 2
	var es []map[string]any
	for _, n := range []string{"r1", "r2", "r3", "r4", "r5"} {
		es = append(es, roleEnt("ns", n))
	}
	f.set(es...)
	l := catLoader(f, []string{"ns"})
	l.Reload()
	set := l.Current()
	if set == nil || len(set.Roles) != 5 {
		t.Fatalf("set = %+v problems %v", set, l.Problems())
	}
}

func TestCatalogDuplicateAcrossSourcesRejected(t *testing.T) {
	f := newFakeCatalog(t)
	f.set(roleEnt("ns", "dup"))
	dir := t.TempDir()
	write(t, dir+"/a.yaml", roleDoc("dup"))
	l := catLoader(f, []string{"ns"}, dir)
	l.Reload()
	if l.Current() != nil {
		t.Fatal("duplicate accepted")
	}
	p := l.Problems()
	if len(p) != 1 || !strings.Contains(p[0].Message, "duplicate Role") {
		t.Errorf("problems = %v", p)
	}
}

func TestCatalogInvalidEntityIsProblem(t *testing.T) {
	f := newFakeCatalog(t)
	f.set(ent("Role", "ns", "bad", map[string]any{"permissions": []string{"NOPE"}}))
	l := catLoader(f, []string{"ns"})
	l.Reload()
	p := l.Problems()
	if l.Current() != nil || len(p) != 1 || p[0].Source != "catalog:role:ns/bad" || p[0].Line != 0 {
		t.Errorf("problems = %v", p)
	}
}

func TestCatalogNoProvider(t *testing.T) {
	f := newFakeCatalog(t)
	f.fail(404, "capability_not_found")
	r := newRig(t)
	r.s.core = f.client()
	if err := r.s.applyConfig([]byte(`{"sources":[{"catalog":{"namespaces":["ns"]}}]}`)); err != nil {
		t.Fatal(err)
	}
	p := r.s.current().loader.Problems()
	if len(p) != 1 || p[0].Message != "catalog source configured but no catalog.v1 provider" {
		t.Errorf("problems = %v", p)
	}
	if rec := call(r.s, "GET", "/_kigumi/health", "", testToken); rec.Code != 503 {
		t.Errorf("health = %d", rec.Code)
	}
	// Once a provider appears the next poll loads.
	f.fail(0, "")
	f.set(roleEnt("ns", "x"))
	r.s.current().loader.Reload()
	if rec := call(r.s, "GET", "/_kigumi/health", "", testToken); rec.Code != 200 {
		t.Errorf("health after provider = %d", rec.Code)
	}
}

func TestCatalogFetchErrorKeepsSnapshot(t *testing.T) {
	f := newFakeCatalog(t)
	f.set(roleEnt("ns", "one"))
	l := catLoader(f, []string{"ns"})
	l.Reload()
	first := l.Current()
	if first == nil {
		t.Fatal("no first load")
	}
	f.fail(503, "provider_unavailable")
	f.mu.Lock()
	f.entities = nil
	f.mu.Unlock()
	if !l.Reload() {
		t.Error("Reload reported no attempt")
	}
	if l.Current() != first {
		t.Error("snapshot replaced after fetch error")
	}
	if p := l.Problems(); len(p) != 1 || p[0].Source != "catalog" {
		t.Errorf("problems = %v", p)
	}
	// Recovery with unchanged catalog content clears the problem.
	f.fail(0, "")
	f.set(roleEnt("ns", "one"))
	l.Reload()
	if len(l.Problems()) != 0 {
		t.Errorf("problems after recovery = %v", l.Problems())
	}
}

func TestCatalogChangesReload(t *testing.T) {
	f := newFakeCatalog(t)
	f.set(roleEnt("ns", "one"))
	l := catLoader(f, []string{"ns"})
	l.Reload()
	if l.Reload() {
		t.Error("unchanged catalog reloaded")
	}
	f.set(roleEnt("ns", "one"), roleEnt("ns", "two"))
	if !l.Reload() || len(l.Current().Roles) != 2 {
		t.Errorf("catalog change not loaded: %v", l.Problems())
	}
}

func TestCatalogConfig(t *testing.T) {
	good := `{"sources":[{"files":{"dir":"d"}},{"catalog":{"namespaces":["a","b","a"]}}]}`
	c, err := parseConfig([]byte(good))
	if err != nil || len(c.Dirs) != 1 || len(c.CatalogNamespaces) != 2 {
		t.Fatalf("c = %+v err = %v", c, err)
	}
	for _, bad := range []string{
		`{"sources":[{"catalog":{}}]}`,
		`{"sources":[{"catalog":{"namespaces":[]}}]}`,
		`{"sources":[{"catalog":{"namespaces":[""]}}]}`,
		`{"sources":[{"catalog":{"namespaces":["a"]}},{"catalog":{"namespaces":["b"]}}]}`,
		`{"sources":[{"files":{"dir":"d"},"catalog":{"namespaces":["a"]}}]}`,
		`{"sources":[{"catalog":{"namespaces":["a"],"x":1}}]}`,
	} {
		if _, err := parseConfig([]byte(bad)); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
}
