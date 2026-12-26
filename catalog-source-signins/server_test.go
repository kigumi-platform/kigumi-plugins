package main

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/store"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/store/storetest"
)

const testToken = "test-token"

func TestMain(m *testing.M) {
	slog.SetDefault(slog.New(slog.NewTextHandler(io.Discard, nil)))
	os.Exit(contracts.Main(m))
}

// clock is a time the tests move.
type clock struct{ t time.Time }

func (c *clock) now() time.Time { return c.t }

var t0 = time.Date(2026, 11, 1, 9, 0, 0, 0, time.UTC)

// testDB opens the plugin's store in dir, until the test ends.
func testDB(t testing.TB, dir string) *store.DB {
	t.Helper()
	db, err := store.Open(context.Background(), store.Options{DataDir: dir, Migrations: migrations})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

func newTestServer(t *testing.T, dir string) (*server, *clock) {
	t.Helper()
	c := &clock{t0}
	return newServer(testToken, testDB(t, dir), c.now), c
}

func call(s http.Handler, method, path, body string, hdr ...string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+testToken)
	for i := 0; i+1 < len(hdr); i += 2 {
		req.Header.Set(hdr[i], hdr[i+1])
	}
	rec := httptest.NewRecorder()
	contracts.Handler(s).ServeHTTP(rec, req)
	return rec
}

// tell tells s of a sign-in as core does.
func tell(t *testing.T, s *server, body string) {
	t.Helper()
	if rec := call(s, "POST", signinsPath, body, "X-Kigumi-Caller", "kigumi", "Content-Type", "application/json"); rec.Code != http.StatusNoContent {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
}

func signinBody(provider, user string, at time.Time, extra string) string {
	return `{"event":"signin","provider":"` + provider + `","user":"user:default/` + user + `","at":"` + at.Format(time.RFC3339) + `"` + extra + `}`
}

// docs answers the documents s lists, by location.
func docs(t *testing.T, s *server) map[string]map[string]any {
	t.Helper()
	rec := call(s, "GET", documentsPath, "")
	if rec.Code != 200 || rec.Header().Get("ETag") == "" {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	var out struct {
		Items []struct {
			Location   string         `json:"location"`
			Precedence string         `json:"precedence"`
			Document   map[string]any `json:"document"`
		} `json:"items"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	m := map[string]map[string]any{}
	for _, it := range out.Items {
		if it.Precedence != "observed" {
			t.Errorf("%s: precedence %q", it.Location, it.Precedence)
		}
		m[it.Location] = it.Document
	}
	return m
}

func get(v any, path ...string) any {
	for _, p := range path {
		m, _ := v.(map[string]any)
		v = m[p]
	}
	return v
}

func asJSON(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

// One user who signs in through two auth plugins is one User, with each
// plugin's annotations side by side, the groups of both and the profile of
// the latest sign-in; each group is a Group.
func TestUsersFromSignIns(t *testing.T) {
	s, _ := newTestServer(t, t.TempDir())
	tell(t, s, signinBody("auth-oidc", "carol", t0.Add(-time.Hour), `,"idpSubject":"0a1b","groups":["group:default/dev"],"name":"Carol C","email":"carol@corp.example"`))
	tell(t, s, signinBody("auth-github", "carol", t0, `,"groups":["group:default/oss","group:default/dev"],"name":"carol","timezone":"Asia/Tokyo"`))

	d := docs(t, s)
	user := d["users/carol"]
	if user == nil || len(d) != 3 || d["groups/dev"] == nil || d["groups/oss"] == nil {
		t.Fatalf("%v", asJSON(d))
	}
	want := `{"kigumi/idp-subject.auth-oidc":"0a1b","kigumi/managed-by":"signin","kigumi/synced-at.auth-github":"2026-11-01T09:00:00Z","kigumi/synced-at.auth-oidc":"2026-11-01T08:00:00Z"}`
	if got := asJSON(get(user, "metadata", "annotations")); got != want {
		t.Errorf("annotations %s", got)
	}
	if got := asJSON(get(user, "spec")); got != `{"memberOf":["dev","oss"],"profile":{"displayName":"carol","timezone":"Asia/Tokyo"}}` {
		t.Errorf("spec %s", got)
	}
	if rec := call(s, "GET", documentsPath, ""); !strings.Contains(rec.Body.String(), `"location":"users/carol","line":0,"precedence":"observed","updatedAt":"2026-11-01T09:00:00Z"`) {
		t.Errorf("no updatedAt: %s", rec.Body)
	}
	if get(user, "kind") != "User" || get(d["groups/dev"], "kind") != "Group" || get(d["groups/dev"], "metadata", "annotations", "kigumi/managed-by") != "signin" {
		t.Errorf("%s", asJSON(d))
	}
}

// Only core may tell of sign-ins, and what it tells must be a user of the
// default namespace; groups elsewhere are left out.
func TestSigninChecks(t *testing.T) {
	s, _ := newTestServer(t, t.TempDir())
	body := signinBody("auth-oidc", "carol", t0, "")
	for _, caller := range []string{"", "catalog"} {
		if rec := call(s, "POST", signinsPath, body, "X-Kigumi-Caller", caller); rec.Code != http.StatusForbidden {
			t.Errorf("caller %q: %d", caller, rec.Code)
		}
	}
	for _, bad := range []string{
		`{"event":"signin","provider":"auth-oidc","user":"user:corp/carol","at":"2026-11-01T09:00:00Z"}`,
		`{"event":"signin","provider":"auth-oidc","user":"group:default/dev","at":"2026-11-01T09:00:00Z"}`,
		`{"event":"logout","provider":"auth-oidc","user":"user:default/carol","at":"2026-11-01T09:00:00Z"}`,
		`{"event":"signin","provider":"Auth OIDC","user":"user:default/carol","at":"2026-11-01T09:00:00Z"}`,
		`{"event":"signin","provider":"auth-oidc","user":"user:default/carol"}`,
		`not json`,
	} {
		if rec := call(s, "POST", signinsPath, bad, "X-Kigumi-Caller", "kigumi"); rec.Code != http.StatusBadRequest {
			t.Errorf("%s: %d", bad, rec.Code)
		}
	}
	tell(t, s, signinBody("auth-oidc", "carol", t0, `,"groups":["group:corp/x","group:default/dev"],"name":"a\nb"`))
	d := docs(t, s)
	if got := asJSON(get(d["users/carol"], "spec")); got != `{"memberOf":["dev"]}` || len(d) != 2 {
		t.Errorf("%s", asJSON(d))
	}
}

// An event older than the last one of its plugin is ignored; an unchanged
// sign-in is noted again only once an hour, so the answer stays the same
// between session checks.
func TestStaleAndRepeatedSignIns(t *testing.T) {
	s, c := newTestServer(t, t.TempDir())
	c.t = t0.Add(2 * time.Hour)
	tell(t, s, signinBody("auth-oidc", "carol", t0, `,"name":"New"`))
	tell(t, s, signinBody("auth-oidc", "carol", t0.Add(-time.Minute), `,"name":"Old"`))
	if got := get(docs(t, s)["users/carol"], "spec", "profile", "displayName"); got != "New" {
		t.Errorf("older event won: %v", got)
	}
	etag := call(s, "GET", documentsPath, "").Header().Get("ETag")
	tell(t, s, signinBody("auth-oidc", "carol", t0.Add(time.Minute), `,"name":"New"`))
	if rec := call(s, "GET", documentsPath, "", "If-None-Match", etag); rec.Code != http.StatusNotModified {
		t.Errorf("repeated sign-in changed the answer: %d", rec.Code)
	}
	tell(t, s, signinBody("auth-oidc", "carol", t0.Add(time.Hour), `,"name":"New"`))
	if rec := call(s, "GET", documentsPath, "", "If-None-Match", etag); rec.Code != http.StatusOK {
		t.Errorf("an hour later not noted again: %d", rec.Code)
	}
}

// What a plugin said expires after expireAfter, and the user with it once
// no plugin's sign-in is left; the list survives a restart.
func TestExpiryAndRestart(t *testing.T) {
	dir := t.TempDir()
	s, c := newTestServer(t, dir)
	if err := s.applyConfig([]byte(`{"expireAfter":"48h"}`)); err != nil {
		t.Fatal(err)
	}
	tell(t, s, signinBody("auth-oidc", "carol", t0, ""))
	tell(t, s, signinBody("auth-basic", "carol", t0.Add(-24*time.Hour), ""))
	tell(t, s, signinBody("auth-basic", "bob", t0.Add(-24*time.Hour), `,"groups":["group:default/ops"]`))

	s.db.Close()
	s, c = newTestServer(t, dir)
	if err := s.applyConfig([]byte(`{"expireAfter":"48h"}`)); err != nil {
		t.Fatal(err)
	}
	if d := docs(t, s); len(d) != 3 {
		t.Fatalf("after restart: %s", asJSON(d))
	}

	c.t = t0.Add(25 * time.Hour)
	d := docs(t, s)
	if len(d) != 1 || get(d["users/carol"], "metadata", "annotations", "kigumi/synced-at.auth-basic") != nil {
		t.Errorf("after 25h: %s", asJSON(d))
	}
	c.t = t0.Add(49 * time.Hour)
	if d := docs(t, s); len(d) != 0 {
		t.Errorf("after 49h: %s", asJSON(d))
	}
	tell(t, s, signinBody("auth-oidc", "dave", t0, "")) // already expired
	if d := docs(t, s); len(d) != 0 {
		t.Errorf("an expired sign-in was listed: %s", asJSON(d))
	}
}

// With providers set, only those auth plugins' sign-ins are listed.
func TestProviders(t *testing.T) {
	s, _ := newTestServer(t, t.TempDir())
	if err := s.applyConfig([]byte(`{"providers":["auth-google"]}`)); err != nil {
		t.Fatal(err)
	}
	tell(t, s, signinBody("auth-basic", "alice", t0, ""))
	tell(t, s, signinBody("auth-google", "partner.dave", t0, ""))
	if d := docs(t, s); len(d) != 1 || d["users/partner.dave"] == nil {
		t.Errorf("%s", asJSON(d))
	}
}

// While the store is away the source is unavailable, not empty: the catalog
// would drop everyone who signed in.
func TestStoreDown(t *testing.T) {
	db, err := store.Open(t.Context(), store.Options{URL: "postgres://127.0.0.1:1/none", Migrations: migrations})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	s := newServer(testToken, db, func() time.Time { return t0 })
	if rec := call(s, "GET", documentsPath, ""); rec.Code != http.StatusServiceUnavailable {
		t.Errorf("documents: %d %s", rec.Code, rec.Body)
	}
	if rec := call(s, "POST", signinsPath, signinBody("auth-oidc", "carol", t0, ""), "X-Kigumi-Caller", "kigumi", "Content-Type", "application/json"); rec.Code != http.StatusServiceUnavailable {
		t.Errorf("sign-in: %d %s", rec.Code, rec.Body)
	}
}

// Two replicas serve the same list, whichever core told.
func TestReplicas(t *testing.T) {
	storetest.Run(t, migrations, func(t *testing.T, e *storetest.Env) {
		now := func() time.Time { return t0 }
		one := newServer(testToken, e.Open(t), now)
		two := one
		if e.Engine == store.Postgres {
			two = newServer(testToken, e.Open(t), now)
		}
		for i, name := range []string{"a", "b", "c"} {
			tell(t, []*server{one, two}[i%2], signinBody("auth-oidc", name, t0, ""))
			if a, b := docs(t, one), docs(t, two); len(a) != i+1 || len(b) != i+1 {
				t.Errorf("after %s: %s and %s", name, asJSON(a), asJSON(b))
			}
		}
		// Told late, an older sign-in changes nothing.
		tell(t, two, signinBody("auth-oidc", "a", t0.Add(-time.Minute), `,"name":"Old"`))
		if d := docs(t, one); get(d["users/a"], "spec", "profile") != nil {
			t.Errorf("%s", asJSON(d["users/a"]))
		}
	})
}

func TestConfig(t *testing.T) {
	for raw, ok := range map[string]bool{
		`{}`:                          true,
		`{"expireAfter":"720h"}`:      true,
		`{"expireAfter":"30m"}`:       false,
		`{"expireAfter":"soon"}`:      false,
		`{"providers":["auth-oidc"]}`: true,
		`{"providers":["Auth OIDC"]}`: false,
		`{"other":1}`:                 false,
	} {
		if _, err := parseConfig([]byte(raw)); (err == nil) != ok {
			t.Errorf("%s: %v", raw, err)
		}
	}
	s, _ := newTestServer(t, t.TempDir())
	if rec := call(s, "PUT", "/_kigumi/config", `{"expireAfter":"1h"}`, "Content-Type", "application/json"); rec.Code != http.StatusNoContent {
		t.Errorf("%d %s", rec.Code, rec.Body)
	}
	if rec := call(s, "GET", "/_kigumi/health", ""); rec.Code != 200 {
		t.Errorf("health %d", rec.Code)
	}
	if rec := call(s, "GET", "/_kigumi/manifest", ""); rec.Code != 200 {
		t.Errorf("manifest %d", rec.Code)
	}
}
