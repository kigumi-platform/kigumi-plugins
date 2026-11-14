package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"kigumi.sadman.xyz/kigumi/spec/plugintest"
)

const (
	testToken = "tok-123"
	testKid   = "k1"
)

// contracts checks every response the tests get against the plugin
// protocol, the notify.v1 and inbox.v1 contracts and the plugin's own API
// document.
var contracts = plugintest.New(testToken).
	Provides("notify.v1", "inbox.v1").
	API(defaultMount, openapiDoc, "/openapi.yml").
	Config("README.md")

func TestMain(m *testing.M) {
	slog.SetDefault(slog.New(slog.NewTextHandler(io.Discard, nil)))
	os.Exit(contracts.Main(m))
}

// fakeCore serves core's JWKS, the notification topics and the catalog's
// groups: groups nil means no catalog.
type fakeCore struct {
	srv *httptest.Server
	pub ed25519.PublicKey

	mu          sync.Mutex
	topics      []map[string]any
	topicCalls  int
	groups      map[string][]string // group ref -> member refs
	down        bool
	groupLookup int
}

func newFakeCore(t *testing.T, pub ed25519.PublicKey) *fakeCore {
	t.Helper()
	f := &fakeCore{pub: pub, topics: []map[string]any{
		{"plugin": "auth-token", "id": "token-expiring", "title": "Token expiring", "description": "x"},
		{"plugin": "auth-token", "id": "token-leaked", "title": "Token leaked", "description": "x", "required": true},
	}}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		if r.Header.Get("Authorization") != "Bearer "+testToken && r.URL.Path != jwksPathOnCore {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch {
		case r.URL.Path == jwksPathOnCore:
			json.NewEncoder(w).Encode(map[string]any{"keys": []map[string]string{
				{"kty": "OKP", "crv": "Ed25519", "kid": testKid, "x": base64.RawURLEncoding.EncodeToString(f.pub)},
			}})
		case f.down:
			w.WriteHeader(http.StatusBadGateway)
		case r.URL.Path == topicsPath:
			f.topicCalls++
			json.NewEncoder(w).Encode(map[string]any{"items": f.topics})
		case strings.HasPrefix(r.URL.Path, "/_kigumi/cap/catalog.v1/entities/group/"):
			f.groupLookup++
			if f.groups == nil {
				w.WriteHeader(http.StatusNotFound)
				w.Write([]byte(`{"error":{"code":"capability_not_found","message":"no provider for capability catalog.v1"}}`))
				return
			}
			ns, name, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/_kigumi/cap/catalog.v1/entities/group/"), "/")
			members, ok := f.groups["group:"+ns+"/"+name]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				w.Write([]byte(`{"error":{"code":"not_found","message":"no such entity"}}`))
				return
			}
			rels := []map[string]string{{"type": "childOf", "targetRef": "group:default/eng"}}
			for _, m := range members {
				rels = append(rels, map[string]string{"type": "hasMember", "targetRef": m})
			}
			json.NewEncoder(w).Encode(map[string]any{"kind": "Group", "metadata": map[string]string{"name": name}, "relations": rels})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(f.srv.Close)
	return f
}

// rig is a server wired to a fake core.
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
	s, err := newServer(defaultPluginName, testToken, dir, core.srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	g := &rig{t: t, s: s, core: core, key: key, dir: dir, now: time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)}
	s.now = func() time.Time { return g.now }
	return g
}

// who describes the identity core signs for a request.
type who struct {
	sub   string
	guest bool
}

var (
	alice = who{sub: "user:default/alice"}
	bob   = who{sub: "user:default/bob"}
)

// identity signs w's identity for the plugin, as core does.
func (g *rig) identity(w who) string {
	g.t.Helper()
	c := jwt.MapClaims{"iss": "kigumi", "aud": defaultPluginName, "sub": w.sub, "iat": time.Now().Unix(), "exp": time.Now().Add(time.Minute).Unix()}
	if w.guest {
		c["guest"] = true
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
		req.Header.Set(identityHeader, g.identity(*as))
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	contracts.Handler(g.s).ServeHTTP(rec, req)
	return rec
}

// send sends body as plugin.
func (g *rig) send(plugin, body string) *httptest.ResponseRecorder {
	g.t.Helper()
	return g.do("POST", sendPath, body, nil, map[string]string{"X-Kigumi-Caller": plugin})
}

// inbox answers w's inbox as the plugin's API lists it.
func (g *rig) inbox(w who) (items []map[string]any, unread int) {
	g.t.Helper()
	rec := g.do("GET", "/api/notifications/notifications", "", &w, nil)
	if rec.Code != http.StatusOK {
		g.t.Fatalf("inbox: %d %s", rec.Code, rec.Body)
	}
	var out struct {
		Items  []map[string]any `json:"items"`
		Unread int              `json:"unread"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		g.t.Fatal(err)
	}
	return out.Items, out.Unread
}

func errCode(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	var e struct {
		Error struct{ Code string } `json:"error"`
	}
	json.Unmarshal(rec.Body.Bytes(), &e)
	return e.Error.Code
}
