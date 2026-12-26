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
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/catalog"
	records "kigumi.sadman.xyz/kigumi-plugins/sdk/go/store"
	"kigumi.sadman.xyz/kigumi/spec/plugintest"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/identity"
)

const (
	testToken = "tok-123"
	testKid   = "k1"
)

// contracts checks every response the tests get against the plugin
// protocol, the notify.v1 and inbox.v1 contracts and the plugin's own API
// document.
var contracts = plugintest.New(testToken).
	Provides("notify.v1", "inbox.v1", "entity-validator.v1", "calendar-source.v1", "badge.v1").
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
	noProviders bool // the providers of notify-channel.v1 are not found, as with no plugin delivering
	topics      []map[string]any
	topicCalls  int
	groups      map[string][]string // group ref -> member refs
	down        bool
	groupLookup int
	groupEmails map[string]string // group ref -> profile.email
	emails      map[string]string // user ref -> profile.email
	zones       map[string]string // user or group ref -> profile.timezone
	chosen      map[string]string // user ref -> the zone they chose (core's preferences)
	// channels are the notify-channel.v1 providers; channelStatus is what
	// their deliveries answer (202 when 0), delivered what they got.
	channels      []fakeChannel
	channelStatus int
	delivered     []map[string]any
	// perms nil is no permission.v1 provider; else "<sub> <permission>".
	perms map[string]bool
	// policies are the catalog's NotificationPolicy entities; nil is a
	// catalog that does not load the kind. policyAs is who asked for them.
	policies []map[string]any
	policyAs []string
	// schedules are the catalog's Schedule entities.
	schedules []map[string]any
	// incomplete are the kinds the catalog lists as not having read
	// every source yet.
	incomplete map[string]bool
	// noCatalog answers entity lists as core does with no catalog installed.
	noCatalog bool
	// events are the events the plugin published.
	events []map[string]any
	// statuses are the conditions the plugin reported, by entity path
	// (kind/namespace/name) and type, as the catalog keeps them.
	statuses map[string]map[string]catalog.Condition
	// status is core's /_kigumi/status answer, for platform health.
	status string
}

type fakeChannel struct {
	plugin, id, address string
	destinations        []string
	// allowed are the groups each destination allows; "*" when not set.
	allowed map[string][]string
	// starting answers what it is with 503, as core does for a provider
	// not up yet; incomplete says it has not listed every destination.
	starting   bool
	incomplete bool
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
		if r.Header.Get("Authorization") != "Bearer "+testToken && r.URL.Path != "/_kigumi/jwks" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch {
		case r.URL.Path == "/_kigumi/jwks":
			json.NewEncoder(w).Encode(map[string]any{"keys": []map[string]string{
				{"kty": "OKP", "crv": "Ed25519", "kid": testKid, "x": base64.RawURLEncoding.EncodeToString(f.pub)},
			}})
		case f.down:
			w.WriteHeader(http.StatusBadGateway)
		case r.URL.Path == "/_kigumi/status":
			w.Write([]byte(f.status))
		case r.URL.Path == "/_kigumi/plugins":
			w.Write([]byte(`[{"name":"ui-shell","mount":"/home","provides":["ui.v1"]},{"name":"notifications","mount":"/notifications","provides":["notify.v1"]}]`))
		case r.URL.Path == "/_kigumi/cap/catalog.v1/entities" && f.noCatalog:
			w.WriteHeader(http.StatusNotFound)
			w.Write([]byte(`{"error":{"code":"capability_not_found","message":"no provider for capability catalog.v1"}}`))
		case r.URL.Path == "/_kigumi/cap/catalog.v1/entities" && r.URL.Query().Get("kind") == policyKind:
			f.policyAs = append(f.policyAs, r.Header.Get(identity.Header))
			if f.policies == nil {
				w.WriteHeader(http.StatusBadRequest)
				w.Write([]byte(`{"error":{"code":"bad_filter","message":"unknown kind"}}`))
				return
			}
			json.NewEncoder(w).Encode(map[string]any{"items": f.policies, "total": len(f.policies), "complete": !f.incomplete[policyKind]})
		case r.URL.Path == "/_kigumi/cap/catalog.v1/entities" && r.URL.Query().Get("kind") == scheduleKind:
			json.NewEncoder(w).Encode(map[string]any{"items": orEmpty(f.schedules), "total": len(f.schedules), "complete": !f.incomplete[scheduleKind]})
		case r.URL.Path == "/_kigumi/events" && r.Method == http.MethodPost:
			var in struct{ Events []map[string]any }
			json.NewDecoder(r.Body).Decode(&in)
			f.events = append(f.events, in.Events...)
			w.WriteHeader(http.StatusAccepted)
			w.Write([]byte(`{"items":[]}`))
		case strings.HasPrefix(r.URL.Path, "/_kigumi/cap/entity-status.v1/entities/"):
			ref := strings.TrimPrefix(r.URL.Path, "/_kigumi/cap/entity-status.v1/entities/")
			var in struct{ Conditions []catalog.Condition }
			json.NewDecoder(r.Body).Decode(&in)
			if f.statuses == nil {
				f.statuses = map[string]map[string]catalog.Condition{}
			}
			delete(f.statuses, ref) // a report replaces all the plugin reported
			for _, c := range in.Conditions {
				if f.statuses[ref] == nil {
					f.statuses[ref] = map[string]catalog.Condition{}
				}
				f.statuses[ref][c.Type] = c
			}
			w.WriteHeader(http.StatusNoContent)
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
			json.NewEncoder(w).Encode(map[string]any{"kind": "Group", "metadata": map[string]string{"name": name},
				"spec": map[string]any{"profile": map[string]string{"email": f.groupEmails["group:"+ns+"/"+name], "timezone": f.zones["group:"+ns+"/"+name]}}, "relations": rels})
		case strings.HasPrefix(r.URL.Path, "/_kigumi/cap/catalog.v1/entities/user/default/"):
			ref := "user:default/" + strings.TrimPrefix(r.URL.Path, "/_kigumi/cap/catalog.v1/entities/user/default/")
			email, ok := f.emails[ref]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				w.Write([]byte(`{"error":{"code":"not_found","message":"no such entity"}}`))
				return
			}
			json.NewEncoder(w).Encode(map[string]any{"kind": "User", "spec": map[string]any{"profile": map[string]string{"email": email, "displayName": "Someone", "timezone": f.zones[ref]}}})
		case r.URL.Path == "/_kigumi/users/preferences":
			items := []map[string]any{}
			for _, u := range r.URL.Query()["user"] {
				if z := f.chosen[u]; z != "" {
					items = append(items, map[string]any{"user": u, "preferences": map[string]string{"timezone": z}})
				}
			}
			json.NewEncoder(w).Encode(map[string]any{"items": items})
		case r.URL.Path == "/_kigumi/providers/"+channelCapability && f.noProviders:
			w.WriteHeader(http.StatusNotFound)
			w.Write([]byte(`{"error":{"code":"not_found","message":"no such capability"}}`))
		case r.URL.Path == "/_kigumi/providers/"+channelCapability:
			items := []map[string]string{}
			for _, c := range f.channels {
				items = append(items, map[string]string{"name": c.plugin, "status": "ready"})
			}
			json.NewEncoder(w).Encode(map[string]any{"items": items})
		case strings.HasPrefix(r.URL.Path, "/_kigumi/cap/notify-channel.v1@"):
			plugin, op, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/_kigumi/cap/notify-channel.v1@"), "/")
			for _, c := range f.channels {
				if c.plugin != plugin {
					continue
				}
				if op == "channel" && c.starting {
					w.WriteHeader(http.StatusServiceUnavailable)
					w.Write([]byte(`{"error":{"code":"provider_unavailable","message":"x"}}`))
					return
				}
				if op == "channel" {
					dests := []map[string]any{}
					for _, d := range c.destinations {
						groups := c.allowed[d]
						if groups == nil {
							groups = []string{"*"}
						}
						dests = append(dests, map[string]any{"name": d, "groups": groups})
					}
					json.NewEncoder(w).Encode(map[string]any{"id": c.id, "title": c.id, "address": c.address, "destinations": dests, "complete": !c.incomplete})
					return
				}
				var d map[string]any
				json.NewDecoder(r.Body).Decode(&d)
				if op == "preview" {
					// Email channels show their messages; others have no preview.
					if c.address != "email" {
						w.WriteHeader(http.StatusNotFound)
						w.Write([]byte(`{"error":{"code":"not_found","message":"no preview"}}`))
						return
					}
					n := d["notification"].(map[string]any)
					json.NewEncoder(w).Encode(map[string]any{"kind": "email", "secret": "x", "body": n["title"],
						"headers": []map[string]string{{"name": "To", "value": d["to"].(map[string]any)["email"].(string)}}})
					return
				}
				d["plugin"] = plugin
				d["traceparent"] = r.Header.Get("traceparent")
				f.delivered = append(f.delivered, d)
				switch f.channelStatus {
				case 0, http.StatusAccepted:
					w.WriteHeader(http.StatusAccepted)
					w.Write([]byte(`{"message":"250 OK"}`))
				default:
					w.WriteHeader(f.channelStatus)
					w.Write([]byte(`{"error":{"code":"x","message":"channel says no"}}`))
				}
				return
			}
			w.WriteHeader(http.StatusNotFound)
			w.Write([]byte(`{"error":{"code":"capability_not_found","message":"none"}}`))
		case r.URL.Path == "/_kigumi/cap/permission.v1/authorize":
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
	now  time.Time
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

func newRig(t *testing.T) *rig {
	t.Helper()
	return newRigOn(t, testDB(t, t.TempDir()))
}

// newRigOn is newRig with the plugin's store db, such as another replica's.
func newRigOn(t *testing.T, db *records.DB) *rig {
	t.Helper()
	pub, key, _ := ed25519.GenerateKey(rand.Reader)
	core := newFakeCore(t, pub)
	s := newServer(defaultPluginName, testToken, db, core.srv.URL, "https://kigumi.example.com")
	g := &rig{t: t, s: s, core: core, key: key, now: time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)}
	s.now = func() time.Time { return g.now }
	s.sends.SetNow(s.now)
	s.started = g.now
	return g
}

// who describes the identity core signs for a request.
type who struct {
	sub    string
	guest  bool
	groups []string
}

var (
	alice = who{sub: "user:default/alice", groups: []string{"group:default/dev"}}
	bob   = who{sub: "user:default/bob"}
)

// identity signs w's identity for the plugin, as core does.
func (g *rig) identity(w who) string {
	g.t.Helper()
	c := jwt.MapClaims{"iss": "kigumi", "aud": defaultPluginName, "sub": w.sub, "iat": time.Now().Unix(), "exp": time.Now().Add(time.Minute).Unix(), "groups": w.groups}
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

// schedule puts a Schedule named name in default into the catalog, with
// spec as JSON, and makes the hub read the schedules again.
func (g *rig) schedule(name, spec string) {
	g.t.Helper()
	var sp map[string]any
	if err := json.Unmarshal([]byte(spec), &sp); err != nil {
		g.t.Fatal(err)
	}
	g.core.mu.Lock()
	g.core.schedules = slices.DeleteFunc(g.core.schedules, func(p map[string]any) bool { return p["metadata"].(map[string]any)["name"] == name })
	g.core.schedules = append(g.core.schedules, map[string]any{"apiVersion": "kigumi/v1", "kind": "Schedule",
		"metadata": map[string]any{"name": name, "namespace": "default"}, "spec": sp})
	g.core.mu.Unlock()
	g.s.schedules.Forget()
}

// policy puts a NotificationPolicy named name in default into the catalog,
// with spec as JSON, and makes the hub read the policies again.
func (g *rig) policy(name, spec string) {
	g.t.Helper()
	var sp map[string]any
	if err := json.Unmarshal([]byte(spec), &sp); err != nil {
		g.t.Fatal(err)
	}
	g.core.mu.Lock()
	g.core.policies = slices.DeleteFunc(g.core.policies, func(p map[string]any) bool { return p["metadata"].(map[string]any)["name"] == name })
	g.core.policies = append(g.core.policies, map[string]any{"apiVersion": "notify.kigumi/v1", "kind": "NotificationPolicy",
		"metadata": map[string]any{"name": name, "namespace": "default"}, "spec": sp})
	g.core.mu.Unlock()
	g.s.policies.Forget()
}
