package oidc_test

import (
	"crypto"
	"crypto/hmac"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/json"
	"strings"
	"testing"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/oidc"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/oidc/oidctest"
)

var b64 = oidc.B64

func newRSAKey(t *testing.T, kid string) oidctest.Key {
	t.Helper()
	k, err := oidctest.NewRSAKey(kid)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func newECKey(t *testing.T, kid string) oidctest.Key {
	t.Helper()
	k, err := oidctest.NewECKey(kid)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func sign(t *testing.T, k oidctest.Key, header, claims map[string]any) string {
	t.Helper()
	tok, err := k.Sign(header, claims)
	if err != nil {
		t.Fatal(err)
	}
	return tok
}

func jwksOf(keys ...map[string]any) []byte {
	b, _ := json.Marshal(map[string]any{"keys": keys})
	return b
}

func TestParseJWKS(t *testing.T) {
	r := newRSAKey(t, "r")
	e := newECKey(t, "e")
	small, _ := rsa.GenerateKey(rand.Reader, 1024)
	weak := oidctest.Key{Kid: "small", Alg: "RS256", RSA: small}.JWK()
	enc := r.JWK()
	enc["use"] = "enc"
	offCurve := e.JWK()
	offCurve["y"] = offCurve["x"]
	keys, err := oidc.ParseJWKS(jwksOf(r.JWK(), e.JWK(), weak, enc, offCurve, map[string]any{"kty": "OKP", "crv": "Ed25519", "x": "AA"}, map[string]any{"kty": "EC", "crv": "P-192"}))
	if err != nil {
		t.Fatal(err)
	}
	if len(keys) != 2 || keys[0].Kid != "r" || keys[1].Kid != "e" {
		t.Fatalf("keys %+v", keys)
	}
	for _, bad := range []string{`{}`, `{"keys":[]}`, `nope`, string(jwksOf(weak))} {
		if _, err := oidc.ParseJWKS([]byte(bad)); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
}

func TestVerifyJWS(t *testing.T) {
	r := newRSAKey(t, "r")
	e := newECKey(t, "e")
	keys, err := oidc.ParseJWKS(jwksOf(r.JWK(), e.JWK()))
	if err != nil {
		t.Fatal(err)
	}
	claims := map[string]any{"sub": "x"}
	verifies := func(token string) bool {
		j, err := oidc.ParseJWS(token)
		if err != nil {
			return false
		}
		for _, k := range keys {
			if j.KeyMatches(k) && j.Verify(k) == nil {
				return true
			}
		}
		return false
	}
	if !verifies(sign(t, r, nil, claims)) || !verifies(sign(t, e, nil, claims)) {
		t.Fatal("good tokens rejected")
	}
	// No kid: any key of the right type may verify.
	if !verifies(sign(t, r, map[string]any{"alg": "RS256"}, claims)) {
		t.Fatal("token without kid rejected")
	}

	good := sign(t, r, nil, claims)
	parts := strings.Split(good, ".")
	hdr := func(h map[string]any) string { b, _ := json.Marshal(h); return b64.EncodeToString(b) }
	body := b64.EncodeToString([]byte(`{"sub":"y"}`))
	mac := hmac.New(sha256.New, []byte("client-secret"))
	mac.Write([]byte(hdr(map[string]any{"alg": "HS256"}) + "." + parts[1]))
	// An RS256 signature made by PSS must not pass as PKCS#1 v1.5, and vice versa.
	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	pss, _ := rsa.SignPSS(rand.Reader, r.RSA, crypto.SHA256, digest[:], nil)
	// The EC key's signature on an RS256 header.
	ecSig := strings.Split(sign(t, e, map[string]any{"alg": "RS256", "kid": "e"}, claims), ".")[2]
	esParts := strings.Split(sign(t, e, nil, claims), ".")

	for name, tok := range map[string]string{
		"payload swapped":  parts[0] + "." + body + "." + parts[2],
		"alg none":         hdr(map[string]any{"alg": "none"}) + "." + parts[1] + ".",
		"HS256":            hdr(map[string]any{"alg": "HS256"}) + "." + parts[1] + "." + b64.EncodeToString(mac.Sum(nil)),
		"crit":             hdr(map[string]any{"alg": "RS256", "kid": "r", "crit": []string{"exp"}}) + "." + parts[1] + "." + parts[2],
		"two parts":        parts[0] + "." + parts[1],
		"four parts":       good + ".x",
		"bad base64":       parts[0] + "." + parts[1] + ".***",
		"PSS as RS256":     parts[0] + "." + parts[1] + "." + b64.EncodeToString(pss),
		"EC sig for RSA":   hdr(map[string]any{"alg": "RS256", "kid": "e"}) + "." + parts[1] + "." + ecSig,
		"unknown kid":      hdr(map[string]any{"alg": "RS256", "kid": "zz"}) + "." + parts[1] + "." + parts[2],
		"ES384 with P-256": hdr(map[string]any{"alg": "ES384", "kid": "e"}) + "." + esParts[1] + "." + esParts[2],
		"header not JSON":  b64.EncodeToString([]byte("nope")) + "." + parts[1] + "." + parts[2],
	} {
		if verifies(tok) {
			t.Errorf("%s: accepted", name)
		}
	}
}
