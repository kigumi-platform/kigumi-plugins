package main

import (
	"cmp"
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
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/identity"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/store"
	"kigumi.sadman.xyz/kigumi/spec/plugintest"
)

const (
	testToken = "test-token"
	testKid   = "k1"
)

// contracts checks every response the tests get against the plugin
// protocol, the calendar-source.v1 and catalog-entity-ui.v1 contracts and
// the plugin's own API document.
var contracts = plugintest.New(testToken).
	Provides(sourceCapability, extensionCapability).
	API(defaultMount, openapiDoc, "/openapi.yml").
	Config("README.md")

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

func TestMain(m *testing.M) {
	slog.SetDefault(slog.New(slog.NewTextHandler(io.Discard, nil)))
	os.Exit(contracts.Main(m))
}

// fakeSource is a calendar-source.v1 provider behind the fake core.
type fakeSource struct {
	name   string
	title  string // as core lists it; "" is the name
	status string // as core lists it; "" is ready
	code   int    // what its events answer; 0 is 200
	answer string // the 200 body
	// cacheControl is its answer's Cache-Control; gate, when set, holds
	// each answer until it can receive.
	cacheControl string
	gate         chan struct{}
	asked        []string
}

// fakeCore serves core's JWKS, the catalog's schedules and the
// calendar-source.v1 providers.
type fakeCore struct {
	srv *httptest.Server
	pub ed25519.PublicKey

	mu sync.Mutex
	// schedules are the catalog's Schedule entities, by who may read
	// them: "" for everyone, else only that sub.
	schedules []fakeSchedule
	// incomplete is the catalog not having read every source.
	incomplete bool
	noCatalog  bool
	sources    []*fakeSource
	// noProviders answers the provider list with an error.
	noProviders bool
	// catalogAs is who the schedules were listed as.
	catalogAs []string
}

type fakeSchedule struct {
	only   string
	entity map[string]any
}

func newFakeCore(t *testing.T, pub ed25519.PublicKey) *fakeCore {
	t.Helper()
	f := &fakeCore{pub: pub}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if gate := f.gateFor(r.URL.Path); gate != nil {
			<-gate
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		if r.URL.Path == "/_kigumi/jwks" {
			json.NewEncoder(w).Encode(map[string]any{"keys": []map[string]string{
				{"kty": "OKP", "crv": "Ed25519", "kid": testKid, "x": base64.RawURLEncoding.EncodeToString(f.pub)},
			}})
			return
		}
		if r.Header.Get("Authorization") != "Bearer "+testToken {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		sub := subOf(r.Header.Get(identity.Header))
		switch {
		case r.URL.Path == "/_kigumi/cap/catalog.v1/entities" && f.noCatalog:
			w.WriteHeader(http.StatusNotFound)
			w.Write([]byte(`{"error":{"code":"capability_not_found","message":"no provider for capability catalog.v1"}}`))
		case r.URL.Path == "/_kigumi/cap/catalog.v1/entities" && r.URL.Query().Get("kind") == scheduleKind:
			f.catalogAs = append(f.catalogAs, sub)
			items := []map[string]any{}
			for _, s := range f.schedules {
				if s.only == "" || s.only == sub {
					items = append(items, s.entity)
				}
			}
			json.NewEncoder(w).Encode(map[string]any{"items": items, "total": len(items), "complete": !f.incomplete})
		case r.URL.Path == "/_kigumi/providers/"+sourceCapability:
			if f.noProviders {
				w.WriteHeader(http.StatusBadGateway)
				w.Write([]byte(`{"error":{"code":"bad_gateway","message":"core is unwell"}}`))
				return
			}
			items := []map[string]string{}
			for _, s := range f.sources {
				st := s.status
				if st == "" {
					st = "ready"
				}
				items = append(items, map[string]string{"name": s.name, "title": cmp.Or(s.title, s.name), "status": st})
			}
			json.NewEncoder(w).Encode(map[string]any{"items": items})
		case strings.HasPrefix(r.URL.Path, "/_kigumi/cap/"+sourceCapability+"@"):
			name, op, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/_kigumi/cap/"+sourceCapability+"@"), "/")
			for _, s := range f.sources {
				if s.name != name || op != "events" {
					continue
				}
				s.asked = append(s.asked, sub+" "+r.URL.RawQuery)
				if s.cacheControl != "" {
					w.Header().Set("Cache-Control", s.cacheControl)
				}
				if s.code != 0 {
					w.WriteHeader(s.code)
					w.Write([]byte(`{"error":{"code":"source_unavailable","message":"the feed is down"}}`))
					return
				}
				w.Write([]byte(s.answer))
				return
			}
			w.WriteHeader(http.StatusNotFound)
			w.Write([]byte(`{"error":{"code":"capability_not_found","message":"x"}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
			w.Write([]byte(`{"error":{"code":"not_found","message":"` + r.URL.Path + `"}}`))
		}
	}))
	t.Cleanup(f.srv.Close)
	return f
}

// gateFor answers the gate of the source path asks, if any.
func (f *fakeCore) gateFor(path string) chan struct{} {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, s := range f.sources {
		if strings.HasPrefix(path, "/_kigumi/cap/"+sourceCapability+"@"+s.name+"/") {
			return s.gate
		}
	}
	return nil
}

// asked answers how many times source was asked.
func (f *fakeCore) asked(s *fakeSource) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(s.asked)
}

// subOf reads the sub of an identity token without checking it, as the
// fake core trusts the plugin.
func subOf(raw string) string {
	var c jwt.MapClaims
	if _, _, err := jwt.NewParser().ParseUnverified(raw, &c); err != nil {
		return ""
	}
	s, _ := c["sub"].(string)
	return s
}

type rig struct {
	t    *testing.T
	s    *server
	core *fakeCore
	key  ed25519.PrivateKey
	dir  string
}

// newRig is a configured plugin with config, or {} when empty.
func newRig(t *testing.T, config string) *rig {
	t.Helper()
	pub, key, _ := ed25519.GenerateKey(rand.Reader)
	core := newFakeCore(t, pub)
	dir := t.TempDir()
	s := newServer(defaultPluginName, testToken, testDB(t, dir), core.srv.URL)
	g := &rig{t: t, s: s, core: core, key: key, dir: dir}
	if config == "" {
		config = "{}"
	}
	if rec := g.do("PUT", "/_kigumi/config", config, nil, nil); rec.Code != http.StatusNoContent {
		t.Fatalf("config: %d %s", rec.Code, rec.Body)
	}
	return g
}

// who describes the identity core signs for a request.
type who struct {
	sub   string
	guest bool
}

var (
	alice = who{sub: "user:default/alice"}
	guest = who{sub: "user:default/guest", guest: true}
	robot = who{sub: "serviceaccount:default/ci"}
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
		req.Header.Set(identity.Header, g.identity(*as))
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	contracts.Handler(g.s).ServeHTTP(rec, req)
	return rec
}

// eventsAnswer is what /events answers.
type eventsAnswer struct {
	Layers      []shownLayer  `json:"layers"`
	Events      []event       `json:"events"`
	Complete    bool          `json:"complete"`
	Unavailable []unavailable `json:"unavailable"`
}

// events asks /events as w for query, wanting 200.
func (g *rig) events(w who, query string) eventsAnswer {
	g.t.Helper()
	rec := g.do("GET", "/api/calendar/events?"+query, "", &w, nil)
	if rec.Code != http.StatusOK {
		g.t.Fatalf("events?%s: %d %s", query, rec.Code, rec.Body)
	}
	var a eventsAnswer
	if err := json.Unmarshal(rec.Body.Bytes(), &a); err != nil {
		g.t.Fatal(err)
	}
	return a
}

// newSchedule is a Schedule entity.
func newSchedule(ns, name, owner string, spec map[string]any) map[string]any {
	return map[string]any{
		"apiVersion": "kigumi/v1", "kind": "Schedule",
		"metadata":  map[string]any{"name": name, "namespace": ns},
		"spec":      spec,
		"relations": []map[string]string{{"type": "ownedBy", "targetRef": owner}},
	}
}
