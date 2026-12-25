package main

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// fakeIdentity is an X-Kigumi-Identity token for sub; the fake core reads
// it without checking a signature.
func fakeIdentity(sub string) string {
	b, _ := json.Marshal(map[string]string{"sub": sub})
	return "e30." + base64.RawURLEncoding.EncodeToString(b) + ".sig"
}

// sessionIdentity is fakeIdentity for a browser session, whose user proved
// who they are recently or not.
func sessionIdentity(sub string, recent bool) string {
	b, _ := json.Marshal(map[string]any{"sub": sub, "auth_time": 1700000000, "recentSignIn": recent})
	return "e30." + base64.RawURLEncoding.EncodeToString(b) + ".sig"
}

func (e *testEnv) release(user, as string) *httptest.ResponseRecorder {
	e.t.Helper()
	hdr := map[string]string{}
	if as != "" {
		hdr["X-Kigumi-Identity"] = fakeIdentity(as)
	}
	return e.do("DELETE", "/api/oidc/subjects/"+user, hdr)
}

// A second account with the same user name is refused until the name is
// released, whatever the domains; the first account keeps signing in.
func TestOneAccountPerUserName(t *testing.T) {
	env := newTestEnv(t, map[string]any{"usernameClaim": "email", "emailDomains": []string{"example.com", "acme.example"}})
	first := map[string]any{"email_verified": true, "sub": "account-1"}
	other := map[string]any{"email_verified": true, "sub": "account-2", "email": "carol@acme.example"}
	if rec := env.signIn(first, nil); rec.Code != 303 {
		t.Fatalf("first: %d %s", rec.Code, rec.Body)
	}
	failed(t, env.signIn(other, nil), 403, "belongs to another account")
	if rec := env.signIn(first, nil); rec.Code != 303 {
		t.Fatalf("first again: %d %s", rec.Code, rec.Body)
	}
	// The bindings outlive a restart.
	env.s = env.newServer()
	if err := env.s.applyConfig(fmt.Appendf(nil, `{"issuer":%q,"clientId":"kigumi","clientSecretFile":%q,"usernameClaim":"email","emailDomains":["example.com","acme.example"]}`, env.idp.url(), env.secretFile())); err != nil {
		t.Fatal(err)
	}
	failed(t, env.signIn(other, nil), 403, "belongs to another account")

	// Releasing needs .manage, from a permission plugin.
	if rec := env.release("carol", ""); rec.Code != 401 {
		t.Errorf("anonymous: %d", rec.Code)
	}
	if rec := env.release("carol", "user:default/admin"); rec.Code != 403 {
		t.Errorf("no permission plugin: %d %s", rec.Code, rec.Body)
	}
	env.core.perms = map[string]bool{"user:default/admin auth-oidc.usernames.manage": true}
	if err := env.s.applyConfig(fmt.Appendf(nil, `{"issuer":%q,"clientId":"kigumi","clientSecretFile":%q,"usernameClaim":"email","emailDomains":["example.com","acme.example"]}`, env.idp.url(), env.secretFile())); err != nil {
		t.Fatal(err)
	}
	if rec := env.release("carol", "user:default/bob"); rec.Code != 403 {
		t.Errorf("without .manage: %d", rec.Code)
	}
	if rec := env.release("-bad-", "user:default/admin"); rec.Code != 400 {
		t.Errorf("bad name: %d", rec.Code)
	}
	if rec := env.release("nobody", "user:default/admin"); rec.Code != 404 {
		t.Errorf("unknown name: %d", rec.Code)
	}
	asSession := func(user string, recent bool) *httptest.ResponseRecorder {
		return env.do("DELETE", "/api/oidc/subjects/"+user, map[string]string{"X-Kigumi-Identity": sessionIdentity("user:default/admin", recent)})
	}
	if rec := asSession("carol", false); rec.Code != 403 || !strings.Contains(rec.Body.String(), "recent_sign_in_required") {
		t.Errorf("a session without a recent sign-in: %d %s", rec.Code, rec.Body)
	}
	if rec := asSession("nobody", true); rec.Code != 404 {
		t.Errorf("a session with one: %d %s", rec.Code, rec.Body)
	}
	if rec := env.release("carol", "user:default/admin"); rec.Code != 204 {
		t.Fatalf("release: %d %s", rec.Code, rec.Body)
	}
	if rec := env.signIn(other, nil); rec.Code != 303 {
		t.Fatalf("other after release: %d %s", rec.Code, rec.Body)
	}
	failed(t, env.signIn(first, nil), 403, "belongs to another account")
}

func TestCorruptSubjectsFile(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, subjectsFileName), []byte("{"), 0o600)
	if _, err := openSubjects(dir, nil); err == nil {
		t.Fatal("a corrupt subjects file was accepted")
	}
}

func TestOpenAPIServed(t *testing.T) {
	env := newTestEnv(t, nil)
	if rec := env.do("GET", "/api/oidc/openapi.yml", nil); rec.Code != http.StatusOK || rec.Body.Len() == 0 {
		t.Fatalf("%d", rec.Code)
	}
}
