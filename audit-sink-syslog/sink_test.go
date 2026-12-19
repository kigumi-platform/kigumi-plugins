package main

import (
	"bufio"
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/auditsink"
	"kigumi.sadman.xyz/kigumi/spec/plugintest"
)

const testToken = "test-token"

var contracts = plugintest.New(testToken).Provides("audit-sink.v1").Config("README.md")

func TestMain(m *testing.M) {
	slog.SetDefault(slog.New(slog.DiscardHandler))
	os.Exit(contracts.Main(m))
}

func event(seq int, typ string) string {
	return fmt.Sprintf(`{"id":"01J%d","time":"2026-01-01T00:00:00Z","type":%q,"outcome":"denied","severity":"high","emitter":{"name":"core","instance":"kigumi-0","seq":%d},"hash":"h%d"}`, seq, typ, seq, seq)
}

func batch(first, n int) string {
	var evs []string
	for i := range n {
		evs = append(evs, event(first+i, "core.permission.check"))
	}
	return fmt.Sprintf(`{"instance":"kigumi-0","first":%d,"last":%d,"events":[%s]}`, first, first+n-1, strings.Join(evs, ","))
}

func do(s *auditsink.Server, method, path, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+testToken)
	req.Header.Set("X-Kigumi-Caller", "kigumi")
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	contracts.Handler(s).ServeHTTP(rec, req)
	return rec
}

// pki is a CA and the server's and client's certificates it signed, in dir.
type pki struct {
	dir                        string
	ca, serverCert, clientCert string
	serverKey, clientKey       string
	serverPair                 tls.Certificate
	pool                       *x509.CertPool
}

func newPKI(t *testing.T) *pki {
	t.Helper()
	p := &pki{dir: t.TempDir(), pool: x509.NewCertPool()}
	caKey, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	caTmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "test ca"}, IsCA: true, BasicConstraintsValid: true,
		KeyUsage: x509.KeyUsageCertSign, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour)}
	caDER, _ := x509.CreateCertificate(rand.Reader, caTmpl, caTmpl, &caKey.PublicKey, caKey)
	caCert, _ := x509.ParseCertificate(caDER)
	p.pool.AddCert(caCert)
	write := func(name, typ string, der []byte) string {
		path := filepath.Join(p.dir, name)
		os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: typ, Bytes: der}), 0o600)
		return path
	}
	p.ca = write("ca.pem", "CERTIFICATE", caDER)
	issue := func(name string, usage x509.ExtKeyUsage, serial int64) (string, string) {
		key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		tmpl := &x509.Certificate{SerialNumber: big.NewInt(serial), Subject: pkix.Name{CommonName: name}, DNSNames: []string{"localhost"},
			IPAddresses: []net.IP{net.ParseIP("127.0.0.1")}, ExtKeyUsage: []x509.ExtKeyUsage{usage},
			NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour)}
		der, _ := x509.CreateCertificate(rand.Reader, tmpl, caCert, &key.PublicKey, caKey)
		kder, _ := x509.MarshalPKCS8PrivateKey(key)
		return write(name+".pem", "CERTIFICATE", der), write(name+".key", "PRIVATE KEY", kder)
	}
	p.serverCert, p.serverKey = issue("server", x509.ExtKeyUsageServerAuth, 2)
	p.clientCert, p.clientKey = issue("client", x509.ExtKeyUsageClientAuth, 3)
	p.serverPair, _ = tls.LoadX509KeyPair(p.serverCert, p.serverKey)
	return p
}

// server is a syslog server taking octet-counted messages.
type server struct {
	ln    net.Listener
	mu    sync.Mutex
	msgs  []string
	conns []net.Conn
}

func newServer(t *testing.T, ln net.Listener) *server {
	s := &server{ln: ln}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			s.mu.Lock()
			s.conns = append(s.conns, c)
			s.mu.Unlock()
			go s.read(c)
		}
	}()
	t.Cleanup(func() { ln.Close() })
	return s
}

func (s *server) read(c net.Conn) {
	if tc, ok := c.(*tls.Conn); ok && tc.Handshake() != nil {
		c.Close()
		return
	}
	r := bufio.NewReader(c)
	for {
		n, err := r.ReadString(' ')
		if err != nil {
			return
		}
		size, err := strconv.Atoi(strings.TrimSpace(n))
		if err != nil {
			return
		}
		msg := make([]byte, size)
		if _, err := io.ReadFull(r, msg); err != nil {
			return
		}
		s.mu.Lock()
		s.msgs = append(s.msgs, string(msg))
		s.mu.Unlock()
	}
}

func (s *server) got(n int) []string {
	deadline := time.Now().Add(5 * time.Second)
	for {
		s.mu.Lock()
		out := append([]string(nil), s.msgs...)
		s.mu.Unlock()
		if len(out) >= n || time.Now().After(deadline) {
			return out
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func (s *server) drop() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, c := range s.conns {
		c.Close()
	}
}

func configured(t *testing.T, cfg map[string]any) *auditsink.Server {
	t.Helper()
	s := auditsink.NewServer(plugin, "", testToken)
	b, _ := json.Marshal(cfg)
	if rec := do(s, "PUT", "/_kigumi/config", string(b)); rec.Code != http.StatusNoContent {
		t.Fatalf("config: %d %s", rec.Code, rec.Body)
	}
	return s
}

// Over mutual TLS, each event is one RFC 5424 message holding it as
// written; a dropped connection is made again.
func TestTLS(t *testing.T) {
	p := newPKI(t)
	ln, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{Certificates: []tls.Certificate{p.serverPair}, ClientCAs: p.pool, ClientAuth: tls.RequireAndVerifyClientCert})
	if err != nil {
		t.Fatal(err)
	}
	srv := newServer(t, ln)
	_, port, _ := net.SplitHostPort(ln.Addr().String())
	cfg := map[string]any{"address": "localhost:" + port, "caFile": p.ca, "certFile": p.clientCert, "keyFile": p.clientKey, "facility": "local4"}
	s := configured(t, cfg)
	if rec := do(s, "POST", auditsink.EventsPath, batch(1, 2)); rec.Code != http.StatusNoContent {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	msgs := srv.got(2)
	want := "<163>1 2026-01-01T00:00:00.000000Z kigumi-0 kigumi - core.permission.check - " + event(1, "core.permission.check")
	if len(msgs) != 2 || msgs[0] != want {
		t.Fatalf("messages %q\nwant %q", msgs, want)
	}
	srv.drop()
	time.Sleep(50 * time.Millisecond)
	if rec := do(s, "POST", auditsink.EventsPath, batch(3, 1)); rec.Code != http.StatusNoContent {
		t.Fatalf("after the connection dropped: %d %s", rec.Code, rec.Body)
	}
	if msgs := srv.got(3); len(msgs) != 3 || !strings.Contains(msgs[2], `"seq":3`) {
		t.Errorf("after the connection dropped: %q", msgs)
	}

	// Without the client certificate the server refuses.
	delete(cfg, "certFile")
	delete(cfg, "keyFile")
	s = configured(t, cfg)
	if rec := do(s, "POST", auditsink.EventsPath, batch(4, 1)); rec.Code != http.StatusServiceUnavailable {
		t.Errorf("a server asking a client certificate, without one: %d %s", rec.Code, rec.Body)
	}
	if msgs := srv.got(4); len(msgs) != 3 {
		t.Errorf("%d messages", len(msgs))
	}
}

// A server whose certificate the CA did not sign is refused.
func TestUntrustedServer(t *testing.T) {
	p, other := newPKI(t), newPKI(t)
	ln, _ := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{Certificates: []tls.Certificate{other.serverPair}})
	newServer(t, ln)
	_, port, _ := net.SplitHostPort(ln.Addr().String())
	s := configured(t, map[string]any{"address": "localhost:" + port, "caFile": p.ca})
	if rec := do(s, "POST", auditsink.EventsPath, batch(1, 1)); rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "certificate") {
		t.Errorf("%d %s", rec.Code, rec.Body)
	}
}

func TestTCPLocal(t *testing.T) {
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	srv := newServer(t, ln)
	s := configured(t, map[string]any{"address": ln.Addr().String(), "transport": "tcp"})
	if rec := do(s, "POST", auditsink.EventsPath, batch(1, 1)); rec.Code != http.StatusNoContent {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if msgs := srv.got(1); len(msgs) != 1 || !strings.HasPrefix(msgs[0], "<107>1 ") {
		t.Errorf("%q", msgs)
	}
	if rec := do(s, "GET", "/_kigumi/health", ""); rec.Code != http.StatusOK {
		t.Errorf("health: %d", rec.Code)
	}
	if rec := do(s, "GET", "/_kigumi/manifest", ""); rec.Code != http.StatusOK {
		t.Errorf("manifest: %d", rec.Code)
	}
}

// With schema ocsf, MSG is an OCSF event holding the event whole; the
// header is the same, from the event.
func TestSchemaOCSF(t *testing.T) {
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	srv := newServer(t, ln)
	s := configured(t, map[string]any{"address": ln.Addr().String(), "transport": "tcp", "schema": "ocsf"})
	if rec := do(s, "POST", auditsink.EventsPath, batch(1, 1)); rec.Code != http.StatusNoContent {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	msgs := srv.got(1)
	if len(msgs) != 1 || !strings.HasPrefix(msgs[0], "<107>1 ") || !strings.Contains(msgs[0], " core.permission.check - {") ||
		!strings.Contains(msgs[0], `"status_id":2`) || !strings.Contains(msgs[0], `"kigumi":`+event(1, "core.permission.check")) {
		t.Errorf("%q", msgs)
	}
}

func TestConfig(t *testing.T) {
	for cfg, want := range map[string]string{
		`{"address":"logs.example.com:514","transport":"tcp"}`:  "only to a loopback",
		`{"address":"logs.example.com:6514","transport":"udp"}`: "tls or tcp",
		`{"address":"logs.example.com"}`:                        "host:port",
		`{"address":"logs.example.com:6514","facility":"x"}`:    "facility",
		`{"address":"logs.example.com:6514","appName":"a b"}`:   "appName",
		`{"address":"logs.example.com:6514","certFile":"c"}`:    "go together",
		`{"address":"logs.example.com:6514","caFile":"/nope"}`:  "caFile",
		`{"address":"logs.example.com:6514","schema":"cef"}`:    `schema "cef"`,
	} {
		if _, err := configure([]byte(cfg)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", cfg, err)
		}
	}
	if _, err := configure([]byte(`{"address":"logs.example.com:6514"}`)); err != nil {
		t.Error(err)
	}
}

func TestManifest(t *testing.T) {
	var out, errOut bytes.Buffer
	if code := auditsink.Main(plugin, []string{"--manifest"}, func(string) string { return "" }, &out, &errOut); code != 0 || !strings.Contains(out.String(), `"audit-sink.v1"`) {
		t.Fatalf("exit %d: %s %s", code, out.String(), errOut.String())
	}
}
