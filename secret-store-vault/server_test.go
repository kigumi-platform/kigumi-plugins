package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/coretest"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/metrics"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/secretstore"
	"kigumi.sadman.xyz/kigumi/spec/plugintest"
)

const testToken = "test-token"

// written is all the tests' logs, which must hold no value.
var written lockedBuffer

type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}
func (l *lockedBuffer) String() string { l.mu.Lock(); defer l.mu.Unlock(); return l.b.String() }

func TestMain(m *testing.M) {
	slog.SetDefault(slog.New(slog.NewTextHandler(&written, &slog.HandlerOptions{Level: slog.LevelDebug})))
	code := contracts.Main(m)
	if s := written.String(); strings.Contains(s, marker) || strings.Contains(s, "hvs.") || strings.Contains(s, "test-jwt") {
		fmt.Println("a secret is in the logs:\n" + s)
		code = 1
	}
	os.Exit(code)
}

// store is a SecretStore of the fake catalog.
func store(owner, connection, path string, params map[string]string) map[string]any {
	sp := map[string]any{"owner": owner, "connection": connection}
	if path != "" {
		sp["path"] = path
	}
	if params != nil {
		sp["parameters"] = params
	}
	return sp
}

func as(role string) map[string]string { return map[string]string{"role": role} }

// rig is the plugin with a fake core and a Vault.
type rig struct {
	t     *testing.T
	s     *server
	vault *fakeVault // nil with a real one
	core  *httptest.Server

	mu     sync.Mutex
	stores map[string]map[string]any
	seen   strings.Builder // every answer
	cfg    string
}

// limits are the rules the tests run under.
const limits = `[
	{"owners": ["default/*"], "paths": ["teams/{owner.name}"], "roles": ["kigumi-{owner.name}"]},
	{"owners": ["payments"], "paths": ["teams/payments"], "mounts": ["secret", "old", "transit", "nomount"], "roles": ["kigumi-payments", "too-strong", "one-too-many", "blind", "no-such-role", "destroyer", "deep"]}]`

func newRig(t *testing.T) *rig {
	f := newFakeVault(t)
	f.fill()
	jwt := filepath.Join(t.TempDir(), "jwt")
	os.WriteFile(jwt, []byte("test-jwt\n"), 0o600)
	g := rigFor(t, fmt.Sprintf(`{"connections": [{"name": "vault", "address": %q, "url": "https://vault.example.com", "auth": {"method": "jwt", "tokenFile": %q},
		"defaults": {"mount": "secret"}, "userLogin": {"method": "oidc"}, "allow": %s}]}`, f.srv.URL, jwt, limits))
	g.vault = f
	return g
}

func rigFor(t *testing.T, cfg string) *rig {
	g := &rig{t: t, stores: map[string]map[string]any{
		"payments":      store("group:default/payments", "vault", "teams/payments/prod", as("kigumi-payments")),
		"payments-all":  store("group:default/payments", "vault", "teams/payments", as("kigumi-payments")),
		"checkout":      store("group:default/checkout", "vault", "teams/checkout", as("kigumi-checkout")),
		"thief":         store("group:default/checkout", "vault", "teams/payments/prod", as("kigumi-checkout")),
		"role-thief":    store("group:default/checkout", "vault", "teams/checkout", as("kigumi-payments")),
		"strong":        store("group:default/payments", "vault", "teams/payments/prod", as("too-strong")),
		"one-too-many":  store("group:default/payments", "vault", "teams/payments/prod", as("one-too-many")),
		"blind":         store("group:default/payments", "vault", "teams/payments/prod", as("blind")),
		"no-role":       store("group:default/payments", "vault", "teams/payments/prod", as("no-such-role")),
		"destroyer":     store("group:default/payments", "vault", "teams/payments/prod", as("destroyer")),
		"deep":          store("group:default/payments", "vault", "teams/payments", as("deep")),
		"kv1":           store("group:default/payments", "vault", "teams/payments/prod", map[string]string{"role": "kigumi-payments", "mount": "old"}),
		"not-kv":        store("group:default/payments", "vault", "teams/payments/prod", map[string]string{"role": "kigumi-payments", "mount": "transit"}),
		"no-mount":      store("group:default/payments", "vault", "teams/payments/prod", map[string]string{"role": "kigumi-payments", "mount": "nomount"}),
		"other-backend": store("group:default/payments", "aws", "teams/payments/prod", nil),
	}}
	g.core = httptest.NewServer(contracts.Core(http.HandlerFunc(g.fakeCore)))
	t.Cleanup(g.core.Close)
	g.start(g.core.URL, cfg)
	t.Cleanup(func() {
		if strings.Contains(g.seen.String(), marker) {
			t.Error("a value is in an answer")
		}
	})
	return g
}

func (g *rig) start(core, cfg string) {
	g.cfg = cfg
	g.s = newServer(testToken, core)
	if rec := g.do("PUT", "/_kigumi/config", cfg); rec.Code != http.StatusNoContent {
		g.t.Fatalf("config: %d %s", rec.Code, rec.Body)
	}
}

func (g *rig) fakeCore(w http.ResponseWriter, r *http.Request) {
	name, ok := strings.CutPrefix(r.URL.Path, "/_kigumi/cap/catalog.v1/entities/secretstore/default/")
	if !ok || r.URL.RawQuery != "" || r.Header.Get("X-Kigumi-Identity") != "" {
		g.t.Errorf("unexpected call to core: %s %s", r.Method, r.URL)
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	sp, ok := g.stores[name]
	if !ok {
		writeError(w, http.StatusNotFound, "not_found", "no such entity")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"apiVersion": "kigumi/v1", "kind": "SecretStore", "metadata": map[string]any{"name": name, "namespace": "default"}, "spec": sp})
}

func (g *rig) send(r *http.Request) *httptest.ResponseRecorder {
	r.Header.Set("Authorization", "Bearer "+testToken)
	rec := httptest.NewRecorder()
	contracts.Handler(g.s).ServeHTTP(rec, r)
	g.mu.Lock()
	g.seen.WriteString(rec.Body.String())
	g.mu.Unlock()
	return rec
}

func (g *rig) do(method, path, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	if body != "" {
		r.Header.Set("Content-Type", "application/json")
	}
	return g.send(r)
}

const base = "/_kigumi/cap/secret-store.v1"

func (g *rig) json(want int, method, path, body string, v any) {
	g.t.Helper()
	rec := g.do(method, base+path, body)
	if rec.Code != want {
		g.t.Fatalf("%s %s: %d, want %d: %s", method, path, rec.Code, want, rec.Body)
	}
	if v != nil {
		if err := json.Unmarshal(rec.Body.Bytes(), v); err != nil {
			g.t.Fatal(err)
		}
	}
}

type storeHealth struct {
	State, Reason, Message, URL string
	Location                    []string
}

func (g *rig) store(name string) (h storeHealth) {
	g.t.Helper()
	g.json(200, "GET", "/store?store=secretstore:default/"+name, "", &h)
	return h
}

type secret struct {
	Key, Property, State, Version, URL, ReadCommand string
	Properties                                      []string
	CreatedAt, ChangedAt, ExpiresAt, RotateBy       time.Time
}

func (g *rig) lookup(name string, keys ...string) []secret {
	g.t.Helper()
	var out struct{ Items []secret }
	g.json(200, "POST", "/lookup", lookupBody(name, keys...), &out)
	return out.Items
}

// lookupBody asks for keys, each with a property after a colon.
func lookupBody(name string, keys ...string) string {
	var ns []map[string]string
	for _, k := range keys {
		k, p, _ := strings.Cut(k, ":")
		n := map[string]string{"key": k}
		if p != "" {
			n["property"] = p
		}
		ns = append(ns, n)
	}
	b, _ := json.Marshal(map[string]any{"store": "secretstore:default/" + name, "secrets": ns})
	return string(b)
}

type folder struct {
	Path, URL, NextCursor string
	Truncated             bool
	Items                 []struct {
		Type, Name string
		Secret     *secret
	}
}

func (f folder) names() (out []string) {
	for _, i := range f.Items {
		n := i.Name
		if i.Type == "folder" {
			n += "/"
		}
		out = append(out, n)
	}
	return out
}

func (g *rig) list(name string, q url.Values) (f folder) {
	g.t.Helper()
	q.Set("store", "secretstore:default/"+name)
	g.json(200, "GET", "/secrets?"+q.Encode(), "", &f)
	return f
}

// scenario is what the plugin does with a filled Vault, a fake or a real one.
func scenario(t *testing.T, g *rig) {
	t.Run("stores", func(t *testing.T) {
		for name, want := range map[string]string{
			"payments": "", "payments-all": "", "checkout": "",
			"thief": "notAllowed", "role-thief": "notAllowed",
			"strong": "canReadValues", "destroyer": "canReadValues", "blind": "noAccess", "no-role": "signInRefused",
			"kv1": "unsupported", "not-kv": "unsupported", "no-mount": "noAccess",
		} {
			h := g.store(name)
			if h.Reason != want || (want == "") != (h.State == "ready") || (want == "") == (h.Message != "") {
				t.Errorf("%s: %+v, want %q", name, h, want)
			}
		}
	})
	t.Run("lookup", func(t *testing.T) {
		got := g.lookup("payments", "github", "github:token", "github:nope", "github/app", "gone", "ending", "nope", "empty", "odd name?#%")
		want := []string{"found", "found", "propertyMissing", "found", "deleted", "found", "missing", "missing", "found"}
		for i, s := range got {
			if s.State != want[i] {
				t.Errorf("%s %s is %s, want %s", s.Key, s.Property, s.State, want[i])
			}
		}
		if s := got[0]; !slices.Equal(s.Properties, []string{"token", "user"}) || s.Version != "2" || s.ChangedAt.IsZero() || s.CreatedAt.IsZero() ||
			s.RotateBy.Format(time.DateOnly) != "2027-01-01" || !s.ExpiresAt.IsZero() {
			t.Errorf("github: %+v", s)
		}
		if got[5].ExpiresAt.Before(time.Now()) || got[4].ReadCommand != "" {
			t.Errorf("ending %+v, gone %+v", got[5], got[4])
		}
	})
	t.Run("list", func(t *testing.T) {
		f := g.list("payments", url.Values{})
		if want := []string{"github/", "empty", "ending", "github", "gone", "odd name?#%"}; !slices.Equal(f.names(), want) {
			t.Fatalf("%v, want %v", f.names(), want)
		}
		if f.Items[0].Secret != nil || f.Items[3].Secret == nil || f.Items[3].Secret.State != "found" || f.Items[4].Secret.State != "deleted" {
			t.Errorf("%+v", f.Items)
		}
		var paged []string
		q := url.Values{"limit": {"2"}}
		for range 5 {
			p := g.list("payments", q)
			paged = append(paged, p.names()...)
			if p.NextCursor == "" {
				break
			}
			q.Set("cursor", p.NextCursor)
		}
		if !slices.Equal(paged, f.names()) {
			t.Errorf("in pages %v", paged)
		}
		if n := g.list("payments-all", url.Values{}).names(); !slices.Equal(n, []string{"dev/", "prod/"}) {
			t.Errorf("above: %v", n)
		}
		if n := g.list("payments", url.Values{"path": {"github"}}).names(); !slices.Equal(n, []string{"app"}) {
			t.Errorf("deeper: %v", n)
		}
		if n := g.list("payments", url.Values{"q": {"GIT"}}).names(); !slices.Equal(n, []string{"github/", "github"}) {
			t.Errorf("search: %v", n)
		}
		if n := g.list("payments", url.Values{"path": {"no/such"}}).names(); len(n) != 0 {
			t.Errorf("not there: %v", n)
		}
	})
	t.Run("one value open", func(t *testing.T) {
		// The role reads the value of github alone: asking about it shows so.
		g.json(409, "POST", "/lookup", lookupBody("one-too-many", "github"), nil)
		if h := g.store("one-too-many"); h.Reason != "canReadValues" {
			t.Errorf("%+v", h)
		}
	})
	t.Run("a folder open", func(t *testing.T) {
		// Its values are open in prod alone: seen on the way in, and kept.
		g.json(409, "GET", "/secrets?store=secretstore:default/deep&path=prod", "", nil)
		if h := g.store("deep"); h.Reason != "canReadValues" {
			t.Errorf("%+v", h)
		}
	})
}

// A folder that is refused, or a secret with an odd name, takes nothing
// else with it; a mount that is gone is not an empty folder.
func TestOneOfMany(t *testing.T) {
	g := newRig(t)
	g.vault.put("teams/payments/prod/trailing ", nil, "", "x")
	if f := g.list("payments", url.Values{}); len(f.Items) != 6 || !f.Truncated {
		t.Errorf("%+v", f)
	}
	g.vault.set(func() { g.vault.fail["teams/payments/prod/github"] = 403 })
	g.json(409, "GET", "/secrets?store=secretstore:default/payments&path=github", "", nil)
	if h := g.store("payments"); h.State != "ready" {
		t.Errorf("%+v", h)
	}
	g.vault.set(func() { delete(g.vault.mounts, "secret") })
	g.json(503, "GET", "/secrets?store=secretstore:default/payments", "", nil)
	if h := g.store("payments"); h.Reason != "noAccess" {
		t.Errorf("%+v", h)
	}
	// A cursor stays within the contract, whatever the name.
	g = newRig(t)
	g.vault.put("teams/payments/prod/"+strings.Repeat("<", 400), nil, "", "x")
	if f := g.list("payments", url.Values{"limit": {"2"}}); f.NextCursor == "" || len(f.NextCursor) > 1024 {
		t.Errorf("%q", f.NextCursor)
	}
}

// A connection that was replaced keeps no token after the plugin.
func TestReplaced(t *testing.T) {
	g := newRig(t)
	g.lookup("payments", "github")
	old := g.s.vaults[0]
	jwt := old.auth.TokenFile
	if rec := g.do("PUT", "/_kigumi/config", fmt.Sprintf(`{"connections": [{"name": "vault", "address": %q, "auth": {"method": "jwt", "tokenFile": %q}, "defaults": {"mount": "secret"}, "allow": %s}]}`, g.vault.srv.URL, jwt, limits)); rec.Code != 204 {
		t.Fatal(rec.Body)
	}
	g.lookup("payments", "github")
	g.s.close(t.Context())
	if n := len(g.vault.tokens); n != 0 {
		t.Errorf("%d tokens left", n)
	}
	if _, _, err := old.token(t.Context(), "kigumi-payments", ""); err == nil {
		t.Error("a closed connection signed in")
	}
}

func TestFakeVault(t *testing.T) { scenario(t, newRig(t)) }

// Every way to another team's secrets is refused before Vault is asked.
func TestOtherTeams(t *testing.T) {
	g := newRig(t)
	for _, c := range []struct {
		code         int
		method, path string
		body         string
	}{
		{409, "GET", "/secrets?store=secretstore:default/thief", ""},
		{409, "GET", "/secrets?store=secretstore:default/role-thief", ""},
		{409, "POST", "/lookup", lookupBody("thief", "github")},
		{409, "POST", "/locations", lookupBody("thief", "github")},
		{400, "POST", "/lookup", lookupBody("checkout", "../payments/prod/github")},
		{400, "POST", "/lookup", lookupBody("checkout", "a/../../payments/prod/github")},
		{400, "POST", "/lookup", lookupBody("checkout", "/teams/payments/prod/github")},
		{400, "POST", "/lookup", lookupBody("checkout", `..\payments`)},
		{400, "POST", "/locations", lookupBody("checkout", "../payments/prod/github")},
		{400, "GET", "/secrets?store=secretstore:default/checkout&path=../payments", ""},
		{400, "GET", "/secrets?store=secretstore:default/checkout&path=/", ""},
		{400, "GET", "/secrets?store=group:default/checkout", ""},
		{400, "GET", "/secrets?store=secretstore:default/checkout&cursor=x", ""},
		{400, "GET", "/secrets?store=secretstore:default/checkout&limit=0", ""},
		{400, "POST", "/lookup", `{"store": "secretstore:default/checkout", "secrets": [{"key": "a"}], "path": "teams/payments"}`},
		{400, "POST", "/lookup", `{"store": "secretstore:default/checkout", "secrets": []}`},
		{404, "GET", "/store?store=secretstore:default/nope", ""},
		{404, "GET", "/store?store=secretstore:default/other-backend", ""},
	} {
		g.json(c.code, c.method, c.path, c.body, nil)
	}
	g.vault.set(func() {
		if len(g.vault.requests) > 0 {
			t.Errorf("Vault was asked: %v", g.vault.requests)
		}
	})
	// %2e%2e is a name like any other: it goes to Vault escaped, once.
	if s := g.lookup("checkout", "%2e%2e/payments/prod/github")[0]; s.State != "missing" {
		t.Errorf("%+v", s)
	}
	// A store that changes hands is held to its new owner's limits at once.
	g.lookup("payments", "github")
	g.mu.Lock()
	g.stores["payments"]["owner"] = "group:default/checkout"
	g.mu.Unlock()
	g.json(409, "POST", "/lookup", lookupBody("payments", "github"), nil)
}

// Nobody gets past the secrets.v1 provider.
func TestNoPerson(t *testing.T) {
	g := newRig(t)
	for _, c := range [][3]string{
		{"GET", "/connections", ""}, {"GET", "/store?store=secretstore:default/payments", ""}, {"GET", "/secrets?store=secretstore:default/payments", ""},
		{"POST", "/check", `{"stores": [{"ref": "secretstore:default/x", "spec": {}}]}`}, {"POST", "/lookup", lookupBody("payments", "github")}, {"POST", "/locations", lookupBody("payments", "github")},
	} {
		for _, id := range []string{"alice", ""} { // an empty header is one too
			r := httptest.NewRequest(c[0], base+c[1], strings.NewReader(c[2]))
			r.Header.Set("X-Kigumi-Identity", id)
			if rec := g.send(r); rec.Code != http.StatusForbidden {
				t.Errorf("%s %s with identity %q: %d", c[0], c[1], id, rec.Code)
			}
		}
	}
	rec := httptest.NewRecorder()
	g.s.ServeHTTP(rec, httptest.NewRequest("GET", base+"/connections", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("without the token: %d", rec.Code)
	}
}

func TestCheckStores(t *testing.T) {
	g := newRig(t)
	stores := []map[string]any{}
	for _, n := range []string{"payments", "thief", "other-backend"} {
		stores = append(stores, map[string]any{"ref": "secretstore:default/" + n, "spec": g.stores[n]})
	}
	b, _ := json.Marshal(map[string]any{"stores": stores})
	var out struct {
		Items []struct {
			Ref      string
			Problems []struct{ Field, Message string }
		}
	}
	g.json(200, "POST", "/check", string(b), &out)
	if len(out.Items) != 1 || out.Items[0].Ref != "secretstore:default/thief" || out.Items[0].Problems[0].Field != "spec.path" {
		t.Errorf("%+v", out)
	}
	if len(g.vault.requests) > 0 {
		t.Errorf("Vault was asked: %v", g.vault.requests)
	}
}

// TestNotGranted checks that a store whose owner the catalog leaves out, as
// the plugin may not read it, is told as a missing grant, not as an outage,
// and isn't used.
func TestNotGranted(t *testing.T) {
	g := newRig(t)
	const store = "secretstore:default/payments"
	delete(g.stores["payments"], "owner")
	names := `{"store":"` + store + `","secrets":[{"key":"github"}]}`
	for _, c := range [][3]string{
		{"GET", "/store?store=" + store, ""}, {"GET", "/secrets?store=" + store, ""},
		{"POST", "/lookup", names}, {"POST", "/locations", names},
	} {
		var e struct{ Error struct{ Code string } }
		if g.json(http.StatusServiceUnavailable, c[0], c[1], c[2], &e); e.Error.Code != secretstore.NotGranted {
			t.Errorf("%s: %q", c[1], e.Error.Code)
		}
	}
	if len(g.vault.requests) > 0 {
		t.Errorf("Vault was asked: %v", g.vault.requests)
	}
}

func TestLinksAndCommands(t *testing.T) {
	g := newRig(t)
	var conns struct{ Items []map[string]any }
	g.json(200, "GET", "/connections", "", &conns)
	if c := conns.Items[0]; c["type"] != "vault" || c["signInCommand"] != "export VAULT_ADDR=https://vault.example.com && vault login -method=oidc" {
		t.Errorf("%v", c)
	}
	if h := g.store("payments"); !slices.Equal(h.Location, []string{"secret", "teams", "payments", "prod"}) || h.URL != "https://vault.example.com/ui/vault/secrets/secret/kv/list/teams/payments/prod/" {
		t.Errorf("%+v", h)
	}
	got := g.lookup("payments", "github:token", "odd name?#%")
	if s := got[0]; s.ReadCommand != "vault kv get -mount=secret -field=token -- teams/payments/prod/github" || s.URL != "https://vault.example.com/ui/vault/secrets/secret/kv/teams%2Fpayments%2Fprod%2Fgithub/details" {
		t.Errorf("%+v", s)
	}
	if s := got[1]; s.ReadCommand != "vault kv get -mount=secret -- 'teams/payments/prod/odd name?#%'" {
		t.Errorf("%+v", s)
	}
	b := &backend{conf: &connectionConfig{Type: typeVault}}
	var st secretstore.Store
	for _, prop := range []string{`a\'; echo INJECTED #`, "a\x1b[201~", "a\nb"} { // shells and terminals differ on these
		if cmd := b.readCommand(st, "teams/x", prop); cmd != "" {
			t.Errorf("%q", cmd)
		}
	}
	if q := quote("a'; rm -rf $HOME"); q != `'a'\''; rm -rf $HOME'` {
		t.Error(q)
	}
	// Locations need no Vault.
	g.vault.set(func() { g.vault.down = 503 })
	var loc struct{ Items []map[string]string }
	g.json(200, "POST", "/locations", lookupBody("payments", "github:token"), &loc)
	want := map[string]string{"type": "vault", "address": g.vault.srv.URL, "mount": "secret", "path": "teams/payments/prod/github", "property": "token"}
	if fmt.Sprint(loc.Items[0]) != fmt.Sprint(want) {
		t.Errorf("%v", loc.Items[0])
	}

	c := connectionConfig{Name: "bao", Type: typeOpenBao, Address: "https://bao.example.com", Namespace: "team a", UserLogin: &userLogin{Method: "oidc", Path: "sso", Role: "dev"}}
	if s := c.signInCommand(); s != "export BAO_ADDR=https://bao.example.com BAO_NAMESPACE='team a' && bao login -method=oidc -path=sso role=dev" {
		t.Error(s)
	}
}

// Down is never missing, and one secret that fails takes no other with it.
func TestVaultDown(t *testing.T) {
	g := newRig(t)
	g.lookup("payments", "github")
	g.vault.set(func() { g.vault.fail["teams/payments/prod/gone"] = 500 })
	if got := g.lookup("payments", "github", "gone"); got[0].State != "found" || got[1].State != "unavailable" {
		t.Errorf("%+v", got)
	}
	g.vault.set(func() { g.vault.down = 503 })
	g.json(503, "POST", "/lookup", lookupBody("payments", "github"), nil)
	g.json(503, "GET", "/secrets?store=secretstore:default/payments", "", nil)
	if h := g.store("checkout"); h.State != "unavailable" || h.Reason != "unreachable" {
		t.Errorf("%+v", h)
	}
	// A failure is answered for a few seconds without asking again; a new
	// config forgets it.
	cfg := g.cfg
	forget := func() { cfg += "\n"; g.do("PUT", "/_kigumi/config", cfg) } // the same bytes are not applied again
	forget()
	g.vault.set(func() { g.vault.down = 429 })
	rec := g.do("POST", base+"/lookup", lookupBody("payments", "github"))
	if rec.Code != 429 || rec.Header().Get("Retry-After") == "" {
		t.Errorf("limited: %d %v", rec.Code, rec.Header())
	}
	// A redirect is not followed: the token would go along.
	forget()
	g.vault.set(func() { g.vault.down = 307 })
	g.json(503, "POST", "/lookup", lookupBody("payments", "github"), nil)
	g.vault.set(func() { g.vault.down = 0 })
	forget()
	if got := g.lookup("payments", "github"); got[0].State != "found" {
		t.Errorf("back: %+v", got)
	}
}

func TestSignIn(t *testing.T) {
	g := newRig(t)
	v := g.s.vaults[0]
	var skip time.Duration
	v.now = func() time.Time { return time.Now().Add(skip) }

	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() { g.do("POST", base+"/lookup", lookupBody("payments", "github")) })
	}
	wg.Wait()
	logins := func() (n int) { g.vault.set(func() { n = g.vault.logins }); return n }
	if n := logins(); n != 1 {
		t.Errorf("%d sign-ins for one role", n)
	}
	g.lookup("checkout", "x")
	if n := logins(); n != 2 {
		t.Errorf("%d sign-ins for two roles", n)
	}
	// Vault ended the tokens early: signed in again, and the answer is right.
	g.vault.set(func() { clear(g.vault.tokens) })
	if s := g.lookup("payments", "github")[0]; s.State != "found" || logins() != 3 {
		t.Errorf("%+v after %d", s, logins())
	}
	skip = maxTokenAge
	g.lookup("payments", "github")
	if n := logins(); n != 4 {
		t.Errorf("%d sign-ins after a token's time", n)
	}
	// The plugin's tokens end with it.
	g.s.close(t.Context())
	g.vault.set(func() {
		if g.vault.revoked != 2 || len(g.vault.tokens) != 0 { // the one in use and the one it replaced; the rest Vault ended itself
			t.Errorf("%d revoked", g.vault.revoked)
		}
		for _, h := range g.vault.headers {
			if h.Get("X-Request-Id") != "" || h.Get("Traceparent") != "" {
				t.Error("Vault was sent kigumi's own headers")
			}
		}
	})
}

// A token file is read each time, and is not the plugin's to revoke.
func TestTokenFile(t *testing.T) {
	f := newFakeVault(t)
	f.fill()
	f.tokens["one"], f.tokens["two"] = "kigumi-payments", "kigumi-payments"
	file := filepath.Join(t.TempDir(), "token")
	os.WriteFile(file, []byte("one"), 0o600)
	g := rigFor(t, fmt.Sprintf(`{"connections": [{"name": "vault", "address": %q, "auth": {"method": "token", "tokenFile": %q}, "defaults": {"mount": "secret"}, "allow": [{"owners": ["payments"], "paths": ["teams/payments"]}]}]}`, f.srv.URL, file))
	g.stores["payments"] = store("group:default/payments", "vault", "teams/payments/prod", nil)
	if s := g.lookup("payments", "github")[0]; s.State != "found" {
		t.Errorf("%+v", s)
	}
	os.WriteFile(file, []byte("two"), 0o600)
	f.set(func() { delete(f.tokens, "one") })
	if s := g.lookup("payments", "github")[0]; s.State != "found" {
		t.Errorf("%+v", s)
	}
	g.s.close(t.Context())
	if f.revoked != 0 {
		t.Error("someone else's token was revoked")
	}
	if h := g.store("strong"); h.Reason != "badParameter" {
		t.Errorf("a role with one token: %+v", h)
	}
}

func TestConfig(t *testing.T) {
	one := func(more string) string {
		return `{"connections": [{"name": "vault", "address": "https://v.example.com", "auth": {"method": "kubernetes"}` + more + `}]}`
	}
	if _, err := parseConfig([]byte(one(`, "allow": ` + limits))); err != nil {
		t.Fatal(err)
	}
	for want, cfg := range map[string]string{
		"connections: 1 to":     `{"connections": []}`,
		"unknown field":         one(`, "token": "x"`),
		"used twice":            `{"connections": [{"name": "a", "address": "https://v", "auth": {"method": "kubernetes"}}, {"name": "a", "address": "https://v", "auth": {"method": "kubernetes"}}]}`,
		"https is required":     `{"connections": [{"name": "a", "address": "http://vault.example.com", "auth": {"method": "kubernetes"}}]}`,
		"only a scheme":         `{"connections": [{"name": "a", "address": "https://u:p@vault.example.com", "auth": {"method": "kubernetes"}}]}`,
		"auth.method":           `{"connections": [{"name": "a", "address": "https://v", "auth": {"method": "userpass"}}]}`,
		"tokenFile is required": `{"connections": [{"name": "a", "address": "https://v", "auth": {"method": "token"}}]}`,
		"defaults.role goes":    `{"connections": [{"name": "a", "address": "https://v", "auth": {"method": "token", "tokenFile": "/t"}, "defaults": {"role": "x"}}]}`,
		`type "consul"`:         one(`, "type": "consul"`),
		"allow[0]":              one(`, "allow": [{"owners": ["*/*"], "paths": ["teams/{owner.name}"]}]`),
		"caFile":                one(`, "caFile": "/no/such/file"`),
		"address: only":         `{"connections": [{"name": "a", "address": "https://v.example.com?", "auth": {"method": "kubernetes"}}]}`,
		"too like":              `{"connections": [{"name": "a-1", "address": "https://v", "auth": {"method": "kubernetes"}}, {"name": "a1", "address": "https://v", "auth": {"method": "kubernetes"}}]}`,
	} {
		s := newServer(testToken, "http://core")
		if err := s.applyConfig([]byte(cfg)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("want %q, got %v", want, err)
		}
	}
	// A config that is refused leaves the last one in place.
	g := newRig(t)
	if rec := g.do("PUT", "/_kigumi/config", `{}`); rec.Code != 400 {
		t.Fatal(rec.Code)
	}
	if h := g.store("payments"); h.State != "ready" {
		t.Errorf("%+v", h)
	}
}

func TestHealth(t *testing.T) {
	g := newRig(t)
	see := func() string { return g.do("GET", "/_kigumi/health", "").Body.String() }
	g.s.checkVaults(t.Context())
	if s := see(); !strings.Contains(s, `"ConnectionVault"`) || !strings.Contains(s, "Reachable") {
		t.Error(s)
	}
	g.vault.set(func() { g.vault.health = 503 })
	g.s.checkVaults(t.Context())
	rec := g.do("GET", "/_kigumi/health", "")
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "sealed") {
		t.Errorf("%d %s", rec.Code, rec.Body)
	}
}

func TestMetrics(t *testing.T) {
	readme, err := os.ReadFile("README.md")
	if err != nil {
		t.Fatal(err)
	}
	g := newRig(t)
	g.lookup("payments", "github", "nope")
	g.do("GET", "/_kigumi/manifest", "")
	body, _ := io.ReadAll(g.do("GET", "/_kigumi/metrics", "").Body)
	if !strings.Contains(string(body), `secret_store_vault_requests_total{connection="vault",operation="metadata",result="not_found"} 1`) || strings.Contains(string(body), "github") {
		t.Errorf("%s", body)
	}
	if missing, extra := metrics.Undocumented(g.s.metrics.reg, string(readme)); len(missing)+len(extra) > 0 {
		t.Errorf("README.md metrics: missing %v, no such metric %v", missing, extra)
	}
}

func TestOutages(t *testing.T) {
	g := newRig(t)
	faults, core := coretest.Break(t, contracts, g.core.URL)
	jwt := g.s.vaults[0].auth.TokenFile
	g.start(core, fmt.Sprintf(`{"connections": [{"name": "vault", "address": %q, "auth": {"method": "jwt", "tokenFile": %q}, "defaults": {"mount": "secret"}, "allow": %s}]}`, g.vault.srv.URL, jwt, limits))
	g.do("GET", "/_kigumi/manifest", "")
	coretest.Outages(t, contracts, g.s, faults, map[string]plugintest.Outage{
		"catalog.v1": {Request: func() *http.Request {
			return httptest.NewRequest("GET", base+"/secrets?store=secretstore:default/payments", nil)
		}},
	})
}
