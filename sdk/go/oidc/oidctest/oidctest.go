// Package oidctest signs tokens as an OpenID provider or other JWT issuer
// does, for tests and demo issuers: RSA and EC keys, their JWK Set and
// compact JWS signatures.
package oidctest

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/json"
	"math/big"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/oidc"
)

// Key is a signing key: RSA (RS256) or EC P-256 (ES256).
type Key struct {
	Kid string
	Alg string
	RSA *rsa.PrivateKey
	EC  *ecdsa.PrivateKey
}

// NewRSAKey makes a 2048-bit RSA key for RS256.
func NewRSAKey(kid string) (Key, error) {
	k, err := rsa.GenerateKey(rand.Reader, 2048)
	return Key{Kid: kid, Alg: "RS256", RSA: k}, err
}

// NewECKey makes a P-256 key for ES256.
func NewECKey(kid string) (Key, error) {
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	return Key{Kid: kid, Alg: "ES256", EC: k}, err
}

// JWK is the key's public half as a JSON Web Key.
func (k Key) JWK() map[string]any {
	if k.RSA != nil {
		return map[string]any{"kty": "RSA", "kid": k.Kid, "use": "sig", "alg": k.Alg,
			"n": oidc.B64.EncodeToString(k.RSA.N.Bytes()), "e": oidc.B64.EncodeToString(big.NewInt(int64(k.RSA.E)).Bytes())}
	}
	b, _ := k.EC.PublicKey.Bytes() // 0x04 || x || y
	return map[string]any{"kty": "EC", "kid": k.Kid, "use": "sig", "crv": "P-256",
		"x": oidc.B64.EncodeToString(b[1:33]), "y": oidc.B64.EncodeToString(b[33:])}
}

// JWKS is the JWK Set of keys.
func JWKS(keys ...Key) []byte {
	set := make([]map[string]any, len(keys))
	for i, k := range keys {
		set[i] = k.JWK()
	}
	b, _ := json.Marshal(map[string]any{"keys": set})
	return b
}

// Sign makes a compact JWS of claims under header, by default {alg, kid,
// typ: JWT}.
func (k Key) Sign(header, claims map[string]any) (string, error) {
	if header == nil {
		header = map[string]any{"alg": k.Alg, "kid": k.Kid, "typ": "JWT"}
	}
	h, err := json.Marshal(header)
	if err != nil {
		return "", err
	}
	c, err := json.Marshal(claims)
	if err != nil {
		return "", err
	}
	input := oidc.B64.EncodeToString(h) + "." + oidc.B64.EncodeToString(c)
	digest := sha256.Sum256([]byte(input))
	var sig []byte
	if k.RSA != nil {
		sig, err = rsa.SignPKCS1v15(rand.Reader, k.RSA, crypto.SHA256, digest[:])
	} else {
		var r, s *big.Int
		r, s, err = ecdsa.Sign(rand.Reader, k.EC, digest[:])
		if err == nil {
			sig = make([]byte, 64)
			r.FillBytes(sig[:32])
			s.FillBytes(sig[32:])
		}
	}
	if err != nil {
		return "", err
	}
	return input + "." + oidc.B64.EncodeToString(sig), nil
}
