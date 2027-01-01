package main

import (
	"kigumi.sadman.xyz/kigumi/spec/plugintest"

	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	golangjwt "github.com/golang-jwt/jwt/v5"
)

const authzFixture = `apiVersion: kigumi/v1
kind: Group
metadata: {name: g1}
spec: {}
---
apiVersion: kigumi/v1
kind: Group
metadata: {name: g2}
spec: {}
---
apiVersion: kigumi/v1
kind: Group
metadata: {name: g3}
spec: {}
---
apiVersion: kigumi/v1
kind: Group
metadata: {name: g4}
spec: {}
`

// fakeCore stands in for core's capability endpoint.
type fakeCore struct {
	srv *httptest.Server

	mu       sync.Mutex
	calls    int
	chunks   []int
	idents   []string
	perms    []string
	status   int           // 0 means 200
	body     string        // overrides the answer when set
	delay    time.Duration // before answering
	deny     func(check map[string]any) bool
	failIf   func(check map[string]any) bool // answers 503 to a call with any such check
	badToken bool
	raw      int                        // answers with this status and body verbatim when set
	about    map[string]any             // what an answer has besides its results
	seen     func(check map[string]any) // each check asked
	hook     func()                     // runs at the start of every request, before it is answered

	// key signs the identities of tokens, which core's keys (jwks) verify.
	key  ed25519.PrivateKey
	jwks map[string]any
}

// token is the identity core would send for sub, signed for the catalog.
func (f *fakeCore) token(sub string, guest bool, withheld ...string) string {
	claims := golangjwt.MapClaims{"iss": "kigumi", "aud": "catalog", "sub": sub, "guest": guest, "exp": time.Now().Add(2 * time.Minute).Unix()}
	if len(withheld) > 0 {
		claims["withheld"] = withheld
	}
	tok := golangjwt.NewWithClaims(golangjwt.SigningMethodEdDSA, claims)
	tok.Header["kid"] = "k1"
	out, err := tok.SignedString(f.key)
	if err != nil {
		panic(err)
	}
	return out
}

func newFakeCore(t *testing.T) *fakeCore {
	t.Helper()
	f := &fakeCore{}
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	f.key = key
	f.jwks = map[string]any{"keys": []map[string]string{{"kty": "OKP", "crv": "Ed25519", "kid": "k1", "x": base64.RawURLEncoding.EncodeToString(pub)}}}
	f.srv = httptest.NewServer(contracts.Core(http.HandlerFunc(f.handle)))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeCore) handle(w http.ResponseWriter, r *http.Request) {
	if f.hook != nil {
		f.hook()
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.URL.Path == "/_kigumi/jwks" {
		json.NewEncoder(w).Encode(f.jwks)
		return
	}
	if r.URL.Path != "/_kigumi/cap/permission.v1/authorize" || r.Method != "POST" {
		http.NotFound(w, r)
		return
	}
	f.badToken = f.badToken || r.Header.Get("Authorization") != "Bearer "+testToken
	f.calls++
	f.idents = append(f.idents, r.Header.Get("X-Kigumi-Identity"))
	var req struct {
		Checks []map[string]any `json:"checks"`
	}
	json.NewDecoder(r.Body).Decode(&req)
	f.chunks = append(f.chunks, len(req.Checks))
	for _, c := range req.Checks {
		f.perms = append(f.perms, c["permission"].(string))
	}
	time.Sleep(f.delay)
	if f.failIf != nil && slices.ContainsFunc(req.Checks, f.failIf) {
		w.WriteHeader(http.StatusServiceUnavailable)
		w.Write([]byte(`{"error":{"code":"provider_unavailable","message":"x"}}`))
		return
	}
	if f.raw != 0 {
		w.WriteHeader(f.raw)
		w.Write([]byte(f.body))
		return
	}
	if f.status == 404 {
		w.WriteHeader(404)
		w.Write([]byte(`{"error":{"code":"capability_not_found","message":"x"}}`))
		return
	}
	if f.status != 0 {
		w.WriteHeader(f.status)
		w.Write([]byte(`{"error":{"code":"provider_unavailable","message":"x"}}`))
		return
	}
	if f.body != "" {
		w.Write([]byte(f.body))
		return
	}
	results := make([]map[string]any, len(req.Checks))
	for i, c := range req.Checks {
		if f.seen != nil {
			f.seen(c)
		}
		results[i] = map[string]any{"allow": f.deny == nil || !f.deny(c), "reason": "test"}
	}
	out := map[string]any{"results": results}
	maps.Copy(out, f.about)
	json.NewEncoder(w).Encode(out)
}

func (f *fakeCore) stats() (calls int, chunks []int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls, append([]int(nil), f.chunks...)
}

func refOf(c map[string]any) string {
	r, _ := c["resource"].(map[string]any)
	s, _ := r["ref"].(string)
	return s
}

// denyRefs denies the entity.read checks for the given refs.
func denyRefs(refs ...string) func(map[string]any) bool {
	return func(c map[string]any) bool {
		for _, r := range refs {
			if refOf(c) == r {
				return true
			}
		}
		return false
	}
}

func authzServer(t *testing.T, doc string, extra string) (*server, *fakeCore) {
	t.Helper()
	s, _ := newTestServer(t)
	f := newFakeCore(t)
	s.core = f.srv.URL
	root := t.TempDir()
	writeFile(t, root, "all.yaml", doc)
	configure(t, s, root, extra)
	return s, f
}

const userHdr = "X-Kigumi-Identity"

func userCall(s *server, path string) *httptest.ResponseRecorder {
	return call(s, "GET", path, "", testToken, userHdr, "tok.en.sig")
}

// unprovidedCall is userCall when s knows there is no permission provider.
func unprovidedCall(s *server, path string) *httptest.ResponseRecorder {
	return call(s, "GET", path, "", testToken, userHdr, "tok.en.sig", plugintest.NoPermissionProvider, "true")
}

func TestAuthzNoProviderUnfilteredAndCached(t *testing.T) {
	s, f := authzServer(t, authzFixture, "")
	f.status = 404
	for i := 0; i < 3; i++ {
		rec := unprovidedCall(s, "/_kigumi/cap/catalog.v1/entities")
		var l listResp
		json.Unmarshal(rec.Body.Bytes(), &l)
		if rec.Code != 200 || l.Total != 4 {
			t.Fatalf("%d %s", rec.Code, rec.Body)
		}
	}
	if n, _ := f.stats(); n != 1 {
		t.Fatalf("404 not cached: %d calls", n)
	}
	// A config push asks again.
	applyAndWait(t, s, `{}`)
	userCall(s, "/_kigumi/cap/catalog.v1/entities")
	if n, _ := f.stats(); n != 2 {
		t.Fatalf("%d calls after config push", n)
	}
}

func TestAuthzNoCoreURLIsUnfiltered(t *testing.T) {
	s, f := authzServer(t, authzFixture, "")
	s.core = ""
	rec := unprovidedCall(s, "/_kigumi/cap/catalog.v1/entities")
	if rec.Code != 200 {
		t.Fatal(rec.Code)
	}
	if n, _ := f.stats(); n != 0 {
		t.Fatal("core called")
	}
}

func TestAuthzListHidesDeniedWithTotalAndPaging(t *testing.T) {
	s, f := authzServer(t, authzFixture, "")
	f.deny = denyRefs("group:default/g2")
	rec := userCall(s, "/_kigumi/cap/catalog.v1/entities?limit=2&offset=1")
	var l listResp
	json.Unmarshal(rec.Body.Bytes(), &l)
	if rec.Code != 200 || l.Total != 3 || strings.Join(itemRefs(l), ",") != "group:default/g3,group:default/g4" {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.badToken || f.idents[0] != "tok.en.sig" || f.perms[0] != "catalog.entity.read" {
		t.Fatalf("bad call: %v %v %v", f.badToken, f.idents, f.perms)
	}
}

func TestAuthzSendsFullEntityAsAttributes(t *testing.T) {
	s, f := authzServer(t, authzFixture, "")
	var got map[string]any
	f.deny = func(c map[string]any) bool {
		got = c
		return false
	}
	userCall(s, "/_kigumi/cap/catalog.v1/entities?q=g1")
	res := got["resource"].(map[string]any)
	attrs := res["attributes"].(map[string]any)
	if res["type"] != "catalog-entity" || res["ref"] != "group:default/g1" || attrs["kind"] != "Group" || attrs["metadata"].(map[string]any)["name"] != "g1" {
		t.Fatalf("%v", got)
	}
}

func TestAuthzSendsMetadataAccess(t *testing.T) {
	doc := "apiVersion: kigumi/v1\nkind: Component\nmetadata:\n  name: granted\n  access:\n    - role: handle\n      permissions: [catalog.entity.read]\nspec: {}\n"
	s, f := authzServer(t, doc, "")
	var got map[string]any
	f.deny = func(c map[string]any) bool {
		got = c
		return false
	}
	userCall(s, "/_kigumi/cap/catalog.v1/entities")
	md := got["resource"].(map[string]any)["attributes"].(map[string]any)["metadata"].(map[string]any)
	acc, _ := md["access"].([]any)
	if len(acc) != 1 || acc[0].(map[string]any)["role"] != "handle" {
		t.Fatalf("metadata = %v", md)
	}
}

func TestAuthzFilteredToEmptyIsEmptyArray(t *testing.T) {
	s, f := authzServer(t, authzFixture, "")
	f.deny = func(map[string]any) bool { return true }
	for _, path := range []string{"/_kigumi/cap/catalog.v1/entities", "/_kigumi/cap/catalog.v1/entities?offset=99"} {
		rec := userCall(s, path)
		if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"items":[]`) {
			t.Fatalf("%s: %d %s", path, rec.Code, rec.Body)
		}
	}
}

func TestAuthzGetDeniedIs404(t *testing.T) {
	s, f := authzServer(t, authzFixture, "")
	f.deny = denyRefs("group:default/g2")
	if rec := userCall(s, "/_kigumi/cap/catalog.v1/entities/group/default/g1"); rec.Code != 200 {
		t.Fatal(rec.Code)
	}
	rec := userCall(s, "/_kigumi/cap/catalog.v1/entities/group/default/g2")
	if rec.Code != 404 || !strings.Contains(rec.Body.String(), "entity_not_found") {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
}

// A full read is the entity as the catalog has it or a refusal, never the
// entity less what the caller may not read: a permission check on that could
// pass where it should not.
func TestAuthzFullRead(t *testing.T) {
	s, f := authzServer(t, searchFixture, "")
	const p = "/_kigumi/cap/catalog.v1/entities/component/default/payments"
	if rec := userCall(s, p+"?full=true"); rec.Code != 200 || !strings.Contains(rec.Body.String(), "team-a") {
		t.Fatalf("all readable: %d %s", rec.Code, rec.Body)
	}
	f.deny = denyRefs("group:default/team-a")
	if rec := userCall(s, p); rec.Code != 200 || strings.Contains(rec.Body.String(), "team-a") {
		t.Fatalf("plain read: %d %s", rec.Code, rec.Body)
	}
	if rec := userCall(s, p+"?full=true"); rec.Code != 403 || errorCode(rec) != "incomplete" {
		t.Fatalf("owner unreadable: %d %s", rec.Code, rec.Body)
	}
	// What may not be read at all is missing, full or not.
	f.deny = denyRefs("component:default/payments")
	if rec := userCall(s, p+"?full=true"); rec.Code != 404 {
		t.Fatalf("unreadable: %d %s", rec.Code, rec.Body)
	}
}

func TestAuthzSystemCallUnfiltered(t *testing.T) {
	s, f := authzServer(t, authzFixture, "")
	f.deny = func(map[string]any) bool { return true }
	for _, p := range []string{"/entities", "/entities/group/default/g1", "/problems"} {
		rec := call(s, "GET", "/_kigumi/cap/catalog.v1"+p, "", testToken, "X-Kigumi-Caller", "permission-rbac")
		if rec.Code != 200 {
			t.Fatalf("%s: %d", p, rec.Code)
		}
	}
	if n, _ := f.stats(); n != 0 {
		t.Fatalf("core called %d times for system calls", n)
	}
}

func TestAuthzProviderErrorsAre503(t *testing.T) {
	cases := map[string]func(f *fakeCore){
		"503":       func(f *fakeCore) { f.status = 503 },
		"500":       func(f *fakeCore) { f.status = 500 },
		"malformed": func(f *fakeCore) { f.body = `{nope` },
		"short":     func(f *fakeCore) { f.body = `{"results":[{"allow":true},{"allow":true}]}` },
		"no allow":  func(f *fakeCore) { f.body = `{"results":[{},{},{},{}]}` },
	}
	for name, setup := range cases {
		t.Run(name, func(t *testing.T) {
			s, f := authzServer(t, authzFixture, "")
			setup(f)
			for _, p := range []string{"/entities", "/entities/group/default/g1", "/problems"} {
				rec := userCall(s, "/_kigumi/cap/catalog.v1"+p)
				if rec.Code != 503 || !strings.Contains(rec.Body.String(), `"permission_unavailable"`) {
					t.Fatalf("%s: %d %s", p, rec.Code, rec.Body)
				}
			}
			rec := get(s, "/catalog/", userHdr, "a.b.c")
			if rec.Code != 503 || strings.Contains(rec.Body.String(), "g1") {
				t.Fatalf("ui: %d", rec.Code)
			}
		})
	}
}

func TestAuthzTimeout(t *testing.T) {
	s, f := authzServer(t, authzFixture, "")
	s.client.Timeout = 50 * time.Millisecond
	f.delay = 300 * time.Millisecond
	rec := userCall(s, "/_kigumi/cap/catalog.v1/entities")
	if rec.Code != 503 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
}

func TestAuthzChunking(t *testing.T) {
	var sb strings.Builder
	for i := 0; i < 2500; i++ {
		sb.WriteString("---\napiVersion: kigumi/v1\nkind: Group\nmetadata: {name: g" + itoa(i) + "}\nspec: {}\n")
	}
	s, f := authzServer(t, sb.String(), "")
	f.deny = func(c map[string]any) bool { return refOf(c) == "group:default/g0" }
	rec := userCall(s, "/_kigumi/cap/catalog.v1/entities?limit=1")
	var l listResp
	json.Unmarshal(rec.Body.Bytes(), &l)
	if rec.Code != 200 || l.Total != 2499 {
		t.Fatalf("%d total %d", rec.Code, l.Total)
	}
	// One first, to hear what the provider reads of an entity.
	_, chunks := f.stats()
	slices.Sort(chunks[1:]) // several are asked at once
	if !slices.Equal(chunks, []int{1, 500, 1000, 1000}) {
		t.Fatalf("chunks %v", chunks)
	}
}

// Problems are seen as the entities they are about: all with
// catalog.problems.read, else those of entities the user may read; one about
// no entity needs the permission.
func TestAuthzProblemsVisibility(t *testing.T) {
	doc := authzFixture + "---\napiVersion: kigumi/v1\nkind: Group\nmetadata: {name: g5}\nspec: {parent: nope}\n---\nnot: an entity\n"
	s, f := authzServer(t, doc, "")
	problems := func() []Problem {
		t.Helper()
		rec := userCall(s, "/_kigumi/cap/catalog.v1/problems")
		var out struct{ Items []Problem }
		if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &out) != nil {
			t.Fatalf("%d %s", rec.Code, rec.Body)
		}
		return out.Items
	}
	if ps := problems(); len(ps) != 3 {
		t.Fatalf("with catalog.problems.read: %+v", ps)
	}
	f.deny = func(c map[string]any) bool { return c["permission"] == "catalog.problems.read" }
	ps := problems()
	if len(ps) != 1 || ps[0].Entity != "group:default/g5" || !strings.Contains(ps[0].Message, "nope") {
		t.Fatalf("an entity's problems: %+v", ps)
	}
	body := get(s, "/catalog/problems", userHdr, "a.b.c").Body.String()
	if !strings.Contains(body, "nope") || strings.Contains(body, "missing apiVersion") {
		t.Errorf("page: %s", body)
	}
	f.deny = func(c map[string]any) bool {
		return c["permission"] == "catalog.problems.read" || refOf(c) == "group:default/g5"
	}
	if ps := problems(); len(ps) != 0 {
		t.Fatalf("an unreadable entity's problems: %+v", ps)
	}
	if rec := get(s, "/catalog/problems", userHdr, "a.b.c"); rec.Code != 200 || strings.Contains(rec.Body.String(), "nope") {
		t.Errorf("page %d", rec.Code)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if !slices.Contains(f.perms, "catalog.problems.read") {
		t.Fatal(f.perms)
	}
}

// An entity's page shows its problems.
func TestEntityProblemsBanner(t *testing.T) {
	doc := authzFixture + "---\napiVersion: kigumi/v1\nkind: Group\nmetadata: {name: g5}\nspec: {parent: nope}\n"
	s, f := authzServer(t, doc, "")
	f.deny = func(c map[string]any) bool { return c["permission"] == "catalog.problems.read" }
	for _, p := range []string{"/catalog/group/default/g5", "/catalog/group/default/g5/relations"} {
		if b := get(s, p, userHdr, "a.b.c").Body.String(); !strings.Contains(b, "⚠ 1 error about this entity") || !strings.Contains(b, "<code>spec.parent</code> refers to missing entity group:default/nope") {
			t.Errorf("%s: no banner", p)
		}
	}
	if b := get(s, "/catalog/group/default/g1", userHdr, "a.b.c").Body.String(); strings.Contains(b, "about this entity") {
		t.Error("banner on an entity without problems")
	}
}

func TestAuthzUI(t *testing.T) {
	s, f := authzServer(t, authzFixture, "")
	f.deny = denyRefs("group:default/g2")
	rec := get(s, "/catalog/", userHdr, "a.b.c")
	if rec.Code != 200 || strings.Contains(rec.Body.String(), ">g2<") || !strings.Contains(rec.Body.String(), ">g1<") {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if !strings.Contains(rec.Body.String(), "Group") {
		t.Fatal("kind counts missing")
	}
	if !strings.Contains(rec.Body.String(), "1–3 of 3") {
		t.Fatal("page count includes unreadable entities")
	}
	for _, p := range []string{"/catalog/group/default/g2", "/catalog/group/default/g2/source", "/catalog/group/default/g2/source?format=json&raw=1",
		"/catalog/group/default/g2/relations", "/catalog/group/default/g2/dependencies"} {
		if rec := get(s, p, userHdr, "a.b.c"); rec.Code != 404 || strings.Contains(rec.Body.String(), "g2") {
			t.Fatalf("%s: %d %s", p, rec.Code, rec.Body)
		}
	}
	if rec := get(s, "/catalog/group/default/g1", userHdr, "a.b.c"); rec.Code != 200 {
		t.Fatalf("detail %d", rec.Code)
	}
}

func TestExtraKinds(t *testing.T) {
	doc := authzFixture + `---
apiVersion: rbac.kigumi/v1
kind: RoleBinding
metadata: {name: dev-editors, namespace: kigumi-system}
spec: {role: editor, subjects: [group:default/g1]}
---
apiVersion: kigumi/v1
kind: Widget
metadata: {name: w}
spec: {}
`
	s, _ := newTestServer(t)
	root := t.TempDir()
	writeFile(t, root, "all.yaml", doc)
	configure(t, s, root, `,"extraKindSchemas":[`+jsonString("../permission-rbac/schemas")+`]`)

	rec := call(s, "GET", "/_kigumi/cap/catalog.v1/entities/rolebinding/kigumi-system/dev-editors", "", testToken)
	var e Entity
	json.Unmarshal(rec.Body.Bytes(), &e)
	if rec.Code != 200 || e.Kind != "RoleBinding" || e.Ref() != "rolebinding.rbac.kigumi:kigumi-system/dev-editors" {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if e.Spec["subjects"].([]any)[0] != "group:default/g1" {
		t.Fatalf("spec rewritten: %v", e.Spec)
	}
	for _, k := range []string{"kind=RoleBinding", "kind=rolebinding", "kind=rolebinding.rbac.kigumi"} {
		rec := call(s, "GET", "/_kigumi/cap/catalog.v1/entities?"+k, "", testToken)
		var l listResp
		json.Unmarshal(rec.Body.Bytes(), &l)
		if l.Total != 1 {
			t.Fatalf("%s: %s", k, rec.Body)
		}
	}
	// Kinds not listed are still unknown.
	rec = call(s, "GET", "/_kigumi/cap/catalog.v1/problems", "", testToken)
	if !strings.Contains(rec.Body.String(), `unknown kind \"Widget\"`) {
		t.Fatalf("%s", rec.Body)
	}
	if rec := get(s, "/catalog/rolebinding/kigumi-system/dev-editors"); rec.Code != 200 {
		t.Fatal(rec.Code)
	}
}

func TestExtraKindsConfigValidation(t *testing.T) {
	if _, err := parseConfig([]byte(`{"extraKinds":["Role"]}`)); err == nil {
		t.Error("extraKinds accepted: every kind that is not built in needs a schema")
	}
	c, err := parseConfig([]byte(`{}`))
	if err != nil || len(c.Kinds.Extra()) != 0 || c.Schema == nil {
		t.Fatal(err, c)
	}
}

func TestManifestOptionalPermission(t *testing.T) {
	s, _ := newTestServer(t)
	rec := call(s, "GET", "/_kigumi/manifest", "", testToken)
	var m map[string]any
	json.Unmarshal(rec.Body.Bytes(), &m)
	if o, _ := m["optional"].([]any); len(o) != 4 || o[0] != "permission.v1" || o[1] != "catalog-entity-ui.v1" || o[2] != "entity-validator.v1" || o[3] != "entity-defaults.v1" {
		t.Fatalf("%v", m["optional"])
	}
}

// fakeClock is a settable clock for the no-provider cache.
type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *fakeClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

func TestAuthzNoProviderExpiresAfterTTL(t *testing.T) {
	s, f := authzServer(t, authzFixture, "")
	clk := &fakeClock{t: time.Unix(1000, 0)}
	s.now = clk.now
	f.status = 404
	for i := 0; i < 3; i++ {
		clk.advance(time.Second / 4)
		if rec := unprovidedCall(s, "/_kigumi/cap/catalog.v1/entities"); rec.Code != 200 {
			t.Fatal(rec.Code)
		}
	}
	if n, _ := f.stats(); n != 1 {
		t.Fatalf("%d calls within %s, want 1", n, time.Second)
	}
	// A provider appears; the next call after the TTL notices.
	f.status = 0
	f.deny = denyRefs("group:default/g2")
	clk.advance(time.Second)
	rec := userCall(s, "/_kigumi/cap/catalog.v1/entities")
	var l listResp
	json.Unmarshal(rec.Body.Bytes(), &l)
	if n, _ := f.stats(); n != 2 || l.Total != 3 {
		t.Fatalf("%d calls, total %d: %s", n, l.Total, rec.Body)
	}
}

func TestAuthzInFlightNoProviderDoesNotOutliveConfigPush(t *testing.T) {
	s, f := authzServer(t, authzFixture, "")
	f.status = 404
	pushed := false
	f.hook = func() {
		if !pushed {
			pushed = true
			applyAndWait(t, s, `{}`) // lands while the 404 is on its way back
		}
	}
	if rec := userCall(s, "/_kigumi/cap/catalog.v1/entities"); rec.Code != 200 {
		t.Fatal(rec.Code)
	}
	userCall(s, "/_kigumi/cap/catalog.v1/entities")
	if n, _ := f.stats(); n != 2 {
		t.Fatalf("%d calls: stale 404 was cached across the config push", n)
	}
}

func TestAuthz404WithoutCodeIsAnError(t *testing.T) {
	s, f := authzServer(t, authzFixture, "")
	f.raw, f.body = 404, `{"error":{"code":"not_found","message":"x"}}`
	rec := userCall(s, "/_kigumi/cap/catalog.v1/entities")
	if rec.Code != 503 || !strings.Contains(rec.Body.String(), "permission_unavailable") {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	f.body = `not json`
	if rec := userCall(s, "/_kigumi/cap/catalog.v1/entities"); rec.Code != 503 {
		t.Fatalf("%d", rec.Code)
	}
}

func TestAuthzDenyInLaterChunks(t *testing.T) {
	var sb strings.Builder
	for i := 0; i < 2500; i++ {
		sb.WriteString("---\napiVersion: kigumi/v1\nkind: Group\nmetadata: {name: g" + itoa(i) + "}\nspec: {}\n")
	}
	s, f := authzServer(t, sb.String(), "")
	denied := map[string]bool{"group:default/g1500": true, "group:default/g2200": true}
	f.deny = func(c map[string]any) bool { return denied[refOf(c)] }
	seen := map[string]bool{}
	for off := 0; off < 2500; off += 1000 {
		rec := userCall(s, "/_kigumi/cap/catalog.v1/entities?limit=1000&offset="+itoa(off))
		var l listResp
		json.Unmarshal(rec.Body.Bytes(), &l)
		if rec.Code != 200 || l.Total != 2498 {
			t.Fatalf("%d total %d", rec.Code, l.Total)
		}
		for _, r := range itemRefs(l) {
			seen[r] = true
		}
	}
	if len(seen) != 2498 || seen["group:default/g1500"] || seen["group:default/g2200"] || !seen["group:default/g1499"] || !seen["group:default/g2201"] {
		t.Fatalf("%d distinct readable refs", len(seen))
	}
}

const relHideFixture = `apiVersion: kigumi/v1
kind: Group
metadata: {name: g1}
spec: {}
---
apiVersion: kigumi/v1
kind: Component
metadata: {name: c}
spec: {type: service, owner: g1, dependsOn: [ghost]}
`

func TestAuthzRelationsDoNotRevealUnreadable(t *testing.T) {
	s, f := authzServer(t, relHideFixture, "")
	f.deny = denyRefs("component:default/c")
	const c = "component:default/c"
	pages := func() map[string]string {
		return map[string]string{
			"get":    userCall(s, "/_kigumi/cap/catalog.v1/entities/group/default/g1").Body.String(),
			"list":   userCall(s, "/_kigumi/cap/catalog.v1/entities").Body.String(),
			"ui":     get(s, "/catalog/group/default/g1", userHdr, "a.b.c").Body.String(),
			"source": get(s, "/catalog/group/default/g1/source", userHdr, "a.b.c").Body.String(),
			"graph":  get(s, "/catalog/group/default/g1/relations", userHdr, "a.b.c").Body.String(),
			"graph2": get(s, "/catalog/group/default/g1/relations?depth=2", userHdr, "a.b.c").Body.String(),
			"raw":    get(s, "/catalog/group/default/g1/source?format=json&raw=1", userHdr, "a.b.c").Body.String(),
		}
	}
	for name, body := range pages() {
		if strings.Contains(body, c) || strings.Contains(body, "ownerOf") || !strings.Contains(body, "g1") {
			t.Fatalf("%s leaks or is empty: %s", name, body)
		}
	}
	// The shared index entry is untouched.
	if g := s.index().get("group:default/g1"); len(g.Relations) != 1 {
		t.Fatalf("index mutated: %v", g.Relations)
	}
	// Relations to refs that are not in the index stay.
	f.deny = nil
	rec := get(s, "/catalog/component/default/c", userHdr, "a.b.c")
	if !strings.Contains(rec.Body.String(), "component:default/ghost") {
		t.Fatalf("dangling ref dropped: %s", rec.Body)
	}
	f.deny = denyRefs("group:default/g1")
	rec = userCall(s, "/_kigumi/cap/catalog.v1/entities/component/default/c")
	var e Entity
	json.Unmarshal(rec.Body.Bytes(), &e)
	if len(e.Relations) != 1 || e.Relations[0].TargetRef != "component:default/ghost" {
		t.Fatalf("%s", rec.Body)
	}
	f.deny = nil
	for name, body := range pages() {
		if !strings.Contains(body, c) {
			t.Fatalf("%s lacks readable relation: %s", name, body)
		}
	}
	if !strings.Contains(get(s, "/catalog/group/default/g1", userHdr, "a.b.c").Body.String(), `href="/catalog/component/default/c"`) {
		t.Fatal("link missing")
	}
}

func TestAuthzMissingGetFailsLikeExistingOnOutage(t *testing.T) {
	s, f := authzServer(t, authzFixture, "")
	f.status = 503
	for _, p := range []string{"/entities/group/default/g1", "/entities/group/default/nope"} {
		if rec := userCall(s, "/_kigumi/cap/catalog.v1"+p); rec.Code != 503 {
			t.Fatalf("%s: %d", p, rec.Code)
		}
	}
	for _, p := range []string{"/catalog/group/default/g1", "/catalog/group/default/nope"} {
		if rec := get(s, p, userHdr, "a.b.c"); rec.Code != 503 {
			t.Fatalf("%s: %d", p, rec.Code)
		}
	}
	f.status = 0
	f.deny = func(map[string]any) bool { return true }
	if rec := userCall(s, "/_kigumi/cap/catalog.v1/entities/group/default/nope"); rec.Code != 404 {
		t.Fatalf("%d", rec.Code)
	}
}

func TestAuthzEmptyListFailsLikeNonEmptyOnOutage(t *testing.T) {
	s, f := authzServer(t, authzFixture, "")
	f.status = 503
	for _, q := range []string{"?kind=group", "?q=no-such-entity-anywhere"} {
		if rec := userCall(s, "/_kigumi/cap/catalog.v1/entities"+q); rec.Code != 503 {
			t.Fatalf("%s: %d", q, rec.Code)
		}
	}
	f.status = 0
	if rec := userCall(s, "/_kigumi/cap/catalog.v1/entities?q=no-such-entity-anywhere"); rec.Code != 200 {
		t.Fatalf("healthy empty list: %d", rec.Code)
	}
}

func TestAuthzUIProblemsLinkNeedsPermission(t *testing.T) {
	// One problem: a group whose parent does not exist.
	doc := authzFixture + "---\napiVersion: kigumi/v1\nkind: Group\nmetadata: {name: g5}\nspec: {parent: nope}\n"
	link := `href="/catalog/problems">⚠ 1 problem</a>`
	s, f := authzServer(t, doc, "")
	if !strings.Contains(get(s, "/catalog/", userHdr, "a.b.c").Body.String(), link) {
		t.Fatal("link missing when allowed")
	}
	// Only the entity list links to the problems page.
	for _, p := range []string{"/catalog/group/default/g1", "/catalog/group/default/nope", "/catalog/problems"} {
		if strings.Contains(get(s, p, userHdr, "a.b.c").Body.String(), `href="/catalog/problems"`) {
			t.Fatalf("%s links to problems", p)
		}
	}
	// Without catalog.problems.read, the problems of entities the user may
	// read count.
	f.deny = func(c map[string]any) bool { return c["permission"] == "catalog.problems.read" }
	if !strings.Contains(get(s, "/catalog/", userHdr, "a.b.c").Body.String(), link) {
		t.Fatal("link missing for the problems of a readable entity")
	}
	f.deny = func(c map[string]any) bool {
		return c["permission"] == "catalog.problems.read" || refOf(c) == "group:default/g5"
	}
	if strings.Contains(get(s, "/catalog/", userHdr, "a.b.c").Body.String(), "/catalog/problems") {
		t.Fatal("link shown when denied")
	}
	// Without a provider the link stays.
	s2, f2 := authzServer(t, doc, "")
	f2.status = 404
	if !strings.Contains(get(s2, "/catalog/", userHdr, "a.b.c").Body.String(), link) {
		t.Fatal("link missing without provider")
	}
	// No problems, no link.
	s3, _ := authzServer(t, authzFixture, "")
	if strings.Contains(get(s3, "/catalog/", userHdr, "a.b.c").Body.String(), "/catalog/problems") {
		t.Fatal("link shown with no problems")
	}
}

func TestAuthzUISearchAndKindFilterUnderDeny(t *testing.T) {
	s, f := authzServer(t, authzFixture+`---
apiVersion: kigumi/v1
kind: User
metadata: {name: alice}
spec: {}
`, "")
	f.deny = denyRefs("group:default/g2", "user:default/alice")
	for path, want := range map[string]string{
		"/catalog/?q=g":            ">g1<,>g3<,>g4<",
		"/catalog/?q=g2":           "No entities found",
		"/catalog/?kind=Group":     ">g1<,>g4<",
		"/catalog/?kind=User":      "No entities found",
		"/catalog/?kind=Group&q=2": "No entities found",
	} {
		body := get(s, path, userHdr, "a.b.c").Body.String()
		for _, w := range strings.Split(want, ",") {
			if !strings.Contains(body, w) {
				t.Fatalf("%s lacks %q: %s", path, w, body)
			}
		}
		if strings.Contains(body, ">g2<") || strings.Contains(body, ">alice<") {
			t.Fatalf("%s leaks a denied entity", path)
		}
	}
}

func TestAuthzDependenciesHideUnreadable(t *testing.T) {
	s, f := authzServer(t, relHideFixture+`---
apiVersion: kigumi/v1
kind: Component
metadata: {name: d}
spec: {type: service, dependsOn: [c]}
`, "")
	f.deny = denyRefs("component:default/c")
	body := get(s, "/catalog/component/default/d/dependencies", userHdr, "a.b.c").Body.String()
	if strings.Contains(body, `href="/catalog/component/default/c"`) || strings.Contains(body, "Depends on") ||
		!strings.Contains(body, "No dependencies.") {
		t.Fatalf("unreadable dependency shown: %s", body)
	}
	for _, p := range []string{"/catalog/component/default/d/relations", "/catalog/component/default/d/relations?depth=2"} {
		if strings.Contains(get(s, p, userHdr, "a.b.c").Body.String(), "component:default/c") {
			t.Fatalf("%s shows c", p)
		}
	}
	f.deny = nil
	if body := get(s, "/catalog/component/default/d/dependencies", userHdr, "a.b.c").Body.String(); !strings.Contains(body, `href="/catalog/component/default/c"`) {
		t.Fatal("readable dependency missing")
	}
}

func TestAuthzSpecRefsHideUnreadable(t *testing.T) {
	s, f := authzServer(t, relHideFixture+`---
apiVersion: kigumi/v1
kind: Component
metadata: {name: d}
spec: {type: service, owner: g1, dependsOn: [c, ghost]}
`, "")
	f.deny = denyRefs("component:default/c", "group:default/g1")
	surfaces := map[string]string{
		"get":      "/_kigumi/cap/catalog.v1/entities/component/default/d",
		"list":     "/_kigumi/cap/catalog.v1/entities",
		"overview": "/catalog/component/default/d",
		"source":   "/catalog/component/default/d/source",
		"raw":      "/catalog/component/default/d/source?format=json&raw=1",
	}
	for name, p := range surfaces {
		var body string
		if strings.HasPrefix(p, "/_kigumi") {
			body = userCall(s, p).Body.String()
		} else {
			body = get(s, p, userHdr, "a.b.c").Body.String()
		}
		if strings.Contains(body, "component:default/c") || strings.Contains(body, "group:default/g1") {
			t.Errorf("%s names an unreadable entity: %s", name, body)
		}
		if !strings.Contains(body, "component:default/ghost") {
			t.Errorf("%s dropped a ref that is not in the catalog: %s", name, body)
		}
	}
	var e Entity
	json.Unmarshal(userCall(s, surfaces["get"]).Body.Bytes(), &e)
	if _, ok := e.Spec["owner"]; ok || fmt.Sprint(e.Spec["dependsOn"]) != "[component:default/ghost]" || e.Spec["type"] != "service" {
		t.Errorf("spec = %v", e.Spec)
	}
	// The shared index entry is untouched, and readable refs come back.
	if d := s.index().get("component:default/d"); d.Spec["owner"] != "group:default/g1" || len(d.Spec["dependsOn"].([]any)) != 2 {
		t.Fatalf("index mutated: %v", d.Spec)
	}
	f.deny = nil
	json.Unmarshal(userCall(s, surfaces["get"]).Body.Bytes(), &e)
	if e.Spec["owner"] != "group:default/g1" || len(e.Spec["dependsOn"].([]any)) != 2 {
		t.Errorf("readable spec = %v", e.Spec)
	}
}

func TestAuthzUIListFiltersHideUnreadable(t *testing.T) {
	s, f := authzServer(t, `apiVersion: kigumi/v1
kind: Component
metadata: {name: pub, tags: [shared]}
spec: {type: service, lifecycle: production, owner: g1}
---
apiVersion: kigumi/v1
kind: Component
metadata: {name: mixed}
spec: {type: service, owner: g2}
---
apiVersion: kigumi/v1
kind: Component
metadata: {name: sec, namespace: hush, tags: [shared, covert]}
spec: {type: secret-type, lifecycle: sunset, owner: g1}
---
apiVersion: kigumi/v1
kind: Group
metadata: {name: g1}
---
apiVersion: kigumi/v1
kind: Group
metadata: {name: g2, title: Secret Team}
`, "")
	f.deny = denyRefs("component:hush/sec", "group:default/g2")
	body := get(s, "/catalog/", userHdr, "a.b.c").Body.String()
	for _, w := range []string{
		`<option value="component">Component (2)</option>`, `<option value="group">Group (1)</option>`,
		`<option value="service">service (2)</option>`, `<option value="production">production (1)</option>`,
		`<option value="shared">shared (1)</option>`, `<option value="group:default/g1">g1 (1)</option>`,
	} {
		if !strings.Contains(body, w) {
			t.Errorf("missing %q", w)
		}
	}
	// Values only an unreadable entity has, the unreadable owner, and the
	// second namespace (only the unreadable entity is in it) are not offered.
	for _, bad := range []string{"secret-type", "sunset", "covert", "g2", "Secret Team", `name="namespace"`, "hush"} {
		if strings.Contains(body, bad) {
			t.Errorf("leaks %q", bad)
		}
	}
	// Filtering by the unreadable owner finds nothing, and does not name it.
	body = get(s, "/catalog/?owner=group:default/g2", userHdr, "a.b.c").Body.String()
	if !strings.Contains(body, "No entities found") || strings.Contains(body, ">mixed<") || strings.Contains(body, "Secret Team") {
		t.Errorf("owner g2: %s", body)
	}
	body = get(s, "/catalog/?type=secret-type", userHdr, "a.b.c").Body.String()
	if !strings.Contains(body, "No entities found") || !strings.Contains(body, `<option value="secret-type" selected>secret-type (0)</option>`) {
		t.Errorf("type secret-type: %s", body)
	}
}

func TestAuthzAPIOwnerFilterHidesUnreadableOwner(t *testing.T) {
	s, f := authzServer(t, relHideFixture, "")
	const q = "/_kigumi/cap/catalog.v1/entities?owner=group:default/g1"
	f.deny = denyRefs("group:default/g1")
	if body := userCall(s, q).Body.String(); !strings.Contains(body, `"total":0`) || strings.Contains(body, "component:default/c") {
		t.Fatalf("owner filter reveals what an unreadable group owns: %s", body)
	}
	f.deny = nil
	if body := userCall(s, q).Body.String(); !strings.Contains(body, `"total":1`) {
		t.Fatalf("readable owner: %s", body)
	}
}

// A problem links its rule only when the user may read the rule, on the
// entity's page and the Problems page alike.
func TestProblemRuleLinkAuthz(t *testing.T) {
	s, _ := newTestServer(t)
	f := newFakeCore(t)
	s.core = f.srv.URL
	coreOf(s).setValidator("rules", &testValidator{kinds: []string{"group"}, check: func(_ string, e map[string]any) []map[string]string {
		if e["metadata"].(map[string]any)["name"] != "g1" {
			return nil
		}
		return []map[string]string{{"severity": "warning", "message": "m", "rule": "group:default/g2"}}
	}})
	root := t.TempDir()
	writeFile(t, root, "all.yaml", authzFixture)
	configure(t, s, root, "")
	eventually(t, "validation", func() bool { return strings.Contains(problemsJSON(t, s), `"rule":"group:default/g2"`) })
	link := `rule <a href="/catalog/group/default/g2">Group default/g2</a>`
	for _, p := range []string{"/catalog/group/default/g1", "/catalog/problems"} {
		if b := get(s, p, userHdr, "a.b.c").Body.String(); !strings.Contains(b, link) {
			t.Errorf("%s: no rule link in\n%s", p, b)
		}
	}
	f.deny = denyRefs("group:default/g2")
	for _, p := range []string{"/catalog/group/default/g1", "/catalog/problems"} {
		if b := get(s, p, userHdr, "a.b.c").Body.String(); strings.Contains(b, link) || !strings.Contains(b, "rule Group default/g2") {
			t.Errorf("%s: rule the user may not read: %s", p, b)
		}
	}
}
