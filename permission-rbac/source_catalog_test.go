package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	catalogspec "kigumi.sadman.xyz/kigumi/spec/catalog"
)

// fakeCatalog is a core answering catalog.v1 entity listings.
type fakeCatalog struct {
	mu       sync.Mutex
	entities []map[string]any
	status   int    // non-zero: answer this status instead
	code     string // error code for status
	requests []string
	headers  []http.Header
	kindSwap bool // answer kind=policy listings with the leaked Role
	// incomplete answers complete: false, as a catalog that has not read
	// every source yet does.
	incomplete bool
	pageSize   int // when set, serve at most this many items per page
	srv        *httptest.Server
	// hierarchy is what listAncestors answers, by ref; unchanged is how
	// many times it answered 304.
	hierarchy map[string][]string
	unchanged int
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
	if r.URL.Path == "/_kigumi/cap/catalog.v1/ancestors" && f.hierarchy != nil && f.status == 0 {
		b, _ := json.Marshal(f.hierarchy)
		tag := fmt.Sprintf(`"%x"`, sha256.Sum256(b))
		w.Header().Set("ETag", tag)
		if r.Header.Get("If-None-Match") == tag {
			f.unchanged++
			w.WriteHeader(http.StatusNotModified)
			return
		}
		items := []map[string]any{}
		for _, ref := range slices.Sorted(maps.Keys(f.hierarchy)) {
			items = append(items, map[string]any{"ref": ref, "ancestors": f.hierarchy[ref]})
		}
		json.NewEncoder(w).Encode(map[string]any{"items": items, "complete": !f.incomplete})
		return
	}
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
		if kindRefOf(e) != q.Get("kind") || (q.Has("namespace") && md["namespace"] != q.Get("namespace")) {
			continue
		}
		match = append(match, e)
	}
	if f.kindSwap && q.Get("kind") == "policy.rbac.kigumi" {
		for _, e := range f.entities {
			if e["leak"] == true {
				match = append(match, e)
			}
		}
	}
	offset, _ := strconv.Atoi(q.Get("offset"))
	limit, _ := strconv.Atoi(q.Get("limit"))
	if f.pageSize > 0 && limit > f.pageSize {
		limit = f.pageSize
	}
	items := []map[string]any{}
	for i := offset; i < len(match) && i < offset+limit; i++ {
		items = append(items, match[i])
	}
	json.NewEncoder(w).Encode(map[string]any{"items": items, "total": len(match), "complete": !f.incomplete})
}

func (f *fakeCatalog) setIncomplete(v bool) { f.mu.Lock(); f.incomplete = v; f.mu.Unlock() }

// kindRefOf is the kind ref of an entity of the fake catalog.
func kindRefOf(e map[string]any) string {
	return catalogspec.KindRefOf(e["apiVersion"].(string), e["kind"].(string))
}

// ent is an entity of the fake catalog; Role, RoleBinding and Policy are
// rbac.kigumi's.
func ent(kind, ns, name string, spec map[string]any) map[string]any {
	av := "kigumi/v1"
	if slices.Contains([]string{"Role", "RoleBinding", "Policy"}, kind) {
		av = apiVersion
	}
	return map[string]any{"apiVersion": av, "kind": kind,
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
	l.Reload(context.Background())
	set := l.Current()
	if set == nil {
		t.Fatalf("no snapshot; problems %v", l.Problems())
	}
	if set.Roles["from-file"] == nil || set.Roles["from-cat"] == nil || len(set.Bindings) != 1 || len(set.Policies) != 1 {
		t.Fatalf("set = %+v", set)
	}
	r := set.Roles["from-cat"]
	if r.Source != "catalog:role.rbac.kigumi:kigumi-system/from-cat" || r.Line != 0 || len(r.Permissions) != 1 {
		t.Errorf("role = %+v", r.Meta)
	}
	if set.Bindings[0].Source != "catalog:rolebinding.rbac.kigumi:kigumi-system/b" || set.Bindings[0].WhenLine != 0 || set.Bindings[0].WhenProg == nil {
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

func TestCatalogOnlyLoadsConfiguredNamespaces(t *testing.T) {
	f := newFakeCatalog(t)
	f.set(roleEnt("kigumi-system", "ok"), roleEnt("team-x", "sneaky"), roleEnt("team-y", "fine"))
	l := catLoader(f, []string{"kigumi-system", "team-y"})
	l.Reload(context.Background())
	set := l.Current()
	if set == nil {
		t.Fatalf("problems %v", l.Problems())
	}
	if len(set.Roles) != 2 || set.Roles["ok"] == nil || set.Roles["fine"] == nil {
		t.Errorf("roles = %v", set.Roles)
	}
	// One listing per kind and configured namespace; an entity of another
	// namespace, should the catalog send it, is left out here too.
	reqs := f.seen()
	if len(reqs) != 6 {
		t.Fatalf("requests = %v", reqs)
	}
	for _, k := range []string{"role.rbac.kigumi", "rolebinding.rbac.kigumi", "policy.rbac.kigumi"} {
		for _, ns := range []string{"kigumi-system", "team-y"} {
			want := "kind=" + k + "&limit=1000&namespace=" + ns + "&"
			if !slices.ContainsFunc(reqs, func(r string) bool { return strings.Contains(r, want) }) {
				t.Errorf("no request with %s: %v", want, reqs)
			}
		}
	}
}

func TestCatalogPaging(t *testing.T) {
	f := newFakeCatalog(t)
	var es []map[string]any
	for i := 0; i < 2500; i++ { // three pages of up to 1000
		es = append(es, roleEnt("ns", "r"+strconv.Itoa(i)))
	}
	f.set(es...)
	l := catLoader(f, []string{"ns"})
	l.Reload(context.Background())
	set := l.Current()
	if set == nil || len(set.Roles) != 2500 {
		t.Fatalf("set = %+v problems %v", set, l.Problems())
	}
}

func TestCatalogPagingSmallPages(t *testing.T) {
	f := newFakeCatalog(t)
	f.pageSize = 2
	var es []map[string]any
	for i := 0; i < 7; i++ { // four pages of up to 2
		es = append(es, roleEnt("ns", "r"+strconv.Itoa(i)))
	}
	f.set(es...)
	l := catLoader(f, []string{"ns"})
	l.Reload(context.Background())
	if set := l.Current(); set == nil || len(set.Roles) != 7 {
		t.Fatalf("set = %+v problems %v", set, l.Problems())
	}
}

func TestCatalogDuplicateAcrossSourcesRejected(t *testing.T) {
	f := newFakeCatalog(t)
	f.set(roleEnt("ns", "dup"))
	dir := t.TempDir()
	write(t, dir+"/a.yaml", roleDoc("dup"))
	l := catLoader(f, []string{"ns"}, dir)
	l.Reload(context.Background())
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
	l.Reload(context.Background())
	p := l.Problems()
	if l.Current() != nil || len(p) != 1 || p[0].Source != "catalog:role.rbac.kigumi:ns/bad" || p[0].Line != 0 {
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
	r.s.current().loader.Reload(context.Background())
	if rec := call(r.s, "GET", "/_kigumi/health", "", testToken); rec.Code != 200 {
		t.Errorf("health after provider = %d", rec.Code)
	}
}

func TestCatalogFetchErrorKeepsSnapshot(t *testing.T) {
	f := newFakeCatalog(t)
	f.set(roleEnt("ns", "one"))
	l := catLoader(f, []string{"ns"})
	l.Reload(context.Background())
	first := l.Current()
	if first == nil {
		t.Fatal("no first load")
	}
	f.fail(503, "provider_unavailable")
	f.mu.Lock()
	f.entities = nil
	f.mu.Unlock()
	if !l.Reload(context.Background()) {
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
	l.Reload(context.Background())
	if len(l.Problems()) != 0 {
		t.Errorf("problems after recovery = %v", l.Problems())
	}
}

func TestCatalogChangesReload(t *testing.T) {
	f := newFakeCatalog(t)
	f.set(roleEnt("ns", "one"))
	l := catLoader(f, []string{"ns"})
	l.Reload(context.Background())
	if l.Reload(context.Background()) {
		t.Error("unchanged catalog reloaded")
	}
	f.set(roleEnt("ns", "one"), roleEnt("ns", "two"))
	if !l.Reload(context.Background()) || len(l.Current().Roles) != 2 {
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
		`{"sources":[{"catalog":{"namespaces":["Kigumi-System"]}}]}`,
		`{"sources":[{"catalog":{"namespaces":["-a"]}}]}`,
		`{"sources":[{"catalog":{"namespaces":["a b"]}}]}`,
		`{"sources":[{"catalog":{"namespaces":["a"]}},{"catalog":{"namespaces":["b"]}}]}`,
		`{"sources":[{"files":{"dir":"d"},"catalog":{"namespaces":["a"]}}]}`,
		`{"sources":[{"catalog":{"namespaces":["a"],"x":1}}]}`,
	} {
		if _, err := parseConfig([]byte(bad)); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
}

func TestCatalogOtherNamespacesIgnored(t *testing.T) {
	f := newFakeCatalog(t)
	f.set(roleEnt("ns", "one"), roleEnt("team-x", "other"),
		ent("RoleBinding", "team-x", "b", map[string]any{"role": "one", "subjects": []string{"user:default/mallory"}}))
	l := catLoader(f, []string{"ns"})
	l.Reload(context.Background())
	set := l.Current()
	if set == nil || len(set.Roles) != 1 || set.Roles["one"] == nil || len(set.Bindings) != 0 {
		t.Fatalf("set = %+v problems %v", set, l.Problems())
	}
	if p := l.Problems(); len(p) != 0 {
		t.Errorf("problems = %v", p)
	}
}

func TestCatalogWrongKindRejectsReload(t *testing.T) {
	f := newFakeCatalog(t)
	f.set(roleEnt("ns", "one"))
	l := catLoader(f, []string{"ns"})
	l.Reload(context.Background())
	first := l.Current()
	// Asked for kind=policy, the provider answers with a Role.
	odd := roleEnt("ns", "odd")
	odd["leak"] = true
	f.set(roleEnt("ns", "one"), odd)
	f.mu.Lock()
	f.kindSwap = true
	f.mu.Unlock()
	l.Reload(context.Background())
	if l.Current() != first {
		t.Error("snapshot replaced")
	}
	p := l.Problems()
	if len(p) == 0 || !strings.Contains(p[0].Message, "does not match the requested kind") {
		t.Errorf("problems = %v", p)
	}
}

// rawCatalog serves every listing with h.
func rawCatalog(t *testing.T, h http.HandlerFunc) *catalogFetcher {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return &catalogFetcher{core: &coreClient{base: srv.URL, token: "tok"}, namespaces: []string{"ns"}}
}

func TestCatalogPagingIgnoringOffsetTerminates(t *testing.T) {
	var n int
	f := rawCatalog(t, func(w http.ResponseWriter, r *http.Request) {
		n++
		json.NewEncoder(w).Encode(map[string]any{"items": []any{roleEnt("ns", "same")}, "total": 5000})
	})
	_, _, _, err := f.fetch(context.Background())
	if err == nil {
		t.Fatal("no error")
	}
	if n > 2 {
		t.Errorf("%d requests, want at most 2", n)
	}
}

func TestCatalogCancelledContextAbortsFetch(t *testing.T) {
	l := newLoader()
	l.catalog = rawCatalog(t, func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-time.After(5 * time.Second):
		}
	})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { l.Reload(ctx); close(done) }()
	time.Sleep(50 * time.Millisecond)
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("Reload did not stop after cancel")
	}
}

func TestCatalogProviderUnavailableBeforeFirstLoadHint(t *testing.T) {
	f := newFakeCatalog(t)
	f.fail(503, "provider_unavailable")
	l := catLoader(f, []string{"ns"})
	l.Reload(context.Background())
	want := "catalog provider not available yet; if this persists at startup, list requires: [catalog.v1] for this plugin in kigumi.yml"
	if p := l.Problems(); len(p) != 1 || p[0].Message != want {
		t.Errorf("problems = %v", p)
	}
}

func TestCatalogIncompleteBeforeCompleteNotReady(t *testing.T) {
	f := newFakeCatalog(t)
	f.set(roleEnt("ns", "one"))
	f.setIncomplete(true)
	r := newRig(t)
	r.s.core = f.client()
	dir := t.TempDir()
	write(t, dir+"/a.yaml", roleDoc("from-file"))
	if err := r.s.applyConfig([]byte(`{"sources":[{"files":{"dir":"` + dir + `"}},{"catalog":{"namespaces":["ns"]}}]}`)); err != nil {
		t.Fatal(err)
	}
	l := r.s.current().loader
	want := "the catalog has not read every source yet; policies are not loaded until it has"
	if p := l.Problems(); l.Current() != nil || len(p) != 1 || p[0].Source != "catalog" || p[0].Message != want {
		t.Fatalf("set = %v problems = %v", l.Current(), p)
	}
	// Not ready: health and decisions answer 503, as before any first load,
	// so callers fail closed rather than decide on a partial set.
	if rec := call(r.s, "GET", "/_kigumi/health", "", testToken); rec.Code != 503 {
		t.Errorf("health = %d", rec.Code)
	}
	if code, out := authorize(r, r.token(t, "user:default/alice"), `{"checks":[{"permission":"a.b"}]}`); code != 503 || codeOf(out) != "policies_unavailable" {
		t.Errorf("authorize = %d %v", code, out)
	}
	// Still incomplete on the next poll: still not loaded.
	if !l.Reload(context.Background()) || l.Current() != nil {
		t.Error("incomplete answer loaded on a later poll")
	}
	// Once complete, the next poll loads.
	f.setIncomplete(false)
	if !l.Reload(context.Background()) || l.Current() == nil || len(l.Current().Roles) != 2 || len(l.Problems()) != 0 {
		t.Fatalf("complete answer not loaded: %v", l.Problems())
	}
	if rec := call(r.s, "GET", "/_kigumi/health", "", testToken); rec.Code != 200 {
		t.Errorf("health after complete = %d", rec.Code)
	}
}

func TestCatalogIncompleteKeepsCompleteSet(t *testing.T) {
	f := newFakeCatalog(t)
	f.set(roleEnt("ns", "one"), roleEnt("ns", "two"),
		ent("Policy", "ns", "deny", map[string]any{"rules": []any{map[string]any{"effect": "deny", "subjects": []string{"*"}, "permissions": []string{"a.b"}}}}))
	l := catLoader(f, []string{"ns"})
	l.Reload(context.Background())
	first := l.Current()
	if first == nil || len(first.Policies) != 1 {
		t.Fatalf("no first load: %v", l.Problems())
	}
	want := "the catalog has not read every source again yet; keeping the policies last loaded"
	// An incomplete answer with the same content still says so, and the
	// next complete one clears it.
	f.setIncomplete(true)
	if !l.Reload(context.Background()) || l.Current() != first || len(l.Problems()) != 1 {
		t.Fatalf("problems = %v", l.Problems())
	}
	f.setIncomplete(false)
	l.Reload(context.Background())
	if l.Current() == nil || len(l.Current().Policies) != 1 || len(l.Problems()) != 0 {
		t.Fatalf("not recovered: %v", l.Problems())
	}
	first = l.Current()
	// The catalog restarts and answers before a source: the deny rule and a
	// role are missing, and the answer must not take them away.
	f.set(roleEnt("ns", "one"))
	f.setIncomplete(true)
	if !l.Reload(context.Background()) {
		t.Error("Reload reported no attempt")
	}
	if l.Current() != first {
		t.Error("complete set replaced by an incomplete answer")
	}
	if p := l.Problems(); len(p) != 1 || p[0].Source != "catalog" || p[0].Message != want {
		t.Errorf("problems = %v", p)
	}
	// Complete again, the new answer replaces the set and clears the problem.
	f.setIncomplete(false)
	if !l.Reload(context.Background()) || l.Current() == first || len(l.Current().Roles) != 1 || len(l.Current().Policies) != 0 || len(l.Problems()) != 0 {
		t.Errorf("complete answer did not replace the set: %v", l.Problems())
	}
}

func TestCatalogIncompleteAnyKindIsIncomplete(t *testing.T) {
	f := rawCatalog(t, func(w http.ResponseWriter, r *http.Request) {
		// Only the first kind's listing is incomplete.
		json.NewEncoder(w).Encode(map[string]any{"items": []any{}, "total": 0, "complete": r.URL.Query().Get("kind") != catalogKinds[0]})
	})
	_, complete, _, err := f.fetch(context.Background())
	if err != nil || complete {
		t.Errorf("complete = %v err = %v", complete, err)
	}
}

func TestCatalogIncompleteAnyNamespaceIsIncomplete(t *testing.T) {
	f := rawCatalog(t, func(w http.ResponseWriter, r *http.Request) {
		// Only the first namespace's listing is incomplete.
		json.NewEncoder(w).Encode(map[string]any{"items": []any{}, "total": 0, "complete": r.URL.Query().Get("namespace") != "a"})
	})
	_, complete, _, err := f.core.list(context.Background(), catalogKinds[0], []string{"a", "b"})
	if err != nil || complete {
		t.Errorf("complete = %v err = %v", complete, err)
	}
}

func TestCatalogIgnoringNamespaceFilterIsGuarded(t *testing.T) {
	f := rawCatalog(t, func(w http.ResponseWriter, r *http.Request) {
		// A catalog that ignores namespace= sends every namespace's.
		json.NewEncoder(w).Encode(map[string]any{"items": []any{roleEnt("ns", "ok"), roleEnt("other", "sneaky")}, "total": 2, "complete": true})
	})
	es, _, _, err := f.core.list(context.Background(), "role.rbac.kigumi", []string{"ns"})
	if err != nil || len(es) != 1 || es[0].Metadata.Name != "ok" {
		t.Errorf("entities = %+v err = %v", es, err)
	}
}
