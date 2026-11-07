package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func newBareServer(t *testing.T, baseURL string) *server {
	t.Helper()
	s, err := newServer(testToken, t.TempDir(), baseURL)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func call(s *server, method, path, body string, auth string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if auth != "" {
		req.Header.Set("Authorization", auth)
	}
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, req)
	apiSpec.Record(req, rec)
	return rec
}

func TestTokenRequiredOnEveryPath(t *testing.T) {
	s := newBareServer(t, testBase)
	for _, p := range []struct{ method, path string }{
		{"GET", "/_kigumi/manifest"}, {"GET", "/_kigumi/health"}, {"PUT", "/_kigumi/config"},
		{"POST", "/_kigumi/cap/auth.v1/authenticate"}, {"GET", "/oidc/login"}, {"GET", "/oidc/callback"}, {"POST", "/oidc/logout"},
	} {
		for _, auth := range []string{"", "Bearer nope", "Basic " + testToken, "Bearer tok-12"} {
			if rec := call(s, p.method, p.path, `{}`, auth); rec.Code != http.StatusUnauthorized {
				t.Errorf("%s %s (%q): %d", p.method, p.path, auth, rec.Code)
			}
		}
	}
}

func TestManifest(t *testing.T) {
	s := newBareServer(t, testBase)
	var m map[string]any
	if err := json.Unmarshal(call(s, "GET", "/_kigumi/manifest", "", "Bearer "+testToken).Body.Bytes(), &m); err != nil {
		t.Fatal(err)
	}
	for k, v := range map[string]any{"apiVersion": "kigumi/v1", "name": "auth-oidc", "version": "0.1.0", "mount": "/oidc"} {
		if m[k] != v {
			t.Errorf("%s = %v", k, m[k])
		}
	}
	if ui, _ := m["ui"].(map[string]any); ui["entry"] != "/login" || ui["logout"] != "/logout" {
		t.Errorf("ui %v", m["ui"])
	}
	auth, _ := m["auth"].(map[string]any)
	cookies, _ := json.Marshal(auth["cookies"])
	if auth["label"] != "Sign in with SSO" || auth["anonymous"] != false || string(cookies) != `["kigumi_oidc","kigumi_oidc_flow"]` {
		t.Errorf("auth %v", auth)
	}
	schema, _ := m["configSchema"].(map[string]any)
	req, _ := json.Marshal(schema["required"])
	props, _ := schema["properties"].(map[string]any)
	if schema["additionalProperties"] != false || string(req) != `["issuer","clientId"]` || len(props) != 11 {
		t.Errorf("schema %v", schema)
	}
	env := newTestEnv(t, map[string]any{"label": "Sign in with Dex", "icon": "cloud"})
	body := env.do("GET", "/_kigumi/manifest", nil, nil).Body.String()
	if !strings.Contains(body, `"label":"Sign in with Dex"`) {
		t.Error("label does not follow config")
	}
	if !strings.Contains(body, `"icon":"cloud"`) {
		t.Error("icon does not follow config")
	}
}

func TestConfig(t *testing.T) {
	s := newBareServer(t, testBase)
	if rec := call(s, "GET", "/_kigumi/health", "", "Bearer "+testToken); rec.Code != 503 {
		t.Fatalf("health before config: %d", rec.Code)
	}
	dir := t.TempDir()
	secret := filepath.Join(dir, "secret")
	os.WriteFile(secret, []byte("top-secret\r\n"), 0o600)
	empty := filepath.Join(dir, "empty")
	os.WriteFile(empty, []byte("\n"), 0o600)
	big := filepath.Join(dir, "big")
	os.WriteFile(big, []byte(strings.Repeat("x", 5000)), 0o600)

	ok := `"issuer":"https://idp.example","clientId":"kigumi"`
	for _, bad := range []string{
		`{}`, `{"clientId":"kigumi"}`, `{"issuer":"https://idp.example"}`, `{"issuer":"https://idp.example","clientId":""}`,
		`{"issuer":"http://idp.example","clientId":"k"}`, `{"issuer":"idp.example","clientId":"k"}`, `{"issuer":"https://idp.example?x=1","clientId":"k"}`,
		`{` + ok + `,"scopes":["profile"]}`, `{` + ok + `,"scopes":["openid","a b"]}`, `{` + ok + `,"label":""}`,
		`{` + ok + `,"usernameClaim":""}`, `{` + ok + `,"redirectURL":"/oidc/callback"}`, `{` + ok + `,"postLogoutRedirectURL":"javascript:x"}`,
		`{` + ok + `,"sessionTTL":"10s"}`, `{` + ok + `,"secureCookie":"yes"}`, `{` + ok + `,"clientSecret":"inline"}`,
		`{` + ok + `,"clientSecretFile":"` + filepath.Join(dir, "missing") + `"}`, `{` + ok + `,"clientSecretFile":"` + empty + `"}`,
		`{` + ok + `,"clientSecretFile":"` + big + `"}`, `null`, `[]`, ``,
	} {
		rec := call(s, "PUT", "/_kigumi/config", bad, "Bearer "+testToken)
		if rec.Code != 400 {
			t.Errorf("config %s: %d", bad, rec.Code)
		}
		if strings.Contains(rec.Body.String(), "xxxxx") {
			t.Errorf("secret file content in error: %s", rec.Body)
		}
	}
	if rec := call(s, "PUT", "/_kigumi/config", `{`+ok+`,"clientSecretFile":"`+secret+`"}`, "Bearer "+testToken); rec.Code != 204 {
		t.Fatalf("valid: %d %s", rec.Code, rec.Body)
	}
	cfg, _ := s.current()
	if cfg.clientSecret != "top-secret" || cfg.Label != "Sign in with SSO" || cfg.UsernameClaim != "preferred_username" ||
		strings.Join(cfg.Scopes, " ") != "openid profile email" || cfg.SessionTTL.Hours() != 12 || cfg.SecureCookie {
		t.Fatalf("config %+v", cfg)
	}
	if rec := call(s, "GET", "/_kigumi/health", "", "Bearer "+testToken); rec.Code != 200 {
		t.Fatalf("health: %d", rec.Code)
	}
	// http issuers are fine on loopback.
	for _, iss := range []string{"http://127.0.0.1:5556/dex", "http://localhost:8080/realms/x", "http://[::1]:9000"} {
		if err := s.applyConfig([]byte(`{"issuer":"` + iss + `","clientId":"k"}`)); err != nil {
			t.Errorf("%s: %v", iss, err)
		}
	}
	// Without KIGUMI_BASE_URL the callback URL must be configured.
	s = newBareServer(t, "")
	if err := s.applyConfig([]byte(`{` + ok + `}`)); err == nil {
		t.Error("no base URL and no redirectURL accepted")
	}
	if err := s.applyConfig([]byte(`{` + ok + `,"redirectURL":"https://k.example/oidc/callback"}`)); err != nil {
		t.Error(err)
	}
}

func TestNotConfigured(t *testing.T) {
	s := newBareServer(t, testBase)
	for _, p := range []struct{ method, path string }{{"POST", "/_kigumi/cap/auth.v1/authenticate"}, {"GET", "/oidc/login"}, {"GET", "/oidc/callback"}} {
		if rec := call(s, p.method, p.path, `{}`, "Bearer "+testToken); rec.Code != 503 {
			t.Errorf("%s %s: %d", p.method, p.path, rec.Code)
		}
	}
	if rec := call(s, "POST", "/oidc/logout", "", "Bearer "+testToken); rec.Code != 303 {
		t.Errorf("logout: %d", rec.Code)
	}
}

func TestAuthenticateBody(t *testing.T) {
	env := newTestEnv(t, nil)
	for _, b := range []string{``, `[]`, `"x"`, `null`, `{bad`} {
		if rec := call(env.s, "POST", "/_kigumi/cap/auth.v1/authenticate", b, "Bearer "+testToken); rec.Code != 400 {
			t.Errorf("body %q: %d", b, rec.Code)
		}
	}
	// Bearer and Basic credentials are not this plugin's business.
	rec := call(env.s, "POST", "/_kigumi/cap/auth.v1/authenticate", `{"headers":{"Authorization":["Bearer x.y.z"]}}`, "Bearer "+testToken)
	if strings.TrimSpace(rec.Body.String()) != nobody {
		t.Errorf("bearer: %s", rec.Body)
	}
	// The cookie header name is case-insensitive, and other cookies are ignored.
	sess := cookieOf(env.signIn("/", nil, nil), sessionCookieName)
	body := `{"headers":{"cookie":["a=1; ` + sessionCookieName + `=` + sess.Value + `"]}}`
	rec = call(env.s, "POST", "/_kigumi/cap/auth.v1/authenticate", body, "Bearer "+testToken)
	if strings.TrimSpace(rec.Body.String()) != carol {
		t.Errorf("lowercase cookie: %s", rec.Body)
	}
}

func TestCorruptSessionsFile(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, sessionsFileName), []byte("{nope"), 0o600)
	if _, err := newServer(testToken, dir, testBase); err != nil {
		t.Fatalf("corrupt file should start empty: %v", err)
	}
}

func TestHelpAndRequirements(t *testing.T) {
	var out, errb strings.Builder
	env := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }
	if code := realMain([]string{"-h"}, env(nil), &out, &errb); code != 0 || !strings.Contains(out.String(), "KIGUMI_BASE_URL") {
		t.Fatalf("help: %d %q", code, out.String())
	}
	if code := realMain(nil, env(nil), &out, &errb); code != 1 || !strings.Contains(errb.String(), "KIGUMI_TOKEN") {
		t.Fatalf("no token: %d %q", code, errb.String())
	}
	if code := realMain(nil, env(map[string]string{"KIGUMI_TOKEN": "x"}), &out, &errb); code != 1 || !strings.Contains(errb.String(), "data directory") {
		t.Fatalf("no data dir: %d %q", code, errb.String())
	}
}
