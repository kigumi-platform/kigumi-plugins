package main

import (
	"context"
	"crypto/hmac"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/drone/go-scm/scm"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/credential"
)

func sign(key string, body []byte) string {
	m := hmac.New(sha256.New, []byte(key))
	m.Write(body)
	return "sha256=" + hex.EncodeToString(m.Sum(nil))
}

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

func TestVerify(t *testing.T) {
	now := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	dir := secretsDir(t, map[string]string{"gh": "new-secret\nold-secret\n", "gl": "gl-token", "az": "az-token"})
	body := []byte(`{"ref":"refs/heads/main"}`)
	gh, _ := newHost(hostConfig{ID: "gh", Type: typeGitHub, WebhookSecret: "gh"})
	sha1sig := func() string {
		m := hmac.New(sha1.New, []byte("new-secret"))
		m.Write(body)
		return "sha1=" + hex.EncodeToString(m.Sum(nil))
	}()
	for name, c := range map[string]struct {
		header http.Header
		want   error
	}{
		"current":   {http.Header{"X-Hub-Signature-256": {sign("new-secret", body)}}, nil},
		"rotating":  {http.Header{"X-Hub-Signature-256": {sign("old-secret", body)}}, nil},
		"wrong":     {http.Header{"X-Hub-Signature-256": {sign("other", body)}}, errBadSignature},
		"none":      {http.Header{}, errBadSignature},
		"sha1":      {http.Header{"X-Hub-Signature": {sha1sig}}, errBadSignature},
		"malformed": {http.Header{"X-Hub-Signature-256": {"sha256=zz"}}, errBadSignature},
	} {
		if err := gh.verify(c.header, body, "1.2.3.4", dir, now); !errors.Is(err, c.want) {
			t.Errorf("github %s: %v", name, err)
		}
	}
	// A body changed after signing is refused.
	if err := gh.verify(http.Header{"X-Hub-Signature-256": {sign("new-secret", body)}}, append(body, ' '), "", dir, now); !errors.Is(err, errBadSignature) {
		t.Errorf("changed body: %v", err)
	}
	// Gitea's own header is bare hex.
	gt, _ := newHost(hostConfig{ID: "gt", Type: typeGitea, BaseURL: "https://gitea.example.com", WebhookSecret: "gh"})
	if err := gt.verify(http.Header{"X-Gitea-Signature": {sign("new-secret", body)[7:]}}, body, "", dir, now); err != nil {
		t.Errorf("gitea: %v", err)
	}
	gl, _ := newHost(hostConfig{ID: "gl", Type: typeGitLab, WebhookSecret: "gl"})
	if err := gl.verify(http.Header{"X-Gitlab-Token": {"gl-token"}}, body, "", dir, now); err != nil {
		t.Errorf("gitlab: %v", err)
	}
	if err := gl.verify(http.Header{"X-Gitlab-Token": {"gl-tokenx"}}, body, "", dir, now); !errors.Is(err, errBadSignature) {
		t.Errorf("gitlab wrong token: %v", err)
	}
	// A host with no secret takes nothing straight.
	none, _ := newHost(hostConfig{ID: "n", Type: typeGitHub})
	if err := none.verify(http.Header{"X-Hub-Signature-256": {sign("", body)}}, body, "", dir, now); !errors.Is(err, errNoSecret) {
		t.Errorf("no secret: %v", err)
	}
}

// Azure DevOps cannot sign: its token, an allowed address and a fresh
// delivery are all needed.
func TestVerifyAzure(t *testing.T) {
	now := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	dir := secretsDir(t, map[string]string{"az": "az-token"})
	if _, err := newHost(hostConfig{ID: "az", Type: typeAzureDevOps, WebhookSecret: "az"}); err == nil {
		t.Error("Azure DevOps without allowedAddresses")
	}
	az, err := newHost(hostConfig{ID: "az", Type: typeAzureDevOps, WebhookSecret: "az", AllowedAddresses: []string{"10.0.0.0/8", "192.0.2.7"}})
	if err != nil {
		t.Fatal(err)
	}
	fresh := []byte(`{"eventType":"git.push","createdDate":"2026-12-21T09:58:00Z"}`)
	stale := []byte(`{"eventType":"git.push","createdDate":"2026-12-21T09:40:00Z"}`)
	tok := http.Header{"X-Scm-Token": {"az-token"}}
	for name, c := range map[string]struct {
		header http.Header
		body   []byte
		addr   string
		want   error
	}{
		"ok":          {tok, fresh, "10.1.2.3", nil},
		"one address": {tok, fresh, "192.0.2.7", nil},
		"address":     {tok, fresh, "203.0.113.9", errBadAddress},
		"no address":  {tok, fresh, "", errBadAddress},
		"token":       {http.Header{"X-Scm-Token": {"nope"}}, fresh, "10.1.2.3", errBadSignature},
		"stale":       {tok, stale, "10.1.2.3", errStale},
		"undated":     {tok, []byte(`{"eventType":"git.push"}`), "10.1.2.3", errStale},
	} {
		if err := az.verify(c.header, c.body, c.addr, dir, now); !errors.Is(err, c.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestHostConfig(t *testing.T) {
	for _, c := range []hostConfig{
		{ID: "Bad", Type: typeGitHub},
		{ID: "x", Type: "svn"},
		{ID: "x", Type: typeGitea},
		{ID: "x", Type: typeBitbucketDataCenter},
		{ID: "x", Type: typeGitHub, WebhookSecret: "../etc/passwd"},
		{ID: "x", Type: typeGitHub, AllowedAddresses: []string{"nope"}},
	} {
		if _, err := newHost(c); err == nil {
			t.Errorf("%+v taken", c)
		}
	}
	h, err := newHost(hostConfig{ID: "x", Type: typeGitHub, Read: credential.Config{Source: credential.Token, Token: &credential.TokenSource{File: "t"}}})
	if err != nil || h.BaseURL != "https://github.com" || !h.verifyForwarded() {
		t.Errorf("%+v %v", h, err)
	}
	off := false
	h, _ = newHost(hostConfig{ID: "x", Type: typeGitHub, Read: credential.Config{Source: credential.Token, Token: &credential.TokenSource{File: "t"}}, VerifyForwarded: &off})
	if h.verifyForwarded() {
		t.Error("verifyForwarded false")
	}
	h, _ = newHost(hostConfig{ID: "x", Type: typeGitHub})
	if h.verifyForwarded() {
		t.Error("nothing to check with")
	}
}

// A self-hosted host on a private CA is reached only with its caFile.
func TestHostCAFile(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`[{"name": "main", "commit": {"sha": "86378926c25f4b8310d3cc37f215eb6f25712850"}}]`))
	}))
	defer srv.Close()
	dir := t.TempDir()
	ca := filepath.Join(dir, "ca.pem")
	os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}), 0o600)
	os.WriteFile(filepath.Join(dir, "api"), []byte("token\n"), 0o600)
	branches := func(c hostConfig) error {
		h, err := newHost(c)
		if err != nil {
			t.Fatal(err)
		}
		client, repo, err := h.apiClient(dir, "api", "acme/platform")
		if err != nil {
			t.Fatal(err)
		}
		_, _, err = client.Git.ListBranches(context.Background(), repo, scm.ListOptions{Page: 1, Size: 10})
		return err
	}
	c := hostConfig{ID: "ghe", Type: typeGitHub, BaseURL: srv.URL}
	if err := branches(c); err == nil {
		t.Error("an untrusted certificate was taken")
	}
	c.CAFile = ca
	if err := branches(c); err != nil {
		t.Errorf("with caFile: %v", err)
	}
	if _, err := newHost(hostConfig{ID: "ghe", Type: typeGitHub, BaseURL: srv.URL, CAFile: filepath.Join(dir, "api")}); err == nil {
		t.Error("a caFile with no certificate was taken")
	}
}

// A host is named for people by its title, else by its type.
func TestHostTitle(t *testing.T) {
	for _, c := range []struct {
		hostConfig
		want string
	}{
		{hostConfig{ID: "gh", Type: typeGitHub}, "GitHub"},
		{hostConfig{ID: "dc", Type: typeBitbucketDataCenter, BaseURL: "https://b"}, "Bitbucket"},
		{hostConfig{ID: "ghe", Type: typeGitHub, Title: " GitHub Enterprise "}, "GitHub Enterprise"},
	} {
		h, err := newHost(c.hostConfig)
		if err != nil || h.Title != c.want {
			t.Errorf("%+v: %v", c, err)
		}
	}
	if _, err := newHost(hostConfig{ID: "x", Type: typeGitHub, Title: strings.Repeat("a", 101)}); err == nil {
		t.Error("a long title is taken")
	}
	for _, typ := range hostTypes {
		if hostTitles[typ] == "" {
			t.Errorf("%s has no name", typ)
		}
	}
}
