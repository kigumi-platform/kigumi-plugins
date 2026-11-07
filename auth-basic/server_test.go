package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"
)

const testToken = "tok-123"

type testEnv struct {
	t   *testing.T
	s   *server
	dir string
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

func newUnconfiguredEnv(t *testing.T) *testEnv {
	t.Helper()
	dir := t.TempDir()
	hash, err := bcrypt.GenerateFromPassword([]byte("wonderland1"), bcryptCost)
	if err != nil {
		t.Fatal(err)
	}
	err = updateUsers(dir, func(f *userFile) error {
		f.Users = append(f.Users, User{Username: "alice", PasswordHash: string(hash), Groups: []string{"dev"}, CreatedAt: time.Now()})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	s, err := newServer(testToken, dir)
	if err != nil {
		t.Fatal(err)
	}
	env := &testEnv{t: t, s: s, dir: dir, now: time.Unix(1_700_000_000, 0)}
	clock := func() time.Time { return env.now }
	s.signer.now = clock
	s.limiter.now = clock
	s.store.now = clock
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
	e.s.ServeHTTP(rec, req)
	apiSpec.Record(req, rec)
	return rec
}

func TestTokenRequiredOnEveryPath(t *testing.T) {
	env := newTestEnv(t)
	paths := []struct{ method, path string }{
		{"GET", "/_kigumi/manifest"},
		{"GET", "/_kigumi/health"},
		{"PUT", "/_kigumi/config"},
		{"POST", "/_kigumi/cap/auth.v1/authenticate"},
		{"GET", "/auth/login"},
		{"POST", "/auth/login"},
		{"POST", "/auth/logout"},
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
	want := map[string]any{"apiVersion": "kigumi/v1", "name": "auth-basic", "version": "0.1.0", "mount": "/auth"}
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
	if ui["entry"] != "/login" || ui["nav"] != nil || ui["logout"] != "/logout" {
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
	sec, _ := props["secureCookie"].(map[string]any)
	label, _ := props["label"].(map[string]any)
	if ttl["type"] != "string" || ttl["default"] != "12h" || sec["type"] != "boolean" || sec["default"] != false || len(props) != 4 {
		t.Errorf("props %v", props)
	}
	if label["type"] != "string" || label["default"] != "Username and password" || label["maxLength"] != float64(64) {
		t.Errorf("label schema %v", label)
	}
	auth, _ := m["auth"].(map[string]any)
	cookies, _ := auth["cookies"].([]any)
	if auth["label"] != "Username and password" || auth["anonymous"] != false || len(cookies) != 1 || cookies[0] != "kigumi_session" {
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
	for _, bad := range []string{`{"sessionTTL":"soon"}`, `{"sessionTTL":"-1h"}`, `{"sessionTTL":"0s"}`, `{"sessionTTL":12}`, `{"secureCookie":"yes"}`, `{"label":""}`, `{"label":"` + strings.Repeat("x", 65) + `"}`, `{"label":5}`, `{"users":[]}`, `not json`, `[]`, ``} {
		if rec := env.do("PUT", "/_kigumi/config", bad, nil); rec.Code != 400 {
			t.Errorf("config %q: %d", bad, rec.Code)
		}
	}
	if rec := env.do("GET", "/_kigumi/health", "", nil); rec.Code != 503 {
		t.Fatalf("invalid config made it ready: %d", rec.Code)
	}
	if rec := env.do("PUT", "/_kigumi/config", `{"sessionTTL":"2h","secureCookie":true}`, nil); rec.Code != 204 {
		t.Fatalf("valid config: %d", rec.Code)
	}
	if rec := env.do("GET", "/_kigumi/health", "", nil); rec.Code != 200 {
		t.Fatalf("health after config: %d", rec.Code)
	}
	// A rejected update does not disturb the applied config.
	env.do("PUT", "/_kigumi/config", `{"sessionTTL":"x"}`, nil)
	if env.s.config().SessionTTL != 2*time.Hour || !env.s.config().SecureCookie {
		t.Fatalf("config %+v", env.s.config())
	}
	// Defaults.
	if err := env.s.applyConfig([]byte(`{}`)); err != nil {
		t.Fatal(err)
	}
	if c := env.s.config(); c.SessionTTL != 12*time.Hour || c.SecureCookie || c.Label != "Username and password" {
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

func (e *testEnv) loginCookie() string {
	e.t.Helper()
	rec := e.do("POST", "/auth/login", url.Values{"username": {"alice"}, "password": {"wonderland1"}}.Encode(), map[string]string{"Content-Type": "application/x-www-form-urlencoded"})
	if rec.Code != 303 {
		e.t.Fatalf("login %d", rec.Code)
	}
	for _, c := range rec.Result().Cookies() {
		if c.Name == "kigumi_session" {
			return c.Name + "=" + c.Value
		}
	}
	e.t.Fatal("no cookie")
	return ""
}

func TestAuthenticateCookie(t *testing.T) {
	env := newTestEnv(t)
	cookie := env.loginCookie()
	code, r, raw := env.authenticate(map[string][]string{"Cookie": {"a=b; " + cookie}})
	if code != 200 || r.Identity == nil || r.Identity.Sub != "alice" || r.Identity.Groups[0] != "dev" {
		t.Fatalf("%d %s", code, raw)
	}
}

func TestAuthenticateCookieBeatsBadBasic(t *testing.T) {
	env := newTestEnv(t)
	cookie := env.loginCookie()
	_, r, _ := env.authenticate(map[string][]string{"Cookie": {cookie}, "Authorization": {basic("alice", "wrong-password")}})
	if r.Identity == nil {
		t.Fatal("valid cookie ignored")
	}
}

func TestAuthenticateGroupsOmittedWhenEmptyAndTrackChanges(t *testing.T) {
	env := newTestEnv(t)
	cookie := env.loginCookie()
	if err := updateUsers(env.dir, func(f *userFile) error { f.Users[0].Groups = []string{}; return nil }); err != nil {
		t.Fatal(err)
	}
	env.now = env.now.Add(2 * time.Second)
	_, _, raw := env.authenticate(map[string][]string{"Cookie": {cookie}})
	if strings.Contains(raw, "groups") || !strings.Contains(raw, `"sub":"alice"`) {
		t.Fatalf("%s", raw)
	}
}

func TestAuthenticateRemovedUserSessionInvalid(t *testing.T) {
	env := newTestEnv(t)
	cookie := env.loginCookie()
	if err := updateUsers(env.dir, func(f *userFile) error { f.Users = nil; return nil }); err != nil {
		t.Fatal(err)
	}
	env.now = env.now.Add(2 * time.Second)
	_, r, _ := env.authenticate(map[string][]string{"Cookie": {cookie}})
	if r.Identity != nil {
		t.Fatal("session for removed user accepted")
	}
}

func TestAuthenticateExpiredSession(t *testing.T) {
	env := newTestEnv(t)
	cookie := env.loginCookie()
	env.now = env.now.Add(12*time.Hour + time.Second)
	_, r, _ := env.authenticate(map[string][]string{"Cookie": {cookie}})
	if r.Identity != nil {
		t.Fatal("expired session accepted")
	}
}

func TestAuthenticatePasswordChangeInvalidatesSession(t *testing.T) {
	env := newTestEnv(t)
	cookie := env.loginCookie()
	hash, err := bcrypt.GenerateFromPassword([]byte("new-password1"), bcryptCost)
	if err != nil {
		t.Fatal(err)
	}
	if err := updateUsers(env.dir, func(f *userFile) error { f.Users[0].PasswordHash = string(hash); return nil }); err != nil {
		t.Fatal(err)
	}
	env.now = env.now.Add(2 * time.Second)
	_, r, _ := env.authenticate(map[string][]string{"Cookie": {cookie}})
	if r.Identity != nil {
		t.Fatal("session survived a password change")
	}
}

func TestAuthenticateLoweredTTLInvalidatesSession(t *testing.T) {
	env := newTestEnv(t)
	cookie := env.loginCookie()
	env.now = env.now.Add(2 * time.Hour)
	if _, r, _ := env.authenticate(map[string][]string{"Cookie": {cookie}}); r.Identity == nil {
		t.Fatal("valid session rejected")
	}
	if err := env.s.applyConfig([]byte(`{"sessionTTL":"1h"}`)); err != nil {
		t.Fatal(err)
	}
	if _, r, _ := env.authenticate(map[string][]string{"Cookie": {cookie}}); r.Identity != nil {
		t.Fatal("session older than the lowered TTL accepted")
	}
}

func TestAuthenticateOldFormatCookieRejected(t *testing.T) {
	env := newTestEnv(t)
	payload, _ := json.Marshal(map[string]any{"sub": "alice", "exp": env.now.Add(time.Hour).Unix()})
	tok := b64.EncodeToString(payload) + "." + b64.EncodeToString(env.s.signer.mac(payload))
	if _, ok := env.s.signer.verify(tok); !ok {
		t.Fatal("test cookie should be correctly signed")
	}
	if _, r, _ := env.authenticate(map[string][]string{"Cookie": {"kigumi_session=" + tok}}); r.Identity != nil {
		t.Fatal("cookie without iat and pwf accepted")
	}
}

func TestNoUsersFileIsEmptyStore(t *testing.T) {
	s, err := newServer(testToken, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if s.store.count() != 0 {
		t.Fatal("expected no users")
	}
}
