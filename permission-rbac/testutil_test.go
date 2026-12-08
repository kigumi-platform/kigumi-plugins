package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"kigumi.sadman.xyz/kigumi/spec/plugintest"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

const (
	testToken  = "test-token"
	testPlugin = "permission-rbac"
	testKid    = "k1"
)

// contracts checks every response the tests get against the plugin protocol,
// the permission.v1 and entity-validator.v1 contracts and the plugin's own API document.
var contracts = plugintest.New(testToken).
	Provides("permission.v1", "entity-validator.v1").
	API("/permissions", openapiDoc, "/openapi.yml").
	Config("README.md")

func TestMain(m *testing.M) {
	slog.SetDefault(slog.New(slog.NewTextHandler(io.Discard, nil)))
	os.Exit(contracts.Main(m))
}

// fakeCore serves a JWKS like core's /_kigumi/jwks.
type fakeCore struct {
	srv  *httptest.Server
	hits atomic.Int32

	mu   sync.Mutex
	keys map[string]ed25519.PublicKey
	down bool
	// perms is the body of /_kigumi/permissions, "" = 404; permsHits
	// counts its 200 answers.
	perms     string
	permsHits int
	// plugins is the body of /_kigumi/plugins, "" = 404.
	plugins string
	// entities are catalog.v1's entities by path below .../entities/,
	// such as component/default/pay; entityReads are the paths read.
	entities    map[string]string
	entityReads []string
}

func newFakeCore(t *testing.T) *fakeCore {
	t.Helper()
	f := &fakeCore{keys: map[string]ed25519.PublicKey{}}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.hits.Add(1)
		f.mu.Lock()
		defer f.mu.Unlock()
		if r.URL.Path == "/_kigumi/permissions" && f.perms != "" && !f.down {
			etag := fmt.Sprintf(`"%x"`, sha256.Sum256([]byte(f.perms)))
			w.Header().Set("ETag", etag)
			if r.Header.Get("If-None-Match") == etag {
				w.WriteHeader(http.StatusNotModified)
				return
			}
			f.permsHits++
			w.Write([]byte(f.perms))
			return
		}
		if r.URL.Path == "/_kigumi/plugins" && f.plugins != "" && !f.down {
			w.Write([]byte(f.plugins))
			return
		}
		if p, ok := strings.CutPrefix(r.URL.Path, "/_kigumi/cap/catalog.v1/entities/"); ok && f.entities != nil && !f.down {
			f.entityReads = append(f.entityReads, p+" full="+r.URL.Query().Get("full")+" identity="+r.Header.Get("X-Kigumi-Identity"))
			if e, ok := f.entities[p]; ok {
				w.Write([]byte(e))
				return
			}
			w.WriteHeader(http.StatusNotFound)
			w.Write([]byte(`{"error":{"code":"entity_not_found"}}`))
			return
		}
		if f.down || r.URL.Path != "/_kigumi/jwks" {
			http.Error(w, "down", http.StatusInternalServerError)
			return
		}
		var ks []map[string]string
		for kid, pub := range f.keys {
			ks = append(ks, map[string]string{"kty": "OKP", "crv": "Ed25519", "kid": kid, "x": base64.RawURLEncoding.EncodeToString(pub), "use": "sig", "alg": "EdDSA"})
		}
		// Junk entries must be ignored.
		ks = append(ks, map[string]string{"kty": "RSA", "kid": "rsa", "n": "AQAB"}, map[string]string{"kty": "OKP", "crv": "Ed25519", "kid": "short", "x": "AAAA"})
		json.NewEncoder(w).Encode(map[string]any{"keys": ks})
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeCore) jwksURL() string { return f.srv.URL + "/_kigumi/jwks" }

// addKey generates a key pair and publishes the public half under kid.
func (f *fakeCore) addKey(kid string) ed25519.PrivateKey {
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	f.mu.Lock()
	f.keys[kid] = pub
	f.mu.Unlock()
	return priv
}

func (f *fakeCore) setDown(d bool) { f.mu.Lock(); f.down = d; f.mu.Unlock() }

// claims describes a token to mint; zero values mean a valid default.
type tokenSpec struct {
	sub, aud, iss string
	groups        []string
	guest         bool
	name          string
	exp           time.Duration // relative to now; 0 = +5m
	kid           string
	method        jwt.SigningMethod
	key           any
	noExp         bool
}

func mint(t *testing.T, spec tokenSpec) string {
	t.Helper()
	if spec.aud == "" {
		spec.aud = testPlugin
	}
	if spec.iss == "" {
		spec.iss = "kigumi"
	}
	if spec.exp == 0 {
		spec.exp = 5 * time.Minute
	}
	if spec.kid == "" {
		spec.kid = testKid
	}
	if spec.method == nil {
		spec.method = jwt.SigningMethodEdDSA
	}
	c := jwt.MapClaims{
		"iss": spec.iss, "aud": spec.aud, "sub": spec.sub,
		"iat": time.Now().Unix(),
	}
	if !spec.noExp {
		c["exp"] = time.Now().Add(spec.exp).Unix()
	}
	if spec.groups != nil {
		c["groups"] = spec.groups
	}
	if spec.guest {
		c["guest"] = true
	}
	if spec.name != "" {
		c["name"] = spec.name
	}
	tok := jwt.NewWithClaims(spec.method, c)
	tok.Header["kid"] = spec.kid
	s, err := tok.SignedString(spec.key)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// fakeTicks lets tests drive the poll loop without sleeping.
type fakeTicks struct {
	ch       chan time.Time
	interval time.Duration
}

func (f *fakeTicks) newTicker(d time.Duration) (<-chan time.Time, func()) {
	f.interval = d
	return f.ch, func() {}
}

// rig is a server wired to a fake core with one signing key.
type rig struct {
	s    *server
	core *fakeCore
	key  ed25519.PrivateKey
}

func newRig(t *testing.T) *rig {
	t.Helper()
	core := newFakeCore(t)
	key := core.addKey(testKid)
	s := newServer(testPlugin, testToken, core.srv.URL, nil)
	s.newTicker = (&fakeTicks{ch: make(chan time.Time)}).newTicker
	t.Cleanup(s.Close)
	return &rig{s, core, key}
}

// token mints a valid token for sub (and groups) signed with the rig's key.
func (r *rig) token(t *testing.T, sub string, groups ...string) string {
	t.Helper()
	return mint(t, tokenSpec{sub: sub, groups: groups, key: r.key})
}

// configure writes files into a fresh directory and pushes a config for it.
func (r *rig) configure(t *testing.T, files map[string]string, extra string) string {
	t.Helper()
	dir := t.TempDir()
	for name, content := range files {
		write(t, dir+"/"+name, content)
	}
	r.push(t, dir, extra)
	return dir
}

func (r *rig) push(t *testing.T, dir, extra string) {
	t.Helper()
	b, _ := json.Marshal(dir)
	if err := r.s.applyConfig([]byte(`{"sources":[{"files":{"dir":` + string(b) + `}}]` + extra + `}`)); err != nil {
		t.Fatalf("applyConfig: %v", err)
	}
}

func call(h http.Handler, method, path, body, token string, hdr ...string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	for i := 0; i+1 < len(hdr); i += 2 {
		req.Header.Set(hdr[i], hdr[i+1])
	}
	rec := httptest.NewRecorder()
	contracts.Handler(h).ServeHTTP(rec, req)
	return rec
}

func errCode(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	var e struct {
		Error struct{ Code string } `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &e); err != nil {
		t.Fatalf("not an error body: %q", rec.Body.String())
	}
	return e.Error.Code
}

// Starter policies used by server tests: admins can do anything; alice reads
// policies; everyone reads catalog entities.
const testPolicies = `apiVersion: rbac.kigumi/v1
kind: Role
metadata: {name: admin}
spec: {permissions: ["*"]}
---
apiVersion: rbac.kigumi/v1
kind: Role
metadata: {name: policy-reader, description: "reads policies"}
spec: {permissions: [permission-rbac.policy.read]}
---
apiVersion: rbac.kigumi/v1
kind: RoleBinding
metadata: {name: admins}
spec: {role: admin, subjects: [group:default/admins]}
---
apiVersion: rbac.kigumi/v1
kind: RoleBinding
metadata: {name: alice-reads, description: "x"}
spec: {role: policy-reader, subjects: [user:default/alice]}
---
apiVersion: rbac.kigumi/v1
kind: Role
metadata: {name: viewer}
spec: {permissions: [catalog.entity.read]}
---
apiVersion: rbac.kigumi/v1
kind: RoleBinding
metadata: {name: everyone-views}
spec: {role: viewer, subjects: ["*"]}
---
apiVersion: rbac.kigumi/v1
kind: Policy
metadata: {name: lockdown}
spec:
  rules:
    - effect: deny
      subjects: [user:default/mallory]
      permissions: [catalog.entity.read]
      resources: {kinds: [component]}
      when: 'resource.spec.lifecycle == "production"'
    - effect: deny
      subjects: [user:default/mallory]
      permissions: [catalog.entity.read]
      when: 'context.?labels[?"env"].orValue("") == "prod"'
`

func jwtHS256() jwt.SigningMethod { return jwt.SigningMethodHS256 }
