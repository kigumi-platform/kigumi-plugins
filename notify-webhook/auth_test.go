package main

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"math/big"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// authHook is a Webhook of dev's to url with spec, read as the plugin
// reads it.
func authHook(t *testing.T, url string, spec map[string]any) *webhook {
	t.Helper()
	spec["url"] = url
	var e entity
	raw, _ := json.Marshal(hook("authed", "group:default/dev", spec))
	json.Unmarshal(raw, &e)
	h, err := readWebhook(&e)
	if err != nil {
		t.Fatal(err)
	}
	return h
}

// allow configures the rig's plugin to allow urls besides the rig's
// endpoint.
func (g *rig) allow(urls ...string) {
	list := `"` + g.hook.srv.URL + `/"`
	for _, u := range urls {
		list += `,"` + u + `/"`
	}
	g.configure(fmt.Sprintf(`{"secretsDir":%q,"allowedUrls":[%s]}`, filepath.Join(g.dir, "secrets"), list))
}

func (g *rig) send(h *webhook, headers ...header) result {
	return g.s.post(context.Background(), g.s.config(), h, request{id: "a1", contentType: "application/json",
		body: func(time.Time) ([]byte, error) { return []byte(`{}`), nil }, headers: headers})
}

func TestAuthBearerAndBasic(t *testing.T) {
	g := newRig(t)
	g.secret("dev-basic", "robot:pa:ss\n")
	u := g.hook.srv.URL + "/ok/secret-path"

	if r := g.send(authHook(t, u, map[string]any{"auth": map[string]any{"type": "bearer", "bearer": map[string]any{"secret": "dev-token", "scheme": "Token"}}})); !r.sent {
		t.Fatal(r.message)
	}
	if got := g.hook.got[0].Header.Get("Authorization"); got != "Token s3cret-token" {
		t.Errorf("bearer: %q", got)
	}
	r := g.send(authHook(t, u, map[string]any{"auth": map[string]any{"type": "basic", "basic": map[string]any{"secret": "dev-basic"}}}))
	if !r.sent {
		t.Fatal(r.message)
	}
	if user, pass, ok := g.hook.got[1].BasicAuth(); !ok || user != "robot" || pass != "pa:ss" {
		t.Errorf("basic: %q %q", user, pass)
	}
	if v := r.exchange.Request["Authorization"]; len(v) != 1 || v[0] != "…" {
		t.Errorf("exchange shows Authorization: %v", v)
	}

	for name, a := range map[string]map[string]any{
		"no type":    {"bearer": map[string]any{"secret": "x"}},
		"two blocks": {"type": "bearer", "bearer": map[string]any{"secret": "x"}, "basic": map[string]any{"secret": "y"}},
		"wrong one":  {"type": "basic", "bearer": map[string]any{"secret": "x"}},
		"scheme":     {"type": "bearer", "bearer": map[string]any{"secret": "x", "scheme": "Bearer x"}},
		"path":       {"type": "basic", "basic": map[string]any{"secret": "../x"}},
		"token url":  {"type": "oauth2", "oauth2": map[string]any{"tokenUrl": "http://idp.example.com/token", "clientId": "c", "clientSecret": "s"}},
		"query":      {"type": "oauth2", "oauth2": map[string]any{"tokenUrl": "https://idp.example.com/token?x=1", "clientId": "c", "clientSecret": "s"}},
		"scope":      {"type": "oauth2", "oauth2": map[string]any{"tokenUrl": "https://idp.example.com/token", "clientId": "c", "clientSecret": "s", "scopes": []string{"a b"}}},
	} {
		var e entity
		raw, _ := json.Marshal(hook("bad", "group:default/dev", map[string]any{"url": u, "auth": a}))
		json.Unmarshal(raw, &e)
		if _, err := readWebhook(&e); err == nil {
			t.Errorf("%s: allowed", name)
		}
	}
}

// TestOAuth2 checks the client credentials grant: one token for many
// sends, a new one when the client secret rotates or the token expires,
// and a token endpoint outside allowedUrls is never called.
func TestOAuth2(t *testing.T) {
	g := newRig(t)
	g.secret("dev-client", "first\n")
	var asked atomic.Int32
	idp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id, secret, _ := r.BasicAuth()
		r.ParseForm()
		if id != "kigumi" || r.Form.Get("grant_type") != "client_credentials" || r.Form.Get("scope") != "events:write audit" || r.Form.Get("audience") != "hooks" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if secret == "wrong" {
			w.WriteHeader(http.StatusUnauthorized)
			fmt.Fprint(w, `{"error":"invalid_client","error_description":"secret wrong was given"}`)
			return
		}
		n := asked.Add(1)
		fmt.Fprintf(w, `{"access_token":"tok-%s-%d","token_type":"bearer","expires_in":3600}`, secret, n)
	}))
	t.Cleanup(idp.Close)
	h := authHook(t, g.hook.srv.URL+"/ok/secret-path", map[string]any{"auth": map[string]any{"type": "oauth2", "oauth2": map[string]any{
		"tokenUrl": idp.URL + "/token", "clientId": "kigumi", "clientSecret": "dev-client", "scopes": []string{"events:write", "audit"}, "audience": "hooks"}}})

	if r := g.send(h); r.sent || !strings.Contains(r.message, "not in allowedUrls") || asked.Load() != 0 {
		t.Fatalf("tokenUrl outside allowedUrls: %+v, asked %d", r, asked.Load())
	}
	g.allow(idp.URL)
	for i := 0; i < 3; i++ {
		if r := g.send(h); !r.sent {
			t.Fatal(r.message)
		}
	}
	if asked.Load() != 1 || g.hook.got[2].Header.Get("Authorization") != "Bearer tok-first-1" {
		t.Fatalf("cached: asked %d, %q", asked.Load(), g.hook.got[2].Header.Get("Authorization"))
	}
	g.secret("dev-client", "second\n")
	g.send(h)
	if got := g.hook.got[3].Header.Get("Authorization"); got != "Bearer tok-second-2" {
		t.Errorf("rotated: %q", got)
	}
	g.now = g.now.Add(time.Hour)
	g.send(h)
	if asked.Load() != 3 {
		t.Errorf("expired: asked %d", asked.Load())
	}
	g.secret("dev-client", "wrong\n")
	r := g.send(h)
	if r.sent || r.retryAfter == 0 || r.reason != "AuthFailed" || strings.Contains(r.message, "wrong") {
		t.Errorf("refused: %+v", r)
	}
}

// TestMTLS checks a Webhook on a private CA that wants a client
// certificate: sent with spec.tls, refused without.
func TestMTLS(t *testing.T) {
	g := newRig(t)
	certPEM, keyPEM, cert := clientCert(t)
	pool := x509.NewCertPool()
	pool.AddCert(cert)
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	srv.TLS = &tls.Config{ClientAuth: tls.RequireAndVerifyClientCert, ClientCAs: pool}
	srv.StartTLS()
	t.Cleanup(srv.Close)
	g.allow(srv.URL)
	g.secret("dev-ca", string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})))
	g.secret("dev-cert", certPEM)
	g.secret("dev-key", keyPEM)

	if r := g.send(authHook(t, srv.URL+"/hook", map[string]any{})); r.sent {
		t.Fatal("sent without trusting the CA")
	}
	if r := g.send(authHook(t, srv.URL+"/hook", map[string]any{"tls": map[string]any{"caSecret": "dev-ca"}})); r.sent {
		t.Fatal("sent without a client certificate")
	}
	h := authHook(t, srv.URL+"/hook", map[string]any{"tls": map[string]any{"caSecret": "dev-ca", "clientCertSecret": "dev-cert", "clientKeySecret": "dev-key"}})
	if r := g.send(h); !r.sent {
		t.Fatal(r.message)
	}
	g.secret("dev-key", "not a key")
	if r := g.send(h); r.sent || r.reason != "Rejected" {
		t.Errorf("bad key: %+v", r)
	}
	var e entity
	raw, _ := json.Marshal(hook("half", "group:default/dev", map[string]any{"url": srv.URL, "tls": map[string]any{"clientCertSecret": "dev-cert"}}))
	json.Unmarshal(raw, &e)
	if _, err := readWebhook(&e); err == nil {
		t.Error("a certificate without its key allowed")
	}
}

func clientCert(t *testing.T) (string, string, *x509.Certificate) {
	t.Helper()
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "kigumi"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}, IsCA: true, BasicConstraintsValid: true}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, _ := x509.ParseCertificate(der)
	kb, _ := x509.MarshalECPrivateKey(key)
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})), string(pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: kb})), cert
}

// TestSubscriptionHeaders checks a subscription's headers: values only,
// sent, and the Webhook's own value where both set one.
func TestSubscriptionHeaders(t *testing.T) {
	g := newRig(t)
	h := authHook(t, g.hook.srv.URL+"/ok/secret-path", map[string]any{"headers": []map[string]any{{"name": "X-Route", "value": "owner"}}})
	if r := g.send(h, header{Name: "X-Route", Value: "team"}, header{Name: "X-Team", Value: "dev"}); !r.sent {
		t.Fatal(r.message)
	}
	if got := g.hook.got[0].Header; got.Get("X-Route") != "owner" || got.Get("X-Team") != "dev" {
		t.Errorf("headers: %v", got)
	}
	g.hooks[0]["spec"].(map[string]any)["headers"] = []map[string]any{{"name": "X-Route", "value": "owner"}}
	g.s.hooks.Forget()
	ps := g.s.headerProblems(context.Background(), &subscription{Webhook: webhookKind + ":default/ops", Headers: []header{{Name: "x-route", Value: "team"}, {Name: "X-Team", Value: "dev"}}})
	if len(ps) != 1 || ps[0].reason != "HeaderTaken" || ps[0].field != "spec.headers[0].name" {
		t.Errorf("taken: %+v", ps)
	}
	base := map[string]any{"owner": "group:default/dev", "webhook": "outgoingwebhook:default/ops", "serviceAccount": "serviceaccount:default/dev-events", "types": []string{"catalog.*"}}
	for name, hs := range map[string][]map[string]any{
		"secret":   {{"name": "X-Key", "valueSecret": "dev-token"}},
		"reserved": {{"name": "Authorization", "value": "Bearer x"}},
		"host":     {{"name": "Host", "value": "internal"}},
		"twice":    {{"name": "X-A", "value": "1"}, {"name": "x-a", "value": "2"}},
		"lines":    {{"name": "X-A", "value": "1\r\nX-B: 2"}},
	} {
		spec := map[string]any{"headers": hs}
		for k, v := range base {
			spec[k] = v
		}
		var e subEntity
		raw, _ := json.Marshal(map[string]any{"metadata": map[string]any{"name": "s", "namespace": "default"}, "spec": spec})
		json.Unmarshal(raw, &e)
		if _, err := readSubscription(&e); err == nil {
			t.Errorf("%s: allowed", name)
		}
	}
}
