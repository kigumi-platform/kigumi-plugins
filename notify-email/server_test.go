package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"mime/quotedprintable"
	"net"
	"net/http"
	"net/http/httptest"
	"net/mail"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/health"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/metrics"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/notifychannel/sent"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/store"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/store/storetest"
)

const testToken = "test-token"

func TestMain(m *testing.M) {
	slog.SetDefault(slog.New(slog.NewTextHandler(io.Discard, nil)))
	os.Exit(contracts.Main(m))
}

// smtpServer is a mail server for the tests: it takes what is sent to
// anyone but bounce@ (550) and busy@ (451), and keeps it.
type smtpServer struct {
	ln       net.Listener
	starttls bool // offers STARTTLS (and then fails it)

	mu   sync.Mutex
	got  []string // the messages, as sent
	rcpt []string
}

func newSMTP(t *testing.T) *smtpServer {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	m := &smtpServer{ln: ln}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go m.serve(c)
		}
	}()
	return m
}

func (m *smtpServer) port() int { return m.ln.Addr().(*net.TCPAddr).Port }

func (m *smtpServer) serve(c net.Conn) {
	defer c.Close()
	r := bufio.NewReader(c)
	say := func(s string) { fmt.Fprintf(c, "%s\r\n", s) }
	say("220 test ESMTP")
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return
		}
		cmd := strings.ToUpper(strings.TrimSpace(line))
		switch {
		case strings.HasPrefix(cmd, "EHLO"):
			if m.starttls {
				say("250-test")
				say("250 STARTTLS")
			} else {
				say("250 test")
			}
		case strings.HasPrefix(cmd, "STARTTLS"):
			say("454 TLS not available")
		case strings.HasPrefix(cmd, "MAIL FROM"):
			say("250 OK")
		case strings.HasPrefix(cmd, "RCPT TO"):
			switch {
			case strings.Contains(cmd, "BOUNCE@"):
				say("550 5.1.1 no such user")
			case strings.Contains(cmd, "BUSY@"):
				say("451 4.3.0 try later")
			default:
				m.mu.Lock()
				m.rcpt = append(m.rcpt, strings.TrimSpace(line))
				m.mu.Unlock()
				say("250 OK")
			}
		case cmd == "DATA":
			say("354 go on")
			var msg strings.Builder
			for {
				l, err := r.ReadString('\n')
				if err != nil {
					return
				}
				if l == ".\r\n" {
					break
				}
				msg.WriteString(strings.TrimPrefix(l, "."))
			}
			m.mu.Lock()
			m.got = append(m.got, msg.String())
			n := len(m.got)
			m.mu.Unlock()
			say(fmt.Sprintf("250 2.0.0 queued as Q%d", n))
		case cmd == "QUIT":
			say("221 bye")
			return
		default:
			say("502 what")
		}
	}
}

func (m *smtpServer) messages() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]string(nil), m.got...)
}

type rig struct {
	t    *testing.T
	s    *server
	dir  string
	url  string // PostgreSQL, when set
	mail *smtpServer
	now  time.Time
}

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

func newRig(t *testing.T) *rig {
	t.Helper()
	g := &rig{t: t, dir: t.TempDir(), mail: newSMTP(t), now: time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)}
	g.open()
	g.configure(fmt.Sprintf(`{"from":"kigumi <kigumi@example.com>","smtp":{"host":"127.0.0.1","port":%d,"tls":"none"}}`, g.mail.port()))
	return g
}

// open starts the server again on the same data directory.
func (g *rig) open() {
	g.t.Helper()
	if g.s != nil {
		g.s.db.Close()
	}
	var db *store.DB
	if g.url != "" {
		db = (&storetest.Env{Opts: store.Options{URL: g.url, Migrations: migrations}}).Open(g.t)
	} else {
		db = testDB(g.t, g.dir)
	}
	s := newServer(testToken, db)
	s.now = func() time.Time { return g.now }
	s.sends.SetNow(s.now)
	g.s = s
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

func (g *rig) deliver(id, email, extra string) *httptest.ResponseRecorder {
	return g.call("POST", "/_kigumi/cap/notify-channel.v1/deliveries", `{"id":"`+id+`","attempt":1,
		"to":{"ref":"user:default/alice","name":"Alice Ålund","email":"`+email+`"},
		"notification":{"id":"n1","plugin":"auth-token","topic":"token-expiring","topicTitle":"API token stops soon",
			"title":"Your token ci stops in 7 days","body":"Make a new one before then.","url":"https://kigumi.example.com/tokens/",
			"severity":"warning","at":"2026-01-01T12:00:00Z","reason":{"type":"group","ref":"group:default/dev"}`+extra+`}}`)
}

func TestChannel(t *testing.T) {
	g := newRig(t)
	rec := g.call("GET", "/_kigumi/cap/notify-channel.v1/channel", "")
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"address":"email"`) {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
}

func TestDeliver(t *testing.T) {
	g := newRig(t)
	sent, dup := served(t, `notify_channel_deliveries_total{result="sent"}`), served(t, `notify_channel_deliveries_total{result="duplicate"}`)
	rec := g.deliver("d1", "alice@example.com", "")
	if rec.Code != http.StatusAccepted || !strings.Contains(rec.Body.String(), "queued as Q1") {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	got := g.mail.messages()
	if len(got) != 1 {
		t.Fatalf("messages: %d", len(got))
	}
	msg, err := mail.ReadMessage(strings.NewReader(got[0]))
	if err != nil {
		t.Fatal(err)
	}
	subject, _ := new(mime.WordDecoder).DecodeHeader(msg.Header.Get("Subject"))
	to, _ := msg.Header.AddressList("To")
	if subject != "[kigumi] Warning: Your token ci stops in 7 days" || len(to) != 1 || to[0].Name != "Alice Ålund" ||
		msg.Header.Get("Message-ID") != "<d1@example.com>" || msg.Header.Get("Auto-Submitted") != "auto-generated" {
		t.Errorf("headers: %q %v %v", subject, to, msg.Header)
	}
	body, _ := io.ReadAll(quotedprintable.NewReader(msg.Body))
	for _, want := range []string{"Make a new one before then.", "Open it in kigumi: https://kigumi.example.com/tokens/",
		"API token stops soon, from auth-token, sent to the group dev."} {
		if !strings.Contains(string(body), want) {
			t.Errorf("body lacks %q:\n%s", want, body)
		}
	}

	// The same delivery again, as after a lost answer: not sent twice, even
	// after a restart.
	g.open()
	g.configure(fmt.Sprintf(`{"from":"kigumi@example.com","subjectPrefix":"","smtp":{"host":"localhost","port":%d,"tls":"none"}}`, g.mail.port()))
	if rec := g.deliver("d1", "alice@example.com", ""); rec.Code != http.StatusAccepted || !strings.Contains(rec.Body.String(), "sent before") {
		t.Errorf("again: %d %s", rec.Code, rec.Body)
	}
	if n := len(g.mail.messages()); n != 1 {
		t.Errorf("sent twice: %d", n)
	}
	if served(t, `notify_channel_deliveries_total{result="sent"}`) != sent+1 || served(t, `notify_channel_deliveries_total{result="duplicate"}`) != dup+1 {
		t.Error("not counted as sent once, then a duplicate")
	}
}

func TestHeaderInjection(t *testing.T) {
	g := newRig(t)
	g.call("POST", "/_kigumi/cap/notify-channel.v1/deliveries", `{"id":"x","attempt":1,"to":{"ref":"user:default/alice","name":"A\r\nBcc: evil@example.com","email":"alice@example.com"},
		"notification":{"id":"n","plugin":"p","topic":"t","title":"Hi\r\nBcc: evil@example.com","severity":"info","at":"2026-01-01T12:00:00Z","reason":{"type":"direct"},"required":true}}`)
	got := g.mail.messages()
	if len(got) != 1 {
		t.Fatalf("messages: %d", len(got))
	}
	head, _, _ := strings.Cut(got[0], "\r\n\r\n")
	if strings.Contains(head, "\r\nBcc:") || len(g.mail.rcpt) != 1 {
		t.Errorf("header injected:\n%s", head)
	}
	if !strings.Contains(got[0], "it can't be turned off") {
		t.Errorf("required: %s", got[0])
	}
}

func TestFailures(t *testing.T) {
	g := newRig(t)
	// MailServerReachable says how the latest send went; the plugin stays
	// ready, as core tries again.
	reach := func() health.Condition {
		t.Helper()
		rec := g.call("GET", "/_kigumi/health", "")
		var a health.Answer
		json.Unmarshal(rec.Body.Bytes(), &a)
		if rec.Code != http.StatusOK {
			t.Errorf("health %d %s", rec.Code, rec.Body)
		}
		for _, c := range a.Conditions {
			if c.Type == "MailServerReachable" {
				return c
			}
		}
		return health.Condition{}
	}
	if c := reach(); c.Status != health.Unknown || c.Reason != "NothingSentYet" {
		t.Errorf("before a send: %+v", c)
	}
	for _, c := range []struct {
		id, email string
		code      int
	}{
		{"b1", "bounce@example.com", http.StatusUnprocessableEntity},
		{"b2", "busy@example.com", http.StatusServiceUnavailable},
		{"b3", "not an address", http.StatusUnprocessableEntity},
		{"b4", "Alice <alice@example.com>", http.StatusUnprocessableEntity},
		{"no/slash", "alice@example.com", http.StatusBadRequest},
	} {
		if rec := g.deliver(c.id, c.email, ""); rec.Code != c.code {
			t.Errorf("%s %s: %d %s", c.id, c.email, rec.Code, rec.Body)
		}
	}
	// A server that refused for a while takes it when asked again.
	if rec := g.deliver("b2", "alice@example.com", ""); rec.Code != http.StatusAccepted {
		t.Errorf("after busy: %d", rec.Code)
	}
	if c := reach(); c.Status != health.True || c.Reason != "Sent" {
		t.Errorf("sent: %+v", c)
	}
	// A refused recipient is a server that answered.
	g.deliver("b5", "bounce@example.com", "")
	if c := reach(); c.Status != health.True || c.Reason != "Answered" {
		t.Errorf("bounced: %+v", c)
	}

	// A server that is not there: tried again later.
	g.mail.ln.Close()
	if rec := g.deliver("c1", "alice@example.com", ""); rec.Code != http.StatusServiceUnavailable || rec.Header().Get("Retry-After") == "" {
		t.Errorf("down: %d", rec.Code)
	}
	if c := reach(); c.Status != health.False || c.Reason != "SendFailed" {
		t.Errorf("down: %+v", c)
	}
}

func TestStartTLSRequired(t *testing.T) {
	g := newRig(t)
	g.configure(fmt.Sprintf(`{"from":"kigumi@example.com","smtp":{"host":"127.0.0.1","port":%d}}`, g.mail.port()))
	if rec := g.deliver("s1", "alice@example.com", ""); rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "STARTTLS") {
		t.Errorf("no STARTTLS: %d %s", rec.Code, rec.Body)
	}
	g.mail.starttls = true
	if rec := g.deliver("s2", "alice@example.com", ""); rec.Code != http.StatusServiceUnavailable || len(g.mail.messages()) != 0 {
		t.Errorf("failed STARTTLS: %d %s", rec.Code, rec.Body)
	}
}

func TestNotConfigured(t *testing.T) {
	g := &rig{t: t, dir: t.TempDir()}
	g.open()
	if rec := g.deliver("n1", "alice@example.com", ""); rec.Code != http.StatusServiceUnavailable {
		t.Errorf("%d %s", rec.Code, rec.Body)
	}
}

func TestRateLimit(t *testing.T) {
	g := newRig(t)
	g.configure(fmt.Sprintf(`{"from":"kigumi@example.com","sendsPerMinute":2,"smtp":{"host":"127.0.0.1","port":%d,"tls":"none"}}`, g.mail.port()))
	for i, want := range []int{202, 202, 429} {
		rec := g.deliver(fmt.Sprint("r", i), "alice@example.com", "")
		if rec.Code != want {
			t.Errorf("%d: %d", i, rec.Code)
		}
		if want == 429 && rec.Header().Get("Retry-After") != "31" {
			t.Errorf("Retry-After %q", rec.Header().Get("Retry-After"))
		}
	}
	g.now = g.now.Add(30 * time.Second)
	if rec := g.deliver("r9", "alice@example.com", ""); rec.Code != 202 {
		t.Errorf("after 30s: %d", rec.Code)
	}
}

// Replicas share the limit, and one delivery both get is sent once.
func TestReplicas(t *testing.T) {
	url := storetest.Schema(t)
	mail := newSMTP(t)
	var gs []*rig
	for range 2 {
		g := &rig{t: t, url: url, mail: mail, now: time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)}
		g.open()
		g.configure(fmt.Sprintf(`{"from":"kigumi@example.com","sendsPerMinute":2,"smtp":{"host":"127.0.0.1","port":%d,"tls":"none"}}`, mail.port()))
		gs = append(gs, g)
	}
	var wg sync.WaitGroup
	for _, g := range gs {
		wg.Go(func() { g.deliver("same", "alice@example.com", "") })
	}
	wg.Wait()
	if n := len(mail.messages()); n != 1 {
		t.Errorf("sent %d times", n)
	}
	for i, want := range []int{202, 429, 429} {
		if rec := gs[i%2].deliver(fmt.Sprint("r", i), "alice@example.com", ""); rec.Code != want {
			t.Errorf("%d: %d %s", i, rec.Code, rec.Body)
		}
	}
}

func TestConfig(t *testing.T) {
	pw := t.TempDir() + "/pw"
	os.WriteFile(pw, []byte("secret\n"), 0o600)
	g := newRig(t)
	for _, bad := range []string{
		`{"from":"kigumi@example.com","smtp":{"host":"mail.example.com","tls":"none"}}`,
		`{"from":"kigumi@example.com","smtp":{"host":"localhost","tls":"none","username":"u","passwordFile":"` + pw + `"}}`,
		`{"from":"kigumi@example.com","smtp":{"host":"mail.example.com","username":"u"}}`,
		`{"from":"kigumi@example.com","smtp":{"host":"mail.example.com","username":"u","passwordFile":"/nope"}}`,
		`{"from":"not an address","smtp":{"host":"mail.example.com"}}`,
		`{"from":"kigumi@example.com","smtp":{}}`,
		`{"from":"kigumi@example.com","smtp":{"host":"mail.example.com","tls":"ssl"}}`,
		`{"from":"kigumi@example.com","smtp":{"host":"mail.example.com"},"timeout":"1h"}`,
		`{"from":"kigumi@example.com","smtp":{"host":"mail.example.com"},"color":"red"}`,
	} {
		if rec := g.call("PUT", "/_kigumi/config", bad); rec.Code != http.StatusBadRequest {
			t.Errorf("%s: %d", bad, rec.Code)
		} else if strings.Contains(rec.Body.String(), "secret") {
			t.Errorf("the password is in the error: %s", rec.Body)
		}
	}
	g.configure(`{"from":"kigumi@example.com","smtp":{"host":"mail.example.com","port":465,"tls":"tls","username":"u","passwordFile":"` + pw + `"},"timeout":"10s"}`)
	if c := g.s.config(); c.password != "secret" || c.Port != 465 || c.Timeout != 10*time.Second {
		t.Errorf("%+v", c)
	}
	if rec := g.call("GET", "/_kigumi/health", ""); rec.Code != 200 {
		t.Errorf("health: %d", rec.Code)
	}
	if rec := g.call("GET", "/_kigumi/manifest", ""); rec.Code != 200 {
		t.Errorf("manifest: %d", rec.Code)
	}
}

func TestPreview(t *testing.T) {
	g := newRig(t)
	rec := g.call("POST", "/_kigumi/cap/notify-channel.v1/preview", `{"id":"p1","attempt":1,"to":{"ref":"user:default/alice","name":"Alice","email":"alice@example.com"},
		"notification":{"id":"n","plugin":"auth-token","topic":"token-leaked","title":"Token leaked","severity":"danger","at":"2026-01-01T12:00:00Z","reason":{"type":"direct"},"required":true}}`)
	body := rec.Body.String()
	for _, want := range []string{`"kind":"email"`, `"name":"To","value":"Alice `, `"value":"[kigumi] Urgent: Token leaked"`, "sent to you", "can't be turned off"} {
		if !strings.Contains(body, want) {
			t.Errorf("preview lacks %s: %s", want, body)
		}
	}
	if len(g.mail.messages()) != 0 {
		t.Error("a preview sent mail")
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

// TestStoreDown checks that an email is not sent while the plugin can't
// tell whether it was, and that the hub is asked to try again.
func TestStoreDown(t *testing.T) {
	g := newRig(t)
	db, err := store.Open(t.Context(), store.Options{URL: "postgres://127.0.0.1:1/none", Migrations: migrations})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	g.s.db, g.s.sent = db, sent.New(db)
	if rec := g.deliver("d1", "alice@example.com", ""); rec.Code != http.StatusServiceUnavailable || rec.Header().Get("Retry-After") == "" || len(g.mail.got) != 0 {
		t.Errorf("%d %s, %d sent", rec.Code, rec.Body, len(g.mail.got))
	}
}
