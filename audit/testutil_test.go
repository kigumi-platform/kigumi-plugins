package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	golangjwt "github.com/golang-jwt/jwt/v5"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/auditsink"
	records "kigumi.sadman.xyz/kigumi-plugins/sdk/go/store"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/store/storetest"
	"kigumi.sadman.xyz/kigumi/spec/audit"
	"kigumi.sadman.xyz/kigumi/spec/plugintest"
)

const testToken = "test-token"

// contracts checks every response the tests get against the plugin
// protocol, the contracts it provides and its own API document.
var contracts = plugintest.New(testToken).Provides("audit-sink.v1", "catalog-entity-ui.v1", "picker.v1").
	API(defaultPrefix, openapiDoc, "/openapi.yml").Config("README.md")

func TestMain(m *testing.M) {
	slog.SetDefault(slog.New(slog.DiscardHandler))
	os.Exit(contracts.Main(m))
}

// fakeCore signs identities, answers permission checks by a rule, and
// takes audit events (through contracts.Core).
type fakeCore struct {
	srv  *httptest.Server
	key  ed25519.PrivateKey
	jwks map[string]any
	mu   sync.Mutex
	// allow decides each check: the permission, the resource's ref, the
	// user.
	allow func(perm, ref, sub string) bool
}

func newFakeCore(t *testing.T) *fakeCore {
	t.Helper()
	pub, key, _ := ed25519.GenerateKey(rand.Reader)
	f := &fakeCore{key: key, allow: func(string, string, string) bool { return true }}
	f.jwks = map[string]any{"keys": []map[string]string{{"kty": "OKP", "crv": "Ed25519", "kid": "k1", "x": base64.RawURLEncoding.EncodeToString(pub)}}}
	f.srv = httptest.NewServer(contracts.Core(http.HandlerFunc(f.handle)))
	t.Cleanup(f.srv.Close)
	return f
}

// identity is the identity core would send for sub.
func (f *fakeCore) identity(sub string, guest bool) string {
	claims := golangjwt.MapClaims{"iss": "kigumi", "aud": defaultPluginName, "sub": sub, "guest": guest, "exp": time.Now().Add(2 * time.Minute).Unix()}
	tok := golangjwt.NewWithClaims(golangjwt.SigningMethodEdDSA, claims)
	tok.Header["kid"] = "k1"
	out, err := tok.SignedString(f.key)
	if err != nil {
		panic(err)
	}
	return out
}

func (f *fakeCore) handle(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/_kigumi/jwks" {
		json.NewEncoder(w).Encode(f.jwks)
		return
	}
	if r.URL.Path != "/_kigumi/cap/permission.v1/authorize" {
		http.NotFound(w, r)
		return
	}
	var req struct {
		Checks []struct {
			Permission string `json:"permission"`
			Resource   *struct {
				Ref string `json:"ref"`
			} `json:"resource"`
		} `json:"checks"`
	}
	json.NewDecoder(r.Body).Decode(&req)
	sub := subOf(r.Header.Get("X-Kigumi-Identity"))
	results := []map[string]any{}
	f.mu.Lock()
	for _, c := range req.Checks {
		ref := ""
		if c.Resource != nil {
			ref = c.Resource.Ref
		}
		results = append(results, map[string]any{"allow": f.allow(c.Permission, ref, sub), "reason": "test"})
	}
	f.mu.Unlock()
	json.NewEncoder(w).Encode(map[string]any{"results": results})
}

func (f *fakeCore) setAllow(a func(perm, ref, sub string) bool) {
	f.mu.Lock()
	f.allow = a
	f.mu.Unlock()
}

func subOf(tok string) string {
	parts := strings.Split(tok, ".")
	if len(parts) != 3 {
		return ""
	}
	b, _ := base64.RawURLEncoding.DecodeString(parts[1])
	var c struct {
		Sub string `json:"sub"`
	}
	json.Unmarshal(b, &c)
	return c.Sub
}

// world is a configured plugin with its store, against a fake core.
type world struct {
	t    *testing.T
	s    *server
	core *fakeCore
}

// engine is the database the worlds of a test are on; onBoth sets it.
var engine = records.SQLite

// onBoth runs f on SQLite and on PostgreSQL.
func onBoth(t *testing.T, f func(t *testing.T)) {
	t.Helper()
	storetest.Run(t, migrations, func(t *testing.T, e *storetest.Env) {
		engine = e.Engine
		defer func() { engine = records.SQLite }()
		f(t)
	})
}

// openStore opens an empty store.
func openStore(t *testing.T) *store {
	t.Helper()
	opts := records.Options{Migrations: migrations}
	if engine == records.Postgres {
		opts.URL = storetest.Schema(t)
	} else {
		opts.DataDir = t.TempDir()
	}
	return openAt(t, opts)
}

func openAt(t *testing.T, opts records.Options) *store {
	t.Helper()
	db, err := records.Open(t.Context(), opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return newStore(db)
}

func newWorld(t *testing.T) *world {
	t.Helper()
	wd := &world{t: t, core: newFakeCore(t)}
	wd.s = newServer(testToken)
	wd.s.store = openStore(t)
	wd.s.connect(wd.core.srv.URL)
	go wd.s.audit.Run(t.Context())
	if rec := wd.call("PUT", "/_kigumi/config", "", `{}`); rec.Code != http.StatusNoContent {
		t.Fatalf("config: %d %s", rec.Code, rec.Body)
	}
	return wd
}

// call sends a request as core would; as, when set, is the user it is for.
func (wd *world) call(method, path, as, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+testToken)
	req.Header.Set("X-Forwarded-Prefix", defaultPrefix)
	if as != "" {
		req.Header.Set("X-Kigumi-Identity", wd.core.identity(as, as == "user:default/guest"))
	}
	if strings.HasPrefix(path, "/_kigumi/cap/audit-sink.v1/") {
		req.Header.Set("X-Kigumi-Caller", "kigumi")
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	contracts.Handler(wd.s).ServeHTTP(rec, req)
	return rec
}

// get calls the API as sub and decodes the answer into out.
func (wd *world) get(path, as string, out any) int {
	wd.t.Helper()
	rec := wd.call("GET", "/api"+defaultPrefix+path, as, "")
	if out != nil && rec.Code == http.StatusOK {
		if err := json.Unmarshal(rec.Body.Bytes(), out); err != nil {
			wd.t.Fatalf("%s: %v: %s", path, err, rec.Body)
		}
	}
	return rec.Code
}

// send posts a batch as core does.
func (wd *world) send(b auditsink.Batch) *httptest.ResponseRecorder {
	raw, _ := json.Marshal(b)
	return wd.call("POST", auditsink.EventsPath, "", string(raw))
}

// chain writes events as core does: sealed, linked, with a signed
// checkpoint when asked.
type chain struct {
	instance string
	seq      uint64
	prev     string
	key      ed25519.PrivateKey
	kid      string
	pem      string
	now      time.Time
}

func newChain(instance string) *chain {
	pub, key, _ := ed25519.GenerateKey(rand.Reader)
	der, _ := x509.MarshalPKIXPublicKey(pub)
	return &chain{instance: instance, key: key, kid: audit.KeyID(pub),
		pem: string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der})), now: time.Now().Add(-time.Hour).UTC()}
}

// ev is an event to write: its type, actor and resource.
type ev struct {
	typ, actor, group, outcome string
	activity, correlation      string
	class, severity            string
	changes                    []audit.Change
	resource                   *audit.Resource
	at                         time.Time
	// session, cred, ip and ua are the actor's session, credential id,
	// address and browser; data the event's data.
	session, cred, ip, ua string
	data                  map[string]any
}

// write seals the next event.
func (c *chain) write(e ev) json.RawMessage {
	c.seq++
	c.now = c.now.Add(time.Second)
	at := c.now
	if !e.at.IsZero() {
		at = e.at
	}
	if e.outcome == "" {
		e.outcome = "success"
	}
	if e.class == "" {
		e.class = "api_activity"
	}
	if e.severity == "" {
		e.severity = "medium"
	}
	actor := audit.Actor{Type: "user", Sub: e.actor}
	if e.group != "" {
		actor.Groups = []string{e.group}
	}
	if e.actor == "" {
		actor = audit.Actor{Type: "system", Sub: "core"}
	}
	actor.Session = e.session
	if e.cred != "" {
		actor.Credential = &audit.Credential{Type: "token", ID: e.cred}
	}
	var source *audit.Source
	if e.ip != "" || e.ua != "" {
		source = &audit.Source{IP: e.ip, UserAgent: e.ua}
	}
	event := &audit.Event{SchemaVersion: audit.SchemaVersion, ID: fmt.Sprintf("ev%d", c.seq), Time: at, Type: e.typ, Class: e.class,
		Outcome: e.outcome, Severity: e.severity, Actor: actor, Resource: e.resource,
		Activity: e.activity, CorrelationID: e.correlation, Changes: e.changes, Source: source, Data: e.data,
		Request: &audit.Request{ID: fmt.Sprintf("req%d", c.seq), TraceID: fmt.Sprintf("trace%d", c.seq)},
		Emitter: audit.Emitter{Name: "core", Instance: c.instance, Seq: c.seq}}
	raw, err := audit.Seal(event, c.prev)
	if err != nil {
		panic(err)
	}
	c.prev = event.Hash
	return raw
}

// checkpoint seals a checkpoint signing the chain so far.
func (c *chain) checkpoint() json.RawMessage {
	sig := ed25519.Sign(c.key, audit.CheckpointMessage("core", c.instance, c.seq, c.prev))
	c.seq++
	c.now = c.now.Add(time.Second)
	event := &audit.Event{SchemaVersion: audit.SchemaVersion, ID: fmt.Sprintf("ev%d", c.seq), Time: c.now, Type: audit.CheckpointType,
		Class: "api_activity", Outcome: "success", Severity: "info", Actor: audit.Actor{Type: "system", Sub: "core"},
		Data:    map[string]any{"reason": "interval", "seq": int64(c.seq - 1), "hash": c.prev, "keyId": c.kid, "signature": base64.StdEncoding.EncodeToString(sig)},
		Emitter: audit.Emitter{Name: "core", Instance: c.instance, Seq: c.seq}}
	raw, err := audit.Seal(event, c.prev)
	if err != nil {
		panic(err)
	}
	c.prev = event.Hash
	return raw
}

// batch makes a batch of events, starting at the seq of the first.
func (c *chain) batch(events ...json.RawMessage) auditsink.Batch {
	var h struct {
		Emitter audit.Emitter `json:"emitter"`
	}
	json.Unmarshal(events[0], &h)
	return auditsink.Batch{Instance: c.instance, First: h.Emitter.Seq, Last: h.Emitter.Seq + uint64(len(events)) - 1, Events: events,
		Keys: map[string]string{c.kid: c.pem}}
}

func entity(kind, name string) *audit.Resource {
	return &audit.Resource{Type: "entity", Kind: kind, Namespace: "default", Name: name}
}

// eventsPage is an answer of /events.
type eventsPage struct {
	Scope string `json:"scope"`
	Items []struct {
		N        int64           `json:"n"`
		Instance string          `json:"instance"`
		Seq      uint64          `json:"seq"`
		Event    json.RawMessage `json:"event"`
		Chain    struct {
			OK      bool   `json:"ok"`
			Problem string `json:"problem"`
			Signed  bool   `json:"signed"`
		} `json:"chain"`
		Restricted bool `json:"restricted"`
	} `json:"items"`
	Next        string `json:"next"`
	Last        int64  `json:"last"`
	Total       *int64 `json:"total"`
	TotalCapped bool   `json:"totalCapped"`
}

func (p eventsPage) seqs() []uint64 {
	var out []uint64
	for _, it := range p.Items {
		out = append(out, it.Seq)
	}
	return out
}
