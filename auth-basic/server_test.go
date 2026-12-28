package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"

	records "kigumi.sadman.xyz/kigumi-plugins/sdk/go/store"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/buildinfo"
)

const testToken = "tok-123"

type testEnv struct {
	t   *testing.T
	s   *server
	now time.Time
}

// newTestEnv returns a configured server with user alice (password "wonderland1", group dev).
func newTestEnv(t *testing.T) *testEnv {
	t.Helper()
	env := newUnconfiguredEnv(t)
	if err := env.s.applyConfig([]byte(`{}`)); err != nil {
		t.Fatal(err)
	}
	return env
}

func testDB(t testing.TB, dir string) *records.DB {
	t.Helper()
	db, err := records.Open(context.Background(), records.Options{DataDir: dir, Migrations: migrations})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

func newUnconfiguredEnv(t *testing.T) *testEnv {
	t.Helper()
	hash, err := bcrypt.GenerateFromPassword([]byte("wonderland1"), bcryptCost)
	if err != nil {
		t.Fatal(err)
	}
	s, err := newServer(testToken, testDB(t, t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.store.add(t.Context(), User{Username: "alice", PasswordHash: string(hash), Groups: []string{"dev"}, CreatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	env := &testEnv{t: t, s: s, now: time.Unix(1_700_000_000, 0)}
	clock := func() time.Time { return env.now }
	s.users.failures.SetNow(clock)
	s.addresses.failures.SetNow(clock)
	return env
}

func (e *testEnv) do(method, path, body string, hdr map[string]string) *httptest.ResponseRecorder {
	e.t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+testToken)
	for k, v := range hdr {
		if v == "" {
			req.Header.Del(k)
		} else {
			req.Header.Set(k, v)
		}
	}
	rec := httptest.NewRecorder()
	contracts.Handler(e.s).ServeHTTP(rec, req)
	return rec
}

func TestTokenRequiredOnEveryPath(t *testing.T) {
	env := newTestEnv(t)
	paths := []struct{ method, path string }{
		{"GET", "/_kigumi/manifest"},
		{"GET", "/_kigumi/health"},
		{"PUT", "/_kigumi/config"},
		{"POST", "/_kigumi/cap/auth.v1/authenticate"},
		{"POST", "/_kigumi/cap/auth.v1/session"},
		{"POST", "/_kigumi/cap/auth.v1/user"},
		{"GET", "/auth/login"},
		{"POST", "/auth/login"},
		{"GET", "/auth/anything"},
		{"GET", "/"},
	}
	for _, p := range paths {
		for name, auth := range map[string]string{"missing": "", "wrong": "Bearer nope", "basic scheme": "Basic " + testToken, "prefix only": "Bearer tok-12", "longer": "Bearer tok-1234"} {
			rec := env.do(p.method, p.path, `{}`, map[string]string{"Authorization": auth})
			if rec.Code != http.StatusUnauthorized {
				t.Errorf("%s %s (%s token): got %d", p.method, p.path, name, rec.Code)
			}
		}
	}
	if rec := env.do("GET", "/_kigumi/manifest", "", nil); rec.Code != 200 {
		t.Fatalf("valid token rejected: %d", rec.Code)
	}
}

func TestManifest(t *testing.T) {
	env := newUnconfiguredEnv(t)
	rec := env.do("GET", "/_kigumi/manifest", "", nil)
	if rec.Code != 200 || !strings.HasPrefix(rec.Header().Get("Content-Type"), "application/json") {
		t.Fatalf("%d %v", rec.Code, rec.Header())
	}
	var m map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &m); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{"apiVersion": "kigumi/v1", "name": "auth-basic", "version": buildinfo.Version(), "mount": "/auth"}
	for k, v := range want {
		if m[k] != v {
			t.Errorf("%s = %v", k, m[k])
		}
	}
	if p, _ := m["provides"].([]any); len(p) != 1 || p[0] != "auth.v1" {
		t.Errorf("provides %v", m["provides"])
	}
	if rt, _ := m["runtime"].(map[string]any); rt["localFs"] != true {
		t.Errorf("runtime %v", m["runtime"])
	}
	ui, _ := m["ui"].(map[string]any)
	if ui["entry"] != "/login" || ui["nav"] != nil || ui["logout"] != nil {
		t.Errorf("ui %v", m["ui"])
	}
	if m["description"] == "" || m["description"] == nil {
		t.Error("description missing")
	}
	schema, _ := m["configSchema"].(map[string]any)
	if schema["additionalProperties"] != false {
		t.Errorf("schema %v", schema)
	}
	props, _ := schema["properties"].(map[string]any)
	ttl, _ := props["sessionTTL"].(map[string]any)
	label, _ := props["label"].(map[string]any)
	if ttl["type"] != "string" || ttl["default"] != "12h" || len(props) != 4 {
		t.Errorf("props %v", props)
	}
	if label["type"] != "string" || label["default"] != "Username and password" || label["maxLength"] != float64(64) {
		t.Errorf("label schema %v", label)
	}
	auth, _ := m["auth"].(map[string]any)
	if auth["label"] != "Username and password" || auth["anonymous"] != false || auth["cookies"] != nil || auth["sessions"] != "core" || auth["revalidate"] != "15s" {
		t.Errorf("auth %v", m["auth"])
	}
}

// The manifest's auth.label follows the applied config, so a label from
// KIGUMI_CONFIG is what core reads.
func TestManifestLabelFromConfig(t *testing.T) {
	env := newUnconfiguredEnv(t)
	if err := env.s.applyConfig([]byte(`{"label":"Staff password"}`)); err != nil {
		t.Fatal(err)
	}
	var m struct {
		Auth struct{ Label string } `json:"auth"`
	}
	if err := json.Unmarshal(env.do("GET", "/_kigumi/manifest", "", nil).Body.Bytes(), &m); err != nil {
		t.Fatal(err)
	}
	if m.Auth.Label != "Staff password" {
		t.Fatalf("label %q", m.Auth.Label)
	}
}

func TestManifestIconFromConfig(t *testing.T) {
	env := newUnconfiguredEnv(t)
	if body := env.do("GET", "/_kigumi/manifest", "", nil).Body.String(); !strings.Contains(body, `"icon":"lock"`) {
		t.Fatalf("default icon: %s", body)
	}
	if err := env.s.applyConfig([]byte(`{"icon":"shield"}`)); err != nil {
		t.Fatal(err)
	}
	if body := env.do("GET", "/_kigumi/manifest", "", nil).Body.String(); !strings.Contains(body, `"icon":"shield"`) {
		t.Fatalf("configured icon: %s", body)
	}
	if err := env.s.applyConfig([]byte(`{"icon":"nope"}`)); err == nil {
		t.Fatal("unknown icon accepted")
	}
}

func TestHealthAndConfig(t *testing.T) {
	env := newUnconfiguredEnv(t)
	if rec := env.do("GET", "/_kigumi/health", "", nil); rec.Code != 503 {
		t.Fatalf("health before config: %d", rec.Code)
	}
	for _, bad := range []string{`{"sessionTTL":"soon"}`, `{"sessionTTL":"-1h"}`, `{"sessionTTL":"0s"}`, `{"sessionTTL":12}`, `{"secureCookie":true}`, `{"label":""}`, `{"label":"` + strings.Repeat("x", 65) + `"}`, `{"label":5}`, `{"users":[]}`, `not json`, `[]`, ``} {
		if rec := env.do("PUT", "/_kigumi/config", bad, nil); rec.Code != 400 {
			t.Errorf("config %q: %d", bad, rec.Code)
		}
	}
	if rec := env.do("GET", "/_kigumi/health", "", nil); rec.Code != 503 {
		t.Fatalf("invalid config made it ready: %d", rec.Code)
	}
	if rec := env.do("PUT", "/_kigumi/config", `{"sessionTTL":"2h"}`, nil); rec.Code != 204 {
		t.Fatalf("valid config: %d", rec.Code)
	}
	if rec := env.do("GET", "/_kigumi/health", "", nil); rec.Code != 200 {
		t.Fatalf("health after config: %d", rec.Code)
	}
	// A rejected update does not disturb the applied config.
	env.do("PUT", "/_kigumi/config", `{"sessionTTL":"x"}`, nil)
	if env.s.config().SessionTTL != 2*time.Hour {
		t.Fatalf("config %+v", env.s.config())
	}
	// Defaults.
	if err := env.s.applyConfig([]byte(`{}`)); err != nil {
		t.Fatal(err)
	}
	if c := env.s.config(); c.SessionTTL != 12*time.Hour || c.Label != "Username and password" {
		t.Fatalf("defaults %+v", c)
	}
}

func TestNotConfiguredReturns503(t *testing.T) {
	env := newUnconfiguredEnv(t)
	if rec := env.do("POST", "/_kigumi/cap/auth.v1/authenticate", `{}`, nil); rec.Code != 503 {
		t.Errorf("authenticate: %d", rec.Code)
	}
	if rec := env.do("POST", "/auth/login", "username=alice&password=wonderland1", map[string]string{"Content-Type": "application/x-www-form-urlencoded"}); rec.Code != 503 {
		t.Errorf("login: %d", rec.Code)
	}
}

func authBody(headers map[string][]string) string {
	b, _ := json.Marshal(map[string]any{"method": "GET", "path": "/catalog", "host": "x", "headers": headers})
	return string(b)
}

func basic(user, pass string) string {
	r := http.Request{Header: http.Header{}}
	r.SetBasicAuth(user, pass)
	return r.Header.Get("Authorization")
}

type identityResp struct {
	Identity *struct {
		Sub    string   `json:"sub"`
		Groups []string `json:"groups"`
	} `json:"identity"`
}

func (e *testEnv) authenticate(headers map[string][]string) (int, identityResp, string) {
	e.t.Helper()
	rec := e.do("POST", "/_kigumi/cap/auth.v1/authenticate", authBody(headers), nil)
	var r identityResp
	if rec.Code == 200 {
		if err := json.Unmarshal(rec.Body.Bytes(), &r); err != nil {
			e.t.Fatal(err)
		}
	}
	return rec.Code, r, rec.Body.String()
}

func TestAuthenticateNobody(t *testing.T) {
	env := newTestEnv(t)
	code, r, raw := env.authenticate(nil)
	if code != 200 || r.Identity != nil || !strings.Contains(raw, `"identity":null`) {
		t.Fatalf("%d %s", code, raw)
	}
	code, r, _ = env.authenticate(map[string][]string{"Cookie": {"kigumi_session=junk"}, "Authorization": {"Bearer abc"}})
	if code != 200 || r.Identity != nil {
		t.Fatalf("%d %+v", code, r)
	}
}

func TestAuthenticateBadBody(t *testing.T) {
	env := newTestEnv(t)
	for _, b := range []string{``, `[]`, `"x"`, `null`, `{bad`, `5`} {
		if rec := env.do("POST", "/_kigumi/cap/auth.v1/authenticate", b, nil); rec.Code != 400 {
			t.Errorf("body %q: %d", b, rec.Code)
		}
	}
}

func TestAuthenticateBasic(t *testing.T) {
	env := newTestEnv(t)
	code, r, raw := env.authenticate(map[string][]string{"Authorization": {basic("Alice", "wonderland1")}})
	if code != 200 || r.Identity == nil || r.Identity.Sub != "alice" || len(r.Identity.Groups) != 1 || r.Identity.Groups[0] != "dev" {
		t.Fatalf("%d %s", code, raw)
	}
}

func TestAuthenticateBasicWrongPassword(t *testing.T) {
	env := newTestEnv(t)
	for _, h := range []string{basic("alice", "wrong-password"), basic("nobody", "wonderland1"), "Basic !!!", "Basic", "Bearer x"} {
		code, r, _ := env.authenticate(map[string][]string{"Authorization": {h}})
		if code != 200 || r.Identity != nil {
			t.Errorf("%q: %d %+v", h, code, r)
		}
	}
}

func TestAuthenticateBasicLockout(t *testing.T) {
	env := newTestEnv(t)
	for i := 0; i < 5; i++ {
		env.authenticate(map[string][]string{"Authorization": {basic("alice", "bad-password")}})
	}
	_, r, _ := env.authenticate(map[string][]string{"Authorization": {basic("alice", "wonderland1")}})
	if r.Identity != nil {
		t.Fatal("correct password accepted while locked")
	}
	env.now = env.now.Add(61 * time.Second)
	_, r, _ = env.authenticate(map[string][]string{"Authorization": {basic("alice", "wonderland1")}})
	if r.Identity == nil {
		t.Fatal("still locked after a minute")
	}
}

// session asks the server's session check about alice's session made with
// password hash hash.
func (e *testEnv) session(sub, externalID string) (int, string) {
	e.t.Helper()
	b, _ := json.Marshal(map[string]string{"sub": sub, "externalId": externalID})
	rec := e.do("POST", "/_kigumi/cap/auth.v1/session", string(b), nil)
	return rec.Code, strings.TrimSpace(rec.Body.String())
}

func (e *testEnv) aliceFingerprint() string {
	e.t.Helper()
	u, _, err := e.s.store.lookup(e.t.Context(), "alice")
	if err != nil {
		e.t.Fatal(err)
	}
	fp, err := e.s.store.fingerprintOf(e.t.Context(), &u)
	if err != nil {
		e.t.Fatal(err)
	}
	return fp
}

func TestSessionCheck(t *testing.T) {
	env := newTestEnv(t)
	fp := env.aliceFingerprint()
	if code, body := env.session("user:default/alice", fp); code != 200 || body != `{"identity":{"sub":"alice","groups":["dev"]}}` {
		t.Fatalf("%d %s", code, body)
	}
	for _, c := range []struct{ sub, ext string }{
		{"user:default/alice", ""},
		{"user:default/alice", "other"},
		{"user:other/alice", fp},
		{"alice", fp},
		{"user:default/bob", fp},
	} {
		if code, body := env.session(c.sub, c.ext); code != 200 || body != `{"identity":null}` {
			t.Errorf("%+v: %d %s", c, code, body)
		}
	}
	if rec := env.do("POST", "/_kigumi/cap/auth.v1/session", `[]`, nil); rec.Code != 400 {
		t.Errorf("bad body: %d", rec.Code)
	}
	if rec := newUnconfiguredEnv(t).do("POST", "/_kigumi/cap/auth.v1/session", `{}`, nil); rec.Code != 503 {
		t.Errorf("before config: %d", rec.Code)
	}
}

func TestUserLookup(t *testing.T) {
	env := newTestEnv(t)
	ask := func(sub string) (int, string) {
		b, _ := json.Marshal(map[string]string{"sub": sub})
		rec := env.do("POST", "/_kigumi/cap/auth.v1/user", string(b), nil)
		return rec.Code, strings.TrimSpace(rec.Body.String())
	}
	if code, body := ask("user:default/alice"); code != 200 || body != `{"identity":{"sub":"alice","groups":["dev"]}}` {
		t.Fatalf("%d %s", code, body)
	}
	for _, sub := range []string{"user:default/nobody", "user:other/alice", "alice", ""} {
		if code, body := ask(sub); code != 200 || body != `{"identity":null}` {
			t.Errorf("%q: %d %s", sub, code, body)
		}
	}
	if rec := env.do("POST", "/_kigumi/cap/auth.v1/user", `[]`, nil); rec.Code != 400 {
		t.Errorf("bad body: %d", rec.Code)
	}
	if rec := newUnconfiguredEnv(t).do("POST", "/_kigumi/cap/auth.v1/user", `{}`, nil); rec.Code != 503 {
		t.Errorf("before config: %d", rec.Code)
	}
}

func TestSessionCheckTracksGroups(t *testing.T) {
	env := newTestEnv(t)
	fp := env.aliceFingerprint()
	if err := env.s.store.setGroups(t.Context(), "alice", nil); err != nil {
		t.Fatal(err)
	}
	if _, body := env.session("user:default/alice", fp); body != `{"identity":{"sub":"alice"}}` {
		t.Fatalf("%s", body)
	}
}

func TestSessionCheckEndsWithUser(t *testing.T) {
	env := newTestEnv(t)
	fp := env.aliceFingerprint()
	if err := env.s.store.remove(t.Context(), "alice"); err != nil {
		t.Fatal(err)
	}
	if _, body := env.session("user:default/alice", fp); body != `{"identity":null}` {
		t.Fatalf("removed user: %s", body)
	}
}

func TestSessionCheckEndsWithPassword(t *testing.T) {
	env := newTestEnv(t)
	fp := env.aliceFingerprint()
	hash, err := bcrypt.GenerateFromPassword([]byte("new-password1"), bcryptCost)
	if err != nil {
		t.Fatal(err)
	}
	if err := env.s.store.setPassword(t.Context(), "alice", string(hash)); err != nil {
		t.Fatal(err)
	}
	if _, body := env.session("user:default/alice", fp); body != `{"identity":null}` {
		t.Fatalf("after a password change: %s", body)
	}
}

// Browsers sign in through core: a cookie means nothing to authenticate.
func TestAuthenticateIgnoresCookies(t *testing.T) {
	env := newTestEnv(t)
	if _, r, _ := env.authenticate(map[string][]string{"Cookie": {"kigumi_session=x; kigumi_sid=y"}}); r.Identity != nil {
		t.Fatal("a cookie signed in")
	}
}

// Signing everyone out ends sessions made before it, at once.
func TestSignOut(t *testing.T) {
	env := newTestEnv(t)
	fp := env.aliceFingerprint()
	if err := env.s.store.signOut(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, body := env.session("user:default/alice", fp); body != `{"identity":null}` {
		t.Errorf("still signed in: %s", body)
	}
	if _, body := env.session("user:default/alice", env.aliceFingerprint()); body == `{"identity":null}` {
		t.Error("a session made since is not taken")
	}
}

// With the database away, core hears 503 and refuses the request: nobody is
// taken for a guest, no session ends, and no failure counts.
func TestStoreDown(t *testing.T) {
	db, err := records.Open(t.Context(), records.Options{URL: "postgres://127.0.0.1:1/none", Migrations: migrations})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	s, err := newServer(testToken, db)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.applyConfig([]byte(`{}`)); err != nil {
		t.Fatal(err)
	}
	env := &testEnv{t: t, s: s, now: time.Unix(1_700_000_000, 0)}
	for path, body := range map[string]string{
		"authenticate": `{"headers":{"Authorization":["` + basic("alice", "wonderland1") + `"]}}`,
		"session":      `{"sub":"user:default/alice","externalId":"x"}`,
		"user":         `{"sub":"user:default/alice"}`,
	} {
		if rec := env.do("POST", "/_kigumi/cap/auth.v1/"+path, body, nil); rec.Code != 503 || !strings.Contains(rec.Body.String(), "store_unavailable") {
			t.Errorf("%s: %d %s", path, rec.Code, rec.Body)
		}
	}
	if rec := env.login("alice", "wonderland1", "L1", nil); rec.Code != 503 || !strings.Contains(rec.Body.String(), "Sign-in is unavailable") {
		t.Errorf("form: %d %s", rec.Code, rec.Body)
	}
}
