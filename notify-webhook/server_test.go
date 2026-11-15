package main

import (
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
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
}

func newRig(t *testing.T) *rig {
	t.Helper()
	g := &rig{t: t, dir: t.TempDir(), hook: newEndpoint(t), now: time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)}
	s, err := newServer(testToken, g.dir)
	if err != nil {
		t.Fatal(err)
	}
	s.now = func() time.Time { return g.now }
	g.s = s
	g.configure(g.config(""))
	return g
}

// file writes a file in the rig's directory and answers its path.
func (g *rig) file(name, content string) string {
	p := filepath.Join(g.dir, name)
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		g.t.Fatal(err)
	}
	return p
}

// config is a config with a destination per test path; extra goes after
// the destinations.
func (g *rig) config(extra string) string {
	u := g.hook.srv.URL
	return fmt.Sprintf(`{"destinations":[
		{"name":"ops","title":"Ops on-call","url":"%s/ok/secret-path","secretFile":%q,"tokenFile":%q},
		{"name":"busy","url":"%s/busy"},{"name":"limit","url":"%s/limit"},
		{"name":"gone","url":"%s/gone"},{"name":"moved","url":"%s/moved"},
		{"name":"hidden","urlFile":%q},
		{"name":"down","url":"http://127.0.0.1:1/x/secret-path"}]%s}`,
		u, g.file("secret", "whsec_MfKQ9r8GKYqrTwjUPD8ILPZIo2LaLaSw\n"), g.file("token", "s3cret-token\n"),
		u, u, u, u, g.file("url", u+"/ok/secret-path\n"), extra)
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
	return `{"id":"` + id + `","attempt":1,"to":{"ref":"group:default/dev","name":"Dev","destination":"` + dest + `"},
		"notification":{"id":"n1","plugin":"workflow-dagu","topic":"run-failed","topicTitle":"Workflow run failed",
			"title":"Back up receipts failed","body":"Started by alice, took 2s.","url":"https://kigumi.example.com/catalog/x",
			"severity":"warning","at":"2026-01-01T12:00:00Z","reason":{"type":"group","ref":"group:default/dev"},
			"labels":{"dag":"receipts-backup"}}}`
}

func (g *rig) deliver(id, dest string) *httptest.ResponseRecorder {
	return g.call("POST", "/_kigumi/cap/notify-channel.v1/deliveries", delivery_(id, dest))
}

func TestChannel(t *testing.T) {
	g := newRig(t)
	rec := g.call("GET", "/_kigumi/cap/notify-channel.v1/channel", "")
	var ch struct {
		ID, Address  string
		Destinations []struct{ Name, Title string }
	}
	json.Unmarshal(rec.Body.Bytes(), &ch)
	if rec.Code != 200 || ch.ID != "webhook" || ch.Address != "destination" || len(ch.Destinations) != 7 ||
		ch.Destinations[0].Name != "ops" || ch.Destinations[0].Title != "Ops on-call" || strings.Contains(rec.Body.String(), "secret") {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
}

// TestSign checks the signature against Standard Webhooks' own example.
func TestSign(t *testing.T) {
	keys, err := secrets(newRig(t).file("s", "whsec_MfKQ9r8GKYqrTwjUPD8ILPZIo2LaLaSw\n\nraw-secret-of-sixteen+\n"))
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
}

func TestDeliver(t *testing.T) {
	g := newRig(t)
	rec := g.deliver("d1", "ops")
	if rec.Code != http.StatusAccepted || !strings.Contains(rec.Body.String(), "HTTP 204") {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	r, body := g.hook.got[0], g.hook.bod[0]
	keys, _ := secrets(filepath.Join(g.dir, "secret"))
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
	if p.Type != "kigumi.notification" || p.Timestamp != "2026-01-01T12:00:00Z" || p.Data.Destination != "ops" ||
		p.Data.To["ref"] != "group:default/dev" || p.Data.Reason["type"] != "group" ||
		n["title"] != "Back up receipts failed" || n["severity"] != "warning" || n["url"] != "https://kigumi.example.com/catalog/x" ||
		n["labels"].(map[string]any)["dag"] != "receipts-backup" {
		t.Errorf("payload %s", body)
	}

	// Sent once: a retry after a lost answer is not sent again.
	if rec := g.deliver("d1", "ops"); rec.Code != http.StatusAccepted || !strings.Contains(rec.Body.String(), "sent before") || g.hook.count() != 1 {
		t.Fatalf("again: %d %s, %d requests", rec.Code, rec.Body, g.hook.count())
	}
	// Remembered across restarts.
	s, err := newServer(testToken, g.dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := s.sent.get("d1"); !ok {
		t.Error("forgot d1")
	}
}

func TestURLFile(t *testing.T) {
	g := newRig(t)
	if rec := g.deliver("d1", "hidden"); rec.Code != http.StatusAccepted || g.hook.got[0].Header.Get("Webhook-Signature") != "" {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	// Read on every send: a bad one is tried again once fixed.
	g.file("url", "http://example.com/plain")
	if rec := g.deliver("d2", "hidden"); rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "unencrypted") {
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
		{"busy", "7", 503, "HTTP 503: down for maintenance"},
		{"limit", "60", 429, "HTTP 429"},
		{"gone", "", 422, "HTTP 410: no such hook"},
		{"moved", "", 422, "not followed"},
		{"down", "30", 503, "http://127.0.0.1:1/… cannot be reached"},
		{"nowhere", "", 422, "unknown_destination"},
	} {
		rec := g.deliver("d-"+tc.dest, tc.dest)
		if rec.Code != tc.code || rec.Header().Get("Retry-After") != tc.retry || !strings.Contains(rec.Body.String(), tc.has) {
			t.Errorf("%s: %d %q %s", tc.dest, rec.Code, rec.Header().Get("Retry-After"), rec.Body)
		}
		if strings.Contains(rec.Body.String(), "secret-path") {
			t.Errorf("%s: the URL's path shows: %s", tc.dest, rec.Body)
		}
	}
	// The redirect was not followed.
	for _, r := range g.hook.got {
		if r.URL.Path == "/ok/secret-path" {
			t.Error("followed a redirect")
		}
	}
	if _, ok := g.s.sent.get("d-busy"); ok {
		t.Error("remembered one not sent")
	}
}

func TestRateLimit(t *testing.T) {
	g := newRig(t)
	g.configure(g.config(`,"sendsPerMinute":1`))
	g.deliver("d1", "ops")
	if rec := g.deliver("d2", "ops"); rec.Code != http.StatusTooManyRequests || rec.Header().Get("Retry-After") != "61" {
		t.Fatalf("%d %q", rec.Code, rec.Header().Get("Retry-After"))
	}
	// Each destination has its own.
	if rec := g.deliver("d3", "hidden"); rec.Code != http.StatusAccepted {
		t.Fatalf("other destination: %d %s", rec.Code, rec.Body)
	}
	g.now = g.now.Add(time.Minute)
	if rec := g.deliver("d2", "ops"); rec.Code != http.StatusAccepted {
		t.Fatalf("a minute on: %d %s", rec.Code, rec.Body)
	}
}

func TestNotConfigured(t *testing.T) {
	s, _ := newServer(testToken, t.TempDir())
	g := &rig{t: t, s: s}
	if rec := g.deliver("d1", "ops"); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if rec := g.call("GET", "/_kigumi/cap/notify-channel.v1/channel", ""); !strings.Contains(rec.Body.String(), `"destinations":[]`) {
		t.Fatalf("%s", rec.Body)
	}
}

func TestPreview(t *testing.T) {
	g := newRig(t)
	rec := g.call("POST", "/_kigumi/cap/notify-channel.v1/preview", delivery_("d1", "ops"))
	var p struct {
		Kind    string
		Headers []struct{ Name, Value string }
		Body    string
	}
	json.Unmarshal(rec.Body.Bytes(), &p)
	if rec.Code != 200 || p.Kind != "http" || p.Headers[0].Name != "POST" || p.Headers[0].Value != g.hook.srv.URL+"/…" ||
		!strings.Contains(p.Body, `"title": "Back up receipts failed"`) {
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
	g := newRig(t)
	missing := filepath.Join(g.dir, "missing")
	short := g.file("short", "too-short")
	for _, tc := range []struct{ cfg, err string }{
		{`{"destinations":[]}`, ""},
		{`{"destinations":[{"name":"a","url":"http://hooks.example.com/x"}]}`, "unencrypted"},
		{`{"destinations":[{"name":"a","url":"https://u:p@hooks.example.com/x"}]}`, "credentials"},
		{`{"destinations":[{"name":"a","url":"ftp://hooks.example.com/x"}]}`, "not an http"},
		{`{"destinations":[{"name":"a","url":"https://h/x"},{"name":"a","url":"https://h/y"}]}`, "named twice"},
		{`{"destinations":[{"name":"a"}]}`, "url or urlFile"},
		{`{"destinations":[{"name":"a","url":"https://h/x","urlFile":"/x"}]}`, "url or urlFile"},
		{`{"destinations":[{"name":"A b","url":"https://h/x"}]}`, "name"},
		{`{"destinations":[{"name":"a","url":"https://h/x","secretFile":"` + missing + `"}]}`, "secretFile"},
		{`{"destinations":[{"name":"a","url":"https://h/x"}],"timeout":"2m"}`, "timeout"},
		{`{"destinations":[{"name":"a","url":"https://h/x"}],"sendsPerMinute":0}`, ""},
		{`{"destinations":[{"name":"a","url":"https://h/x"}],"sendsPerMinute":9000}`, "sendsPerMinute"},
		{`{"destinations":[],"later":1}`, "unknown field"},
	} {
		_, err := parseConfig([]byte(tc.cfg))
		if tc.err == "" && err != nil || tc.err != "" && (err == nil || !strings.Contains(err.Error(), tc.err)) {
			t.Errorf("%s: %v, want %q", tc.cfg, err, tc.err)
		}
	}
	// A secret too short to sign with is found when sending, and tried
	// again once fixed.
	g.configure(fmt.Sprintf(`{"destinations":[{"name":"ops","url":"%s/ok/secret-path","secretFile":%q}]}`, g.hook.srv.URL, short))
	if rec := g.deliver("d1", "ops"); rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "at least 16 bytes") ||
		strings.Contains(rec.Body.String(), "too-short") {
		t.Fatalf("%d %s", rec.Code, rec.Body)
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
