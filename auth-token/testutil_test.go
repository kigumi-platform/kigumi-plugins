package main

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"kigumi.sadman.xyz/kigumi/spec/plugintest"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/identity"
	records "kigumi.sadman.xyz/kigumi-plugins/sdk/go/store"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/store/storetest"
)

const (
	testToken = "tok-123"
	testKid   = "k1"
)

// contracts checks every response the tests get against the plugin
// protocol, the auth.v1 contract and the plugin's own API document.
var contracts = plugintest.New(testToken).
	Provides("auth.v1", "catalog-entity-ui.v1", "cli-login.v1", "token-exchange.v1", "entity-validator.v1").
	API(defaultMount, openapiDoc, "/openapi.yml").
	Config("README.md")

func TestMain(m *testing.M) {
	slog.SetDefault(slog.New(slog.NewTextHandler(io.Discard, nil)))
	os.Exit(contracts.Main(m))
}

// fakeCore serves core's JWKS and permission.v1: perms nil means nobody
// provides it; otherwise it allows the permissions perms names for the
// subject of the identity sent.
type fakeCore struct {
	srv *httptest.Server
	pub ed25519.PublicKey

	mu     sync.Mutex
	perms  map[string]bool // "<sub> <permission>"
	down   bool
	active map[string]time.Time // users core knows active, and when
	// accounts are the service accounts in the catalog; nil is no catalog.
	// rules are their spec.federation, by sub.
	accounts map[string]account
	rules    map[string][]map[string]any
	sign     func(w who) string // signs an identity for the plugin
	// notes are the notifications sent through notify.v1; noNotify is
	// nobody providing it.
	notes    []map[string]any
	noNotify bool
	// refuse are the answers, "<status> <Retry-After>", notify.v1 gives
	// before it takes one; slept are the waits before trying again.
	refuse []string
	slept  []time.Duration
}

func newFakeCore(t *testing.T, pub ed25519.PublicKey) *fakeCore {
	t.Helper()
	f := &fakeCore{pub: pub}
	f.srv = httptest.NewServer(contracts.Core(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		switch r.URL.Path {
		case "/_kigumi/jwks":
			json.NewEncoder(w).Encode(map[string]any{"keys": []map[string]string{
				{"kty": "OKP", "crv": "Ed25519", "kid": testKid, "x": base64.RawURLEncoding.EncodeToString(f.pub)},
			}})
		case "/_kigumi/users/activity":
			if f.down {
				w.WriteHeader(http.StatusBadGateway)
				return
			}
			items := []map[string]any{}
			for _, u := range r.URL.Query()["user"] {
				if at, ok := f.active[u]; ok {
					items = append(items, map[string]any{"user": u, "lastActive": at, "until": at.Add(30 * 24 * time.Hour)})
				}
			}
			json.NewEncoder(w).Encode(map[string]any{"items": items})
		case serviceIdentitiesPath:
			var in struct{ Sub string }
			json.NewDecoder(r.Body).Decode(&in)
			a, ok := f.accounts[in.Sub]
			switch {
			case f.down:
				w.WriteHeader(http.StatusServiceUnavailable)
			case r.Header.Get("Authorization") != "Bearer "+testToken:
				w.WriteHeader(http.StatusUnauthorized)
			case !strings.HasPrefix(in.Sub, accountPrefix):
				w.WriteHeader(http.StatusBadRequest)
			case !ok:
				w.WriteHeader(http.StatusNotFound)
			default:
				json.NewEncoder(w).Encode(map[string]any{"identity": f.sign(who{sub: a.Sub, groups: a.Groups}), "expiresAt": time.Now().Add(time.Minute), "account": a})
			}
		case catalogEntities:
			if f.accounts == nil {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			if r.URL.Query().Get("kind") != "serviceaccount" {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			items := []map[string]any{}
			for _, a := range f.accounts {
				_, name, _ := strings.Cut(a.Sub, "/")
				items = append(items, map[string]any{"kind": "ServiceAccount", "metadata": map[string]string{"namespace": "default", "name": name, "title": a.Name},
					"relations": []map[string]string{{"type": "ownedBy", "targetRef": a.Owner}}})
			}
			json.NewEncoder(w).Encode(map[string]any{"items": items, "total": len(items)})
		case "/_kigumi/plugins":
			w.Write([]byte(`[{"name":"catalog","mount":"/catalog"},{"name":"workflows","mount":"/workflows"},{"name":"auth-token","mount":"/tokens"}]`))
		case notifyPath:
			if f.noNotify {
				w.WriteHeader(http.StatusNotFound)
				w.Write([]byte(`{"error":{"code":"capability_not_found","message":"none"}}`))
				return
			}
			if len(f.refuse) > 0 {
				status, after, _ := strings.Cut(f.refuse[0], " ")
				f.refuse = f.refuse[1:]
				if after != "" {
					w.Header().Set("Retry-After", after)
				}
				code, _ := strconv.Atoi(status)
				w.WriteHeader(code)
				w.Write([]byte(`{"error":{"code":"unavailable","message":"x"}}`))
				return
			}
			var n map[string]any
			json.NewDecoder(r.Body).Decode(&n)
			f.notes = append(f.notes, n)
			w.WriteHeader(http.StatusAccepted)
			w.Write([]byte(`{"recipients":1}`))
		case "/_kigumi/permissions":
			if r.Header.Get("Authorization") != "Bearer "+testToken {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			w.Write([]byte(`{"items":[` +
				`{"name":"catalog.entity.read","description":"Read entities","resource":"catalog-entity","plugin":"catalog"},` +
				`{"name":"plugin.access","description":"Open the plugin","resource":"plugin","plugin":"kigumi"},` +
				`{"name":"workflows.run","description":"Run workflows","plugin":"workflows"},` +
				`{"name":"workflows.run","description":"Run workflows","plugin":"workflows-b"},` +
				`{"name":"workflows.view","description":"See workflows","plugin":"workflows"},` +
				`{"name":"auth-token.tokens.manage","description":"Manage tokens","plugin":"auth-token"}]}`))
		case "/_kigumi/cap/permission.v1/authorize":
			if f.down {
				w.WriteHeader(http.StatusBadGateway)
				return
			}
			if f.perms == nil {
				w.WriteHeader(http.StatusNotFound)
				w.Write([]byte(`{"error":{"code":"capability_not_found","message":"none"}}`))
				return
			}
			var in struct {
				Checks []struct{ Permission string } `json:"checks"`
			}
			json.NewDecoder(r.Body).Decode(&in)
			claims := jwt.MapClaims{}
			jwt.ParseWithClaims(r.Header.Get(identity.Header), claims, func(*jwt.Token) (any, error) { return f.pub, nil })
			sub, _ := claims["sub"].(string)
			var res []map[string]bool
			for _, c := range in.Checks {
				res = append(res, map[string]bool{"allow": f.perms[sub+" "+c.Permission]})
			}
			json.NewEncoder(w).Encode(map[string]any{"results": res})
		default:
			if rest, ok := strings.CutPrefix(r.URL.Path, catalogEntities+"/serviceaccount/"); ok && r.Method == http.MethodGet {
				sub := accountPrefix + rest
				a, found := f.accounts[sub]
				switch {
				case f.down:
					w.WriteHeader(http.StatusServiceUnavailable)
				case r.Header.Get(identity.Header) != "":
					w.WriteHeader(http.StatusBadRequest) // the plugin reads accounts as itself
				case !found:
					w.WriteHeader(http.StatusNotFound)
				default:
					_, name, _ := strings.Cut(rest, "/")
					json.NewEncoder(w).Encode(map[string]any{"apiVersion": "kigumi/v1", "kind": "ServiceAccount",
						"metadata": map[string]string{"namespace": "default", "name": name}, "spec": map[string]any{"owner": a.Owner, "federation": f.rules[sub]}})
				}
				return
			}
			http.NotFound(w, r)
		}
	})))
	t.Cleanup(f.srv.Close)
	return f
}

// rig is a configured server wired to a fake core.
type rig struct {
	t    *testing.T
	s    *server
	core *fakeCore
	key  ed25519.PrivateKey
	dir  string
	now  time.Time
}

func newRig(t *testing.T) *rig {
	t.Helper()
	pub, key, _ := ed25519.GenerateKey(rand.Reader)
	core := newFakeCore(t, pub)
	dir := t.TempDir()
	s := newServer(defaultPluginName, testToken, testDB(t, dir), dir, core.srv.URL)
	g := &rig{t: t, s: s, core: core, key: key, dir: dir, now: time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)}
	core.sign = func(w who) string { w.stale = true; return g.identity(w) }
	g.setClock(s)
	if err := s.applyConfig([]byte(`{}`)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(g.flushAudit)
	return g
}

// setClock has s go by g's clock, and not wait.
func (g *rig) setClock(s *server) {
	clock := func() time.Time { return g.now }
	s.now, s.store.now, s.logins.now, s.replays.Now = clock, clock, clock, clock
	s.sleep = func(d time.Duration) { g.core.mu.Lock(); g.core.slept = append(g.core.slept, d); g.core.mu.Unlock() }
}

// replicas are two replicas of the plugin on one PostgreSQL schema, with g's
// core and clock and the config given.
func (g *rig) replicas(config string) (a, b *rig) {
	g.t.Helper()
	url := storetest.Schema(g.t)
	one := func() *rig {
		db, err := records.Open(g.t.Context(), records.Options{URL: url, Migrations: migrations})
		if err != nil {
			g.t.Fatal(err)
		}
		g.t.Cleanup(func() { db.Close() })
		c := &rig{t: g.t, s: newServer(defaultPluginName, testToken, db, g.dir, g.core.srv.URL), core: g.core, key: g.key, dir: g.dir, now: g.now}
		g.setClock(c.s)
		if err := c.s.applyConfig([]byte(config)); err != nil {
			g.t.Fatal(err)
		}
		g.t.Cleanup(c.flushAudit)
		return c
	}
	return one(), one()
}

// flushAudit sends the audit events the plugin queued to the fake core.
func (g *rig) flushAudit() {
	g.t.Helper()
	if err := g.s.audit.Flush(context.Background()); err != nil {
		g.t.Errorf("audit events not sent: %v", err)
	}
}

// who describes the identity core signs for a request.
type who struct {
	sub, name, email, idp string
	groups                []string
	guest                 bool
	stale                 bool // signed in, but not recently
}

var alice = who{sub: "user:default/alice", name: "Alice", email: "alice@example.com", groups: []string{"group:default/dev"}, idp: "auth-basic"}
var bob = who{sub: "user:default/bob", name: "Bob", groups: []string{}, idp: "auth-oidc"}

// identity signs w's identity for the plugin, as core does.
func (g *rig) identity(w who) string {
	g.t.Helper()
	c := jwt.MapClaims{"iss": "kigumi", "aud": defaultPluginName, "sub": w.sub, "iat": time.Now().Unix(), "exp": time.Now().Add(time.Minute).Unix(),
		"groups": w.groups, "name": w.name, "email": w.email, "idp": w.idp}
	if w.guest {
		c["guest"] = true
	}
	if !w.stale && !w.guest {
		c["recentSignIn"] = true
	}
	tok := jwt.NewWithClaims(jwt.SigningMethodEdDSA, c)
	tok.Header["kid"] = testKid
	s, err := tok.SignedString(g.key)
	if err != nil {
		g.t.Fatal(err)
	}
	return s
}

// do sends a request through the contract checker. as is the user, or
// nil for none; hdr adds headers.
func (g *rig) do(method, path, body string, as *who, hdr map[string]string) *httptest.ResponseRecorder {
	g.t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+testToken)
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if as != nil {
		req.Header.Set(identity.Header, g.identity(*as))
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	contracts.Handler(g.s).ServeHTTP(rec, req)
	return rec
}

// create makes a token as w and answers it and its id.
func (g *rig) create(w who, body string) (string, string) {
	g.t.Helper()
	rec := g.do("POST", "/api/tokens/tokens", body, &w, nil)
	if rec.Code != http.StatusCreated {
		g.t.Fatalf("create: %d %s", rec.Code, rec.Body)
	}
	var out struct {
		Token string `json:"token"`
		Item  item   `json:"item"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		g.t.Fatal(err)
	}
	return out.Token, out.Item.ID
}

// authenticate asks the plugin about a request with the Authorization
// headers given and answers the identity's sub, "" for null.
func (g *rig) authenticate(auth ...string) string {
	g.t.Helper()
	body, _ := json.Marshal(map[string]any{"method": "GET", "path": "/api/x", "host": "kigumi.example.com",
		"headers": map[string]any{"Authorization": auth}})
	rec := g.do("POST", "/_kigumi/cap/auth.v1/authenticate", string(body), nil, nil)
	if rec.Code != http.StatusOK {
		g.t.Fatalf("authenticate: %d %s", rec.Code, rec.Body)
	}
	var out struct {
		Identity *authIdentity `json:"identity"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		g.t.Fatal(err)
	}
	if out.Identity == nil {
		return ""
	}
	return out.Identity.Sub
}

func errCode(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	var e struct {
		Error struct{ Code string } `json:"error"`
	}
	json.Unmarshal(rec.Body.Bytes(), &e)
	return e.Error.Code
}
