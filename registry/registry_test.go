package main

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func secretsDir(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, v := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(v), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func sign(secret string, body []byte) string {
	m := hmac.New(sha256.New, []byte(secret))
	m.Write(body)
	return "sha256=" + hex.EncodeToString(m.Sum(nil))
}

// Each registry type's secret is checked where it sends it, the one
// before while rotating, and nowhere else.
func TestVerify(t *testing.T) {
	dir := secretsDir(t, map[string]string{"s": "new-secret\nold-secret\n"})
	body := []byte(`{}`)
	for _, c := range []struct {
		typ    string
		header http.Header
		query  url.Values
		ok     bool
	}{
		{typeHarbor, http.Header{"X-Kigumi-Webhook-Authorization": {"new-secret"}}, nil, true},
		{typeHarbor, http.Header{"X-Kigumi-Webhook-Authorization": {"Bearer old-secret"}}, nil, true},
		{typeHarbor, http.Header{"Authorization": {"new-secret"}}, nil, false},
		{typeDistribution, http.Header{"X-Kigumi-Webhook-Authorization": {"wrong"}}, nil, false},
		{typeGHCR, http.Header{"X-Hub-Signature-256": {sign("old-secret", body)}}, nil, true},
		{typeGHCR, http.Header{"X-Hub-Signature-256": {sign("other", body)}}, nil, false},
		{typeACR, http.Header{"X-Registry-Token": {"new-secret"}}, nil, true},
		{typeACR, nil, url.Values{"token": {"new-secret"}}, false},
		{typeDockerHub, nil, url.Values{"token": {"new-secret"}}, true},
		{typeQuay, http.Header{"X-Registry-Token": {"new-secret"}}, nil, false},
	} {
		host := ""
		switch c.typ {
		case typeHarbor, typeDistribution, typeACR:
			host = "r.example.com"
		}
		r := mustRegistry(t, registryConfig{ID: "r", Type: c.typ, Host: host, WebhookSecret: "s"})
		err := r.verify(c.header, c.query, body, "192.0.2.1", dir)
		if (err == nil) != c.ok {
			t.Errorf("%s %v %v: %v", c.typ, c.header, c.query, err)
		}
	}
	// No secret: nothing straight.
	r := mustRegistry(t, registryConfig{ID: "r", Type: typeDockerHub})
	if err := r.verify(nil, url.Values{"token": {""}}, body, "", dir); err != errNoSecret {
		t.Errorf("no secret: %v", err)
	}
	r = mustRegistry(t, registryConfig{ID: "r", Type: typeDockerHub, WebhookSecret: "s", AllowedAddresses: []string{"198.51.100.0/24"}})
	if err := r.verify(nil, url.Values{"token": {"new-secret"}}, body, "192.0.2.1", dir); err != errBadAddr {
		t.Errorf("address: %v", err)
	}
	if err := r.verify(nil, url.Values{"token": {"new-secret"}}, body, "198.51.100.7", dir); err != nil {
		t.Errorf("allowed address: %v", err)
	}
}

func TestRegistryConfig(t *testing.T) {
	for _, c := range []struct {
		cfg  registryConfig
		want string
	}{
		{registryConfig{ID: "Bad", Type: typeHarbor, Host: "h"}, "registries: id"},
		{registryConfig{ID: "r", Type: "nexus"}, "registries.r: type"},
		{registryConfig{ID: "r", Type: typeHarbor}, "registries.r: host is required"},
		{registryConfig{ID: "r", Type: typeHarbor, Host: "https://h.example.com"}, "registries.r: host is required"},
		{registryConfig{ID: "r", Type: typeECR, Host: "ecr.example.com"}, "registries.r: host \"ecr.example.com\" is not an ECR"},
		{registryConfig{ID: "r", Type: typeGHCR, WebhookSecret: "../s"}, "a file name in secretsDir"},
		{registryConfig{ID: "r", Type: typeQuay, AllowedAddresses: []string{"nope"}}, "allowedAddresses"},
		{registryConfig{ID: "r", Type: typeQuay}, ""},
	} {
		_, err := newRegistry(c.cfg)
		switch {
		case c.want == "" && err != nil:
			t.Errorf("%+v: %v", c.cfg, err)
		case c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)):
			t.Errorf("%+v: %v, want %q", c.cfg, err, c.want)
		}
	}
}
