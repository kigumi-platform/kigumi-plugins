package main

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

// TestRealVault runs scenario against a real Vault or OpenBao in dev mode,
// which holds nothing else (README.md, Development):
//
//	SECRET_STORE_VAULT_TEST_ADDR=http://127.0.0.1:18200 SECRET_STORE_VAULT_TEST_TOKEN=dev-root go test -run TestRealVault .
func TestRealVault(t *testing.T) {
	addr, root := os.Getenv("SECRET_STORE_VAULT_TEST_ADDR"), os.Getenv("SECRET_STORE_VAULT_TEST_TOKEN")
	if addr == "" {
		t.Skip("SECRET_STORE_VAULT_TEST_ADDR is not set")
	}
	do := func(method, path string, body any) map[string]any {
		t.Helper()
		b, _ := json.Marshal(body)
		r, _ := http.NewRequestWithContext(context.Background(), method, addr+"/v1/"+path, bytes.NewReader(b))
		r.Header.Set("X-Vault-Token", root)
		resp, err := http.DefaultClient.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		out, _ := io.ReadAll(resp.Body)
		if resp.StatusCode > 299 {
			t.Fatalf("%s %s: %d %s", method, path, resp.StatusCode, out)
		}
		var v map[string]any
		json.Unmarshal(out, &v)
		return v
	}
	// Mounts and the sign-in method, as an administrator sets them up.
	for path, body := range map[string]map[string]any{
		"sys/mounts/old":     {"type": "kv", "options": map[string]string{"version": "1"}},
		"sys/mounts/transit": {"type": "transit"},
		"sys/auth/jwt":       {"type": "jwt"},
	} {
		what := strings.TrimPrefix(path, "sys/")
		kind, name, _ := strings.Cut(what, "/")
		if do("GET", "sys/"+kind, nil)[name+"/"] == nil {
			do("POST", path, body)
		}
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, _ := x509.MarshalPKIXPublicKey(&key.PublicKey)
	do("POST", "auth/jwt/config", map[string]any{"jwt_validation_pubkeys": []string{string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}))}})
	tok, err := jwt.NewWithClaims(jwt.SigningMethodES256, jwt.MapClaims{"sub": "kigumi", "aud": "vault", "iss": "test", "iat": time.Now().Unix(), "exp": time.Now().Add(time.Hour).Unix()}).SignedString(key)
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "jwt")
	os.WriteFile(file, []byte(tok), 0o600)

	// The policy the README gives, and ones that are wrong.
	names := func(team string) string {
		return fmt.Sprintf(`path "secret/metadata/teams/%[1]s/*" { capabilities = ["read", "list"] }
path "secret/subkeys/teams/%[1]s/*" { capabilities = ["read"] }
`, team)
	}
	for role, policy := range map[string]string{
		"kigumi-payments": names("payments") + `path "old/metadata/teams/payments/*" { capabilities = ["read"] }
path "transit/metadata/teams/payments/*" { capabilities = ["read"] }`,
		"kigumi-checkout": names("checkout"),
		"too-strong":      names("payments") + `path "secret/data/teams/payments/*" { capabilities = ["read"] }`,
		"one-too-many":    names("payments") + `path "secret/data/teams/payments/prod/github" { capabilities = ["read"] }`,
		"destroyer":       names("payments") + `path "secret/destroy/teams/payments/*" { capabilities = ["update"] }`,
		"deep":            names("payments") + `path "secret/data/teams/payments/prod/*" { capabilities = ["read"] }`,
		"blind":           `path "secret/metadata/other" { capabilities = ["read"] }`,
	} {
		do("PUT", "sys/policies/acl/"+role, map[string]any{"policy": policy})
		do("POST", "auth/jwt/role/"+role, map[string]any{"role_type": "jwt", "user_claim": "sub", "bound_audiences": []string{"vault"}, "bound_subject": "kigumi", "token_policies": []string{role}, "token_ttl": "10m"})
	}

	put := func(path string, props ...string) {
		data := map[string]string{}
		for _, p := range props {
			data[p] = marker
		}
		do("POST", "secret/data/"+escape(path), map[string]any{"data": data})
	}
	for _, p := range []string{"github", "github/app", "gone", "ending", "empty", "odd name?#%"} {
		do("DELETE", "secret/metadata/"+escape("teams/payments/prod/"+p), nil)
	}
	put("teams/payments/prod/github", "old")
	put("teams/payments/prod/github", "token", "user")
	do("POST", "secret/metadata/teams/payments/prod/github", map[string]any{"custom_metadata": map[string]string{"rotate-by": "2027-01-01", "note": marker}})
	put("teams/payments/prod/github/app", "id")
	put("teams/payments/prod/gone", "x")
	do("DELETE", "secret/data/teams/payments/prod/gone", nil)
	do("POST", "secret/metadata/teams/payments/prod/ending", map[string]any{"delete_version_after": "3h"})
	put("teams/payments/prod/ending", "token")
	do("POST", "secret/metadata/teams/payments/prod/empty", map[string]any{"custom_metadata": map[string]string{"a": "b"}})
	put("teams/payments/prod/odd name?#%", "token")
	put("teams/payments/dev/db", "password")
	put("teams/checkout/prod/stripe", "key")
	put("teams/payments-eu/x", "key")

	g := rigFor(t, fmt.Sprintf(`{"connections": [{"name": "vault", "address": %q, "auth": {"method": "jwt", "tokenFile": %q}, "defaults": {"mount": "secret"}, "allow": %s}]}`, addr, file, limits))
	scenario(t, g)
	if f := g.list("payments", url.Values{}); f.Items[3].Secret.Version != "2" {
		t.Errorf("%+v", f)
	}
	g.s.checkVaults(t.Context())
	if s := g.do("GET", "/_kigumi/health", "").Body.String(); !strings.Contains(s, `"Reachable"`) {
		t.Error(s)
	}
	// Its tokens end with it.
	v := g.s.vaults[0]
	used := v.tokens["kigumi-payments"].value
	g.s.close(t.Context())
	if err := v.send(t.Context(), "lookup-self", "GET", "auth/token/lookup-self", used, nil, nil); status(err) != 403 {
		t.Errorf("a token outlived the plugin: %v", err)
	}
}
