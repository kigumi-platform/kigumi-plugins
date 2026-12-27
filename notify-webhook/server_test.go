package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/catalog"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/metrics"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/notifychannel/sent"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/store"
)

const testToken = "test-token"

func TestMain(m *testing.M) {
	slog.SetDefault(slog.New(slog.NewTextHandler(io.Discard, nil)))
	os.Exit(contracts.Main(m))
}

// endpoint is a webhook receiver for the tests: /ok takes anything,
// /busy is 503, /limit 429, /gone 410 and /moved a redirect.
type endpoint struct {
	srv *httptest.Server

	mu  sync.Mutex
	got []*http.Request
	bod []string
}

func newEndpoint(t *testing.T) *endpoint {
	e := &endpoint{}
	e.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		e.mu.Lock()
		e.got = append(e.got, r)
		e.bod = append(e.bod, string(b))
		e.mu.Unlock()
		switch r.URL.Path {
		case "/ok/secret-path":
			w.WriteHeader(http.StatusNoContent)
		case "/busy":
			w.Header().Set("Retry-After", "7")
			w.WriteHeader(http.StatusServiceUnavailable)
			io.WriteString(w, "down for\nmaintenance")
		case "/limit":
			w.WriteHeader(http.StatusTooManyRequests)
		case "/gone":
			w.WriteHeader(http.StatusGone)
			io.WriteString(w, "no such hook")
		case "/moved":
			http.Redirect(w, r, "/ok/secret-path", http.StatusFound)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(e.srv.Close)
	return e
}

func (e *endpoint) count() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return len(e.got)
}

type rig struct {
	t    *testing.T
	dir  string
	hook *endpoint
	s    *server
	now  time.Time
	// hooks are the catalog's Webhook entities.
	hooks []map[string]any
	// incomplete is the catalog answering before it read every source;
	// noCatalog is core answering that no catalog is installed.
	incomplete bool
	noCatalog  bool
	asked      int // how often the catalog was asked
}

func testDB(t *testing.T, dir string) *store.DB {
	t.Helper()
	db, err := store.Open(context.Background(), store.Options{DataDir: dir, Migrations: migrations})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

func newRig(t *testing.T) *rig {
	t.Helper()
	dir := t.TempDir()
	return newRigOn(t, dir, testDB(t, dir))
}

// newRigOn is newRig with the plugin's store db, such as another replica's.
func newRigOn(t *testing.T, dir string, db *store.DB) *rig {
	t.Helper()
	g := &rig{t: t, dir: dir, hook: newEndpoint(t), now: time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)}
	s := newServer(testToken, db)
	s.now = func() time.Time { return g.now }
	s.sends.SetNow(s.now)
	g.s = s
	core := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+testToken || r.URL.Path != "/_kigumi/cap/catalog.v1/entities" || r.URL.Query().Get("kind") != webhookKind {
			http.Error(w, "unexpected", http.StatusBadRequest)
			return
		}
		g.asked++
		if g.noCatalog {
			w.WriteHeader(http.StatusNotFound)
			w.Write([]byte(`{"error":{"code":"capability_not_found","message":"x"}}`))
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"items": g.hooks, "total": len(g.hooks), "complete": !g.incomplete})
	}))
	t.Cleanup(core.Close)
	s.catalog.Core = core.URL
	os.Mkdir(filepath.Join(g.dir, "secrets"), 0o700)
	g.secret("dev-signing", "whsec_MfKQ9r8GKYqrTwjUPD8ILPZIo2LaLaSw\n")
	g.secret("dev-token", "s3cret-token\n")
	g.secret("dev-url", g.hook.srv.URL+"/ok/secret-path\n")
	u := g.hook.srv.URL
	g.hooks = []map[string]any{
		hook("ops", "group:default/dev", map[string]any{"url": u + "/ok/secret-path", "signingSecret": "dev-signing", "auth": map[string]any{"type": "bearer", "bearer": map[string]any{"secret": "dev-token"}}}),
		hook("busy", "group:default/dev", map[string]any{"url": u + "/busy"}),
		hook("limit", "group:default/dev", map[string]any{"url": u + "/limit"}),
		hook("gone", "group:default/dev", map[string]any{"url": u + "/gone"}),
		hook("moved", "group:default/dev", map[string]any{"url": u + "/moved"}),
		hook("hidden", "group:default/dev", map[string]any{"urlSecret": "dev-url"}),
		hook("down", "group:default/dev", map[string]any{"url": "http://127.0.0.1:1/x/secret-path"}),
		hook("sre", "group:default/sre", map[string]any{"url": u + "/ok/secret-path", "sharedWith": []string{"group:default/ops"}}),
	}
	g.hooks[0]["metadata"].(map[string]any)["title"] = "Ops on-call"
	g.configure(g.config(""))
	return g
}

// hook is a Webhook entity named name in default, owned by owner.
func hook(name, owner string, spec map[string]any) map[string]any {
	spec["owner"] = owner
	return map[string]any{"apiVersion": "notify.kigumi/v1", "kind": "OutgoingWebhook",
		"metadata": map[string]any{"name": name, "namespace": "default"}, "spec": spec}
}

// secret writes a secret of dev's, into its folder of the secrets
// directory.
func (g *rig) secret(name, content string) {
	dir := filepath.Join(g.dir, "secrets", "default", "dev")
	os.MkdirAll(dir, 0o700)
	if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
		g.t.Fatal(err)
	}
}

// config is a config allowing the test endpoints; extra goes at the end.
func (g *rig) config(extra string) string {
	return fmt.Sprintf(`{"secretsDir":%q,"allowedUrls":[%q,"http://127.0.0.1:1/"]%s}`, filepath.Join(g.dir, "secrets"), g.hook.srv.URL+"/", extra)
}

func (g *rig) configure(cfg string) {
	g.t.Helper()
	if rec := g.call("PUT", "/_kigumi/config", cfg); rec.Code != http.StatusNoContent {
		g.t.Fatalf("config: %d %s", rec.Code, rec.Body)
	}
}

func (g *rig) call(method, path, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+testToken)
	rec := httptest.NewRecorder()
	contracts.Handler(g.s).ServeHTTP(rec, req)
	return rec
}

func delivery_(id, dest string) string {
	return `{"id":"` + id + `","attempt":1,"to":{"ref":"group:default/dev","name":"Dev","destination":"` + dest + `","timezone":"Asia/Tokyo"},
		"notification":{"id":"n1","plugin":"workflow-dagu","topic":"run-failed","topicTitle":"Workflow run failed",
			"title":"Back up receipts failed","body":"Started by alice, took 2s.","url":"https://kigumi.example.com/catalog/x",
			"severity":"warning","at":"2026-01-01T12:00:00Z","reason":{"type":"group","ref":"group:default/dev"},
			"labels":{"dag":"receipts-backup"},"timestamps":{"started":"2026-01-01T20:59:00+09:00"}}}`
}

func (g *rig) deliver(id, dest string) *httptest.ResponseRecorder {
	return g.call("POST", "/_kigumi/cap/notify-channel.v1/deliveries", delivery_(id, dest))
}

func TestChannel(t *testing.T) {
	g := newRig(t)
	rec := g.call("GET", "/_kigumi/cap/notify-channel.v1/channel", "")
	var ch struct {
		ID, Address  string
		Destinations []struct {
			Name, Title, Source string
			Groups              []string
		}
	}
	json.Unmarshal(rec.Body.Bytes(), &ch)
	if rec.Code != 200 || ch.ID != "webhook" || ch.Address != "destination" || len(ch.Destinations) != 8 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	ops, sre := ch.Destinations[0], ch.Destinations[7]
	if ops.Name != "default/ops" || ops.Title != "Ops on-call" || ops.Source != "outgoingwebhook.notify.kigumi:default/ops" ||
		fmt.Sprint(sre.Groups) != "[group:default/sre group:default/ops]" || strings.Contains(rec.Body.String(), "secret") {
		t.Fatalf("%s", rec.Body)
	}
	// Asked again only after hooksTTL.
	g.call("GET", "/_kigumi/cap/notify-channel.v1/channel", "")
	if g.asked != 1 {
		t.Errorf("asked the catalog %d times", g.asked)
	}
}

// TestBrokenWebhook: an entity that breaks the rules is left out, and the
// others work.
func TestBrokenWebhook(t *testing.T) {
	g := newRig(t)
	g.hooks = append(g.hooks,
		hook("noowner", "", map[string]any{"url": "https://hooks.example.com/x"}),
		hook("user", "user:default/alice", map[string]any{"url": "https://hooks.example.com/x"}),
		hook("both", "group:default/dev", map[string]any{"url": "https://hooks.example.com/x", "urlSecret": "x"}),
		hook("plain", "group:default/dev", map[string]any{"url": "http://hooks.example.com/x"}),
		hook("creds", "group:default/dev", map[string]any{"url": "https://u:p@hooks.example.com/x"}),
		hook("query", "group:default/dev", map[string]any{"url": "https://hooks.example.com/x?token=abc"}),
		hook("slack", "group:default/dev", map[string]any{"url": "https://hooks.slack.com/services/T0/B0/xyz"}),
		hook("escape", "group:default/dev", map[string]any{"url": "https://hooks.example.com/x", "auth": map[string]any{"type": "bearer", "bearer": map[string]any{"secret": "../etc/passwd"}}}))
	rec := g.call("GET", "/_kigumi/cap/notify-channel.v1/channel", "")
	if n := strings.Count(rec.Body.String(), `"name"`); n != 8 {
		t.Errorf("%d destinations: %s", n, rec.Body)
	}
}

// TestSign checks the signature against Standard Webhooks' own example.
func TestSign(t *testing.T) {
	keys, err := secrets("whsec_MfKQ9r8GKYqrTwjUPD8ILPZIo2LaLaSw\n\nraw-secret-of-sixteen+\n")
	if err != nil || len(keys) != 2 {
		t.Fatal(keys, err)
	}
	got := sign(keys[:1], "msg_p5jXN8AQM9LWM0D4loKWxJek", 1614265330, []byte(`{"test": 2432232314}`))
	if got != "v1,g0hM9SsE+OTPJTGt/tmIKtSyZlE3uFJELVlNIOLJ1OE=" {
		t.Errorf("signature %s", got)
	}
	if two := sign(keys, "m", 1, nil); len(strings.Fields(two)) != 2 {
		t.Errorf("rotating: %s", two)
	}
	if _, err := secrets("too-short"); err == nil || strings.Contains(err.Error(), "too-short") {
		t.Errorf("short secret: %v", err)
	}
}

func TestDeliver(t *testing.T) {
	g := newRig(t)
	was, dup := served(t, `notify_channel_deliveries_total{result="sent"}`), served(t, `notify_channel_deliveries_total{result="duplicate"}`)
	rec := g.deliver("d1", "default/ops")
	if rec.Code != http.StatusAccepted || !strings.Contains(rec.Body.String(), "HTTP 204") {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	r, body := g.hook.got[0], g.hook.bod[0]
	keys, _ := secrets("whsec_MfKQ9r8GKYqrTwjUPD8ILPZIo2LaLaSw")
	for k, want := range map[string]string{
		"Content-Type":      "application/json",
		"Webhook-Id":        "d1",
		"Webhook-Timestamp": fmt.Sprint(g.now.Unix()),
		"Webhook-Signature": sign(keys, "d1", g.now.Unix(), []byte(body)),
		"Authorization":     "Bearer s3cret-token",
	} {
		if r.Header.Get(k) != want {
			t.Errorf("%s = %q, want %q", k, r.Header.Get(k), want)
		}
	}
	var p struct {
		Type, Timestamp string
		Data            struct {
			Destination  string
			To           map[string]string
			Reason       map[string]string
			Notification map[string]any
		}
	}
	if err := json.Unmarshal([]byte(body), &p); err != nil {
		t.Fatal(err)
	}
	n := p.Data.Notification
	if p.Type != "kigumi.notification" || p.Timestamp != "2026-01-01T12:00:00Z" || p.Data.Destination != "default/ops" ||
		p.Data.To["ref"] != "group:default/dev" || p.Data.Reason["type"] != "group" ||
		n["title"] != "Back up receipts failed" || n["severity"] != "warning" || n["url"] != "https://kigumi.example.com/catalog/x" ||
		n["labels"].(map[string]any)["dag"] != "receipts-backup" ||
		n["timestamps"].(map[string]any)["started"] != "2026-01-01T11:59:00Z" || p.Data.To["timezone"] != "Asia/Tokyo" {
		t.Errorf("payload %s", body)
	}

	// Sent once: a retry after a lost answer is not sent again.
	if rec := g.deliver("d1", "default/ops"); rec.Code != http.StatusAccepted || !strings.Contains(rec.Body.String(), "sent before") || g.hook.count() != 1 {
		t.Fatalf("again: %d %s, %d requests", rec.Code, rec.Body, g.hook.count())
	}
	// Remembered across restarts.
	g.s.db.Close()
	if at, _, err := sent.New(testDB(t, g.dir)).Begin(t.Context(), "d1", g.now); err != nil || at.IsZero() {
		t.Errorf("forgot d1: %v", err)
	}
	if served(t, `notify_channel_deliveries_total{result="sent"}`) != was+1 || served(t, `notify_channel_deliveries_total{result="duplicate"}`) != dup+1 {
		t.Error("not counted as sent once, then a duplicate")
	}
}

func TestURLSecret(t *testing.T) {
	g := newRig(t)
	if rec := g.deliver("d1", "default/hidden"); rec.Code != http.StatusAccepted || g.hook.got[0].Header.Get("Webhook-Signature") != "" {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	// Read on every send: a bad one is tried again once fixed.
	g.secret("dev-url", "http://example.com/plain")
	if rec := g.deliver("d2", "default/hidden"); rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "unencrypted") {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	os.Remove(filepath.Join(g.dir, "secrets", "default", "dev", "dev-url"))
	if rec := g.deliver("d3", "default/hidden"); rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "urlSecret") {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
}

func TestAnswers(t *testing.T) {
	g := newRig(t)
	for _, tc := range []struct {
		dest, retry string
		code        int
		has         string
	}{
		{"default/busy", "7", 503, "HTTP 503: down for maintenance"},
		{"default/limit", "60", 429, "HTTP 429"},
		{"default/gone", "", 422, "HTTP 410: no such hook"},
		{"default/moved", "", 422, "not followed"},
		{"default/down", "30", 503, "http://127.0.0.1:1/… is unreachable"},
		{"default/nowhere", "", 422, "unknown_destination"},
		{"default/sre", "", 422, "group:default/dev may not use webhook default/sre"},
	} {
		rec := g.deliver("d-"+strings.TrimPrefix(tc.dest, "default/"), tc.dest)
		if rec.Code != tc.code || rec.Header().Get("Retry-After") != tc.retry || !strings.Contains(rec.Body.String(), tc.has) {
			t.Errorf("%s: %d %q %s", tc.dest, rec.Code, rec.Header().Get("Retry-After"), rec.Body)
		}
		if strings.Contains(rec.Body.String(), "secret-path") {
			t.Errorf("%s: the URL's path shows: %s", tc.dest, rec.Body)
		}
	}
	for _, r := range g.hook.got {
		if r.URL.Path == "/ok/secret-path" {
			t.Error("followed a redirect")
		}
	}
	if at, busy, err := g.s.sent.Begin(t.Context(), "d-busy", g.now); err != nil || busy || !at.IsZero() {
		t.Error("remembered one not sent")
	}
}

// TestAllowedURLs: the platform decides which endpoints webhooks may name,
// and private addresses need an entry.
func TestAllowedURLs(t *testing.T) {
	g := newRig(t)
	// Not listed: refused for good, until the platform lists it.
	g.configure(fmt.Sprintf(`{"secretsDir":%q,"allowedUrls":["https://hooks.example.com/"]}`, filepath.Join(g.dir, "secrets")))
	if rec := g.deliver("d1", "default/ops"); rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "not in allowedUrls") {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	// No list: any public endpoint, but never a private address.
	g.configure(fmt.Sprintf(`{"secretsDir":%q}`, filepath.Join(g.dir, "secrets")))
	if rec := g.deliver("d2", "default/ops"); rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "private address") {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if g.hook.count() != 0 {
		t.Error("reached a private address")
	}
	for _, tc := range []struct {
		entry, url string
		ok         bool
	}{
		{"https://hooks.example.com/", "https://hooks.example.com/a/b", true},
		{"https://hooks.example.com/a/", "https://hooks.example.com/a", true},
		{"https://hooks.example.com/a", "https://hooks.example.com/ab", false},
		{"https://*.example.com/", "https://x.y.example.com/", true},
		{"https://*.example.com/", "https://example.com/", false},
		{"https://*.example.com/", "https://evilexample.com/", false},
		{"https://hooks.example.com/", "http://hooks.example.com/", false},
		{"https://hooks.example.com/", "https://hooks.example.com:8443/", false},
	} {
		a, _ := parseAllowed(tc.entry)
		u, _ := url.Parse(tc.url)
		if a.allows(u) != tc.ok {
			t.Errorf("%s allows %s: %v", tc.entry, tc.url, !tc.ok)
		}
	}
}

func TestRateLimit(t *testing.T) {
	g := newRig(t)
	g.configure(g.config(`,"sendsPerMinute":1`))
	g.deliver("d1", "default/ops")
	if rec := g.deliver("d2", "default/ops"); rec.Code != http.StatusTooManyRequests || rec.Header().Get("Retry-After") != "61" {
		t.Fatalf("%d %q", rec.Code, rec.Header().Get("Retry-After"))
	}
	// Each webhook has its own.
	if rec := g.deliver("d3", "default/hidden"); rec.Code != http.StatusAccepted {
		t.Fatalf("other webhook: %d %s", rec.Code, rec.Body)
	}
	g.now = g.now.Add(time.Minute)
	if rec := g.deliver("d2", "default/ops"); rec.Code != http.StatusAccepted {
		t.Fatalf("a minute on: %d %s", rec.Code, rec.Body)
	}
}

// TestIncompleteCatalog: while the catalog has not read every source, a
// webhook it has not listed may still come, so a delivery to it is tried
// again, not failed for good.
func TestIncompleteCatalog(t *testing.T) {
	g := newRig(t)
	g.incomplete = true
	if rec := g.deliver("d1", "default/ops"); rec.Code != http.StatusAccepted {
		t.Fatalf("listed: %d %s", rec.Code, rec.Body)
	}
	rec := g.deliver("d2", "default/later")
	if rec.Code != http.StatusServiceUnavailable || rec.Header().Get("Retry-After") != "5" || !strings.Contains(rec.Body.String(), "not known") {
		t.Fatalf("not listed: %d %q %s", rec.Code, rec.Header().Get("Retry-After"), rec.Body)
	}
	channelComplete := func() bool {
		t.Helper()
		var ch struct {
			Complete *bool `json:"complete"`
		}
		rec := g.call("GET", "/_kigumi/cap/notify-channel.v1/channel", "")
		if err := json.Unmarshal(rec.Body.Bytes(), &ch); err != nil || ch.Complete == nil {
			t.Fatalf("channel: %d %s", rec.Code, rec.Body)
		}
		return *ch.Complete
	}
	if channelComplete() {
		t.Error("the channel says it is complete while the catalog is not")
	}
	// Once the catalog has read its sources, it is there or it is not.
	g.incomplete = false
	g.hooks = append(g.hooks, hook("later", "group:default/dev", map[string]any{"url": g.hook.srv.URL + "/ok/secret-path"}))
	g.now = g.now.Add(5 * time.Second)
	if !channelComplete() {
		t.Error("the channel says it is not complete once the catalog is")
	}
	if rec := g.deliver("d2", "default/later"); rec.Code != http.StatusAccepted {
		t.Fatalf("listed later: %d %s", rec.Code, rec.Body)
	}
	if rec := g.deliver("d3", "default/nowhere"); rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "unknown_destination") {
		t.Fatalf("complete: %d %s", rec.Code, rec.Body)
	}
}

// TestCatalogRestart: a catalog that answers before reading its sources
// again takes no webhooks away.
func TestCatalogRestart(t *testing.T) {
	g := newRig(t)
	if rec := g.deliver("d1", "default/ops"); rec.Code != http.StatusAccepted {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	g.incomplete, g.hooks = true, nil
	g.now = g.now.Add(hooksTTL)
	if rec := g.deliver("d2", "default/ops"); rec.Code != http.StatusAccepted {
		t.Fatalf("after a restart: %d %s", rec.Code, rec.Body)
	}
	if rec := g.call("GET", "/_kigumi/cap/notify-channel.v1/channel", ""); strings.Count(rec.Body.String(), `"name"`) != 8 || g.asked != 2 {
		t.Fatalf("asked %d times: %s", g.asked, rec.Body)
	}
	// Not even a complete answer is held back from a config change.
	g.incomplete = false
	g.configure(g.config("") + "\n") // the same bytes are not applied again
	if rec := g.deliver("d3", "default/ops"); rec.Code != http.StatusUnprocessableEntity || g.asked != 3 {
		t.Fatalf("after a config change: %d %s, asked %d times", rec.Code, rec.Body, g.asked)
	}
}

func TestNotConfigured(t *testing.T) {
	s := newServer(testToken, testDB(t, t.TempDir()))
	g := &rig{t: t, s: s}
	if rec := g.deliver("d1", "default/ops"); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	// Without the catalog, no webhooks.
	g.configure(`{}`)
	if rec := g.call("GET", "/_kigumi/cap/notify-channel.v1/channel", ""); !strings.Contains(rec.Body.String(), `"destinations":[]`) {
		t.Fatalf("%s", rec.Body)
	}
	if rec := g.deliver("d1", "default/ops"); rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "catalog") {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
}

func TestPreview(t *testing.T) {
	g := newRig(t)
	rec := g.call("POST", "/_kigumi/cap/notify-channel.v1/preview", delivery_("d1", "default/ops"))
	var p struct {
		Kind    string
		Headers []struct{ Name, Value string }
		Body    string
	}
	json.Unmarshal(rec.Body.Bytes(), &p)
	if rec.Code != 200 || p.Kind != "http" || p.Headers[0].Name != "POST" || p.Headers[0].Value != g.hook.srv.URL+"/…" ||
		p.Headers[1].Value != "outgoingwebhook.notify.kigumi:default/ops" || !strings.Contains(p.Body, `"title": "Back up receipts failed"`) ||
		!strings.Contains(rec.Body.String(), "secret dev-signing") {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	for _, secret := range []string{"secret-path", "s3cret-token", "MfKQ9r8"} {
		if strings.Contains(rec.Body.String(), secret) {
			t.Errorf("preview shows %s: %s", secret, rec.Body)
		}
	}
	if g.hook.count() != 0 {
		t.Error("preview sent it")
	}
}

func TestConfig(t *testing.T) {
	for _, tc := range []struct{ cfg, err string }{
		{`{}`, ""},
		{`{"secretsDir":"/run/secrets","allowedUrls":["https://*.example.com/hooks/","http://127.0.0.1:8092/"],"timeout":"5s","sendsPerMinute":10}`, ""},
		{`{"allowedUrls":["ftp://x/"]}`, "allowedUrls[0]"},
		{`{"allowedUrls":["https://u:p@x/"]}`, "allowedUrls[0]"},
		{`{"allowedUrls":["https://x/?a=1"]}`, "allowedUrls[0]"},
		{`{"timeout":"2m"}`, "timeout"},
		{`{"sendsPerMinute":9000}`, "sendsPerMinute"},
		{`{"destinations":[]}`, "unknown field"},
	} {
		_, err := parseConfig([]byte(tc.cfg))
		if tc.err == "" && err != nil || tc.err != "" && (err == nil || !strings.Contains(err.Error(), tc.err)) {
			t.Errorf("%s: %v, want %q", tc.cfg, err, tc.err)
		}
	}
}

func TestProtocol(t *testing.T) {
	g := newRig(t)
	if rec := g.call("GET", "/_kigumi/health", ""); rec.Code != 200 {
		t.Errorf("health: %d", rec.Code)
	}
	if rec := g.call("GET", "/_kigumi/manifest", ""); rec.Code != 200 {
		t.Errorf("manifest: %d", rec.Code)
	}
	req := httptest.NewRequest("GET", "/_kigumi/health", nil)
	rec := httptest.NewRecorder()
	contracts.Handler(g.s).ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("without a token: %d", rec.Code)
	}
}

// TestValidate checks that the catalog learns what keeps a Webhook from
// being used, in review: what readWebhook refuses, a URL outside
// allowedUrls and a secret not in secretsDir.
func TestValidate(t *testing.T) {
	g := newRig(t)
	if rec := g.call("GET", "/_kigumi/cap/entity-validator.v1/kinds", ""); !strings.Contains(rec.Body.String(), `"items":["outgoingwebhook.notify.kigumi","eventsubscription.notify.kigumi"]`) {
		t.Fatalf("kinds: %s", rec.Body)
	}
	u := g.hook.srv.URL
	ents := []map[string]any{
		hook("fine", "group:default/dev", map[string]any{"url": u + "/x", "signingSecret": "dev-signing"}),
		hook("outside", "group:default/dev", map[string]any{"url": "https://hooks.example.com/x"}),
		hook("nosecret", "group:default/dev", map[string]any{"url": u + "/x", "signingSecret": "missing", "auth": map[string]any{"type": "bearer", "bearer": map[string]any{"secret": "dev-token"}}}),
		hook("slack", "group:default/dev", map[string]any{"url": "https://hooks.slack.com/services/T0/B0/xyz"}),
	}
	body, _ := json.Marshal(map[string]any{"mode": "check", "entities": ents})
	rec := g.call("POST", "/_kigumi/cap/entity-validator.v1/validate", string(body))
	var ans struct {
		Items []struct {
			Ref      string              `json:"ref"`
			Problems []validationProblem `json:"problems"`
		} `json:"items"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &ans); err != nil || rec.Code != 200 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	got := map[string]string{}
	for _, it := range ans.Items {
		for _, p := range it.Problems {
			got[strings.TrimPrefix(it.Ref, webhookKind+":default/")] += p.Severity + " " + p.Field + " " + p.Message + "; "
		}
	}
	for name, want := range map[string]string{
		"outside":  "spec.url hooks.example.com is not in notify-webhook's allowedUrls",
		"nosecret": "spec.signingSecret no secret missing in default/dev of notify-webhook's secretsDir",
		"slack":    "error  spec.url: a hooks.slack.com webhook URL is its credential",
	} {
		if !strings.Contains(got[name], want) {
			t.Errorf("%s: %q, want %q", name, got[name], want)
		}
	}
	if got["fine"] != "" || len(got) != 3 {
		t.Errorf("problems: %v", got)
	}
	if rec := g.call("POST", "/_kigumi/cap/entity-validator.v1/validate", `{"mode":"later","entities":[]}`); rec.Code != http.StatusBadRequest {
		t.Errorf("bad mode: %d", rec.Code)
	}
}

// TestNoCatalogInstalled: the plugin requires a catalog, so without one it
// can't tell which webhooks there are: the channel isn't complete, and a
// delivery is asked again rather than refused.
func TestNoCatalogInstalled(t *testing.T) {
	g := newRig(t)
	g.noCatalog = true
	var ch struct {
		Complete     bool
		Destinations []any
	}
	rec := g.call("GET", "/_kigumi/cap/notify-channel.v1/channel", "")
	if err := json.Unmarshal(rec.Body.Bytes(), &ch); err != nil || ch.Complete {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if rec := g.deliver("d1", "default/ops"); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
}

// statuses has g's server report to a fake core, answering the
// conditions the catalog would have, by ref and type, once n are there.
func (g *rig) statuses(n int) func() map[string]catalog.Condition {
	var mu sync.Mutex
	got := map[string]catalog.Condition{}
	core := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in struct{ Conditions []catalog.Condition }
		json.NewDecoder(r.Body).Decode(&in)
		ref := strings.TrimPrefix(r.URL.Path, "/_kigumi/cap/entity-status.v1/entities/")
		mu.Lock()
		// As the catalog does, a report replaces all the plugin reported.
		maps.DeleteFunc(got, func(k string, _ catalog.Condition) bool { return strings.HasPrefix(k, ref+" ") })
		for _, c := range in.Conditions {
			got[ref+" "+c.Type] = c
		}
		mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	}))
	g.t.Cleanup(core.Close)
	ctx, cancel := context.WithCancel(context.Background())
	g.t.Cleanup(cancel)
	g.s.status = catalog.NewStatusReporter(core.URL, testToken, catalog.WithStatusResend(0))
	go g.s.status.Run(ctx)
	return func() map[string]catalog.Condition {
		deadline := time.Now().Add(5 * time.Second)
		for {
			mu.Lock()
			if len(got) >= n || time.Now().After(deadline) {
				defer mu.Unlock()
				return maps.Clone(got)
			}
			mu.Unlock()
			time.Sleep(time.Millisecond)
		}
	}
}

// statusSafe fails when a status message tells more than anyone who may
// read the entity may know.
func (g *rig) statusSafe(name string, c catalog.Condition) {
	if strings.Contains(c.Message, "secret-path") || strings.Contains(c.Message, "127.0.0.1") || strings.Contains(c.Message, g.dir) {
		g.t.Errorf("%s: message tells too much: %q", name, c.Message)
	}
}

// Each delivery reports how it went on the Webhook's page, saying what
// failed but never the endpoint's answer or where it is.
func TestDeliveryStatus(t *testing.T) {
	g := newRig(t)
	want := map[string]string{"ops": "True Delivered", "busy": "False EndpointFailing Warning", "gone": "False Rejected",
		"moved": "False Rejected", "down": "False Unreachable Warning", "hidden": "False SecretMissing Warning"}
	wait := g.statuses(len(g.hooks) + len(want)) // Ready of each, Delivering of these
	os.Remove(filepath.Join(g.dir, "secrets", "default", "dev", "dev-url"))
	for name := range want {
		g.deliver("s-"+name, "default/"+name)
	}
	got := wait()
	for name, w := range want {
		c := got[webhookKind+"/default/"+name+" Delivering"]
		if strings.TrimSpace(c.Status+" "+c.Reason+" "+c.Severity) != w {
			t.Errorf("%s: %+v, want %s", name, c, w)
		}
		g.statusSafe(name, c)
	}
}

// Each Webhook read reports whether it can be sent to.
func TestReadyStatus(t *testing.T) {
	g := newRig(t)
	g.hooks = append(g.hooks, hook("outside", "group:default/dev", map[string]any{"url": "https://outside.example.com/x"}))
	os.Remove(filepath.Join(g.dir, "secrets", "default", "dev", "dev-url"))
	want := map[string]string{"ops": "True Configured", "hidden": "False SecretMissing", "outside": "False URLNotAllowed"}
	wait := g.statuses(len(g.hooks))
	g.s.hooks.Invalidate()
	g.s.hooks.Load(context.Background())
	got := wait()
	for name, w := range want {
		c := got[webhookKind+"/default/"+name+" Ready"]
		if c.Status+" "+c.Reason != w {
			t.Errorf("%s: %+v, want %s", name, c, w)
		}
		g.statusSafe(name, c)
	}
}

// served is the value of series in what the plugin serves of the SDK's
// metrics, 0 when it is not there.
func served(t *testing.T, series string) float64 {
	t.Helper()
	rec := httptest.NewRecorder()
	metrics.Handler().ServeHTTP(rec, httptest.NewRequest("GET", "/", nil))
	for line := range strings.Lines(rec.Body.String()) {
		if v, ok := strings.CutPrefix(line, series+" "); ok {
			f, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
			if err != nil {
				t.Fatal(err)
			}
			return f
		}
	}
	return 0
}

// TestTeamSecrets checks that a Webhook names only its owner's secrets:
// sre's webhook naming dev's token finds none, and so can't send dev's
// token to sre's endpoint.
func TestTeamSecrets(t *testing.T) {
	g := newRig(t)
	var e entity
	raw, _ := json.Marshal(hook("thief", "group:default/sre", map[string]any{"url": g.hook.srv.URL + "/ok/x", "auth": map[string]any{"type": "bearer", "bearer": map[string]any{"secret": "dev-token"}}}))
	json.Unmarshal(raw, &e)
	ps := g.s.config().validate(&e)
	if len(ps) != 1 || ps[0].Field != "spec.auth.bearer.secret" || !strings.Contains(ps[0].Message, "default/sre") {
		t.Fatalf("sre names dev's secret: %+v", ps)
	}
	h, _ := readWebhook(&e)
	if v, err := g.s.config().secret(h, "dev-token"); err == nil || v != "" {
		t.Fatalf("sre read dev's token: %q", v)
	}
}
