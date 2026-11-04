package main

// A small JOSE subset: JSON Web Keys (RSA and EC) and the verification of
// compact JWS signatures, enough to check OpenID Connect ID tokens with the
// standard library alone.

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rsa"
	_ "crypto/sha256" // registers SHA-256 for crypto.Hash
	_ "crypto/sha512" // registers SHA-384 and SHA-512
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"strings"
)

var b64 = base64.RawURLEncoding

// minRSABits is the smallest RSA modulus accepted from a JWKS.
const minRSABits = 2048

// jwk is one key of a JWK Set (RFC 7517); only the members used here.
type jwk struct {
	Kty string `json:"kty"`
	Kid string `json:"kid"`
	Use string `json:"use"`
	Alg string `json:"alg"`
	N   string `json:"n"`
	E   string `json:"e"`
	Crv string `json:"crv"`
	X   string `json:"x"`
	Y   string `json:"y"`
}

// publicKey is a parsed signing key and the id it was published under.
type publicKey struct {
	kid string
	alg string // the JWK's alg, "" when it does not restrict one
	key crypto.PublicKey
}

// parseJWKS returns the usable signature keys of a JWK Set. Keys of other
// types, for encryption, or malformed ones are skipped, so one odd key does
// not take the others down.
func parseJWKS(raw []byte) ([]publicKey, error) {
	var set struct {
		Keys []json.RawMessage `json:"keys"`
	}
	if err := json.Unmarshal(raw, &set); err != nil {
		return nil, fmt.Errorf("jwks: %w", err)
	}
	var keys []publicKey
	for _, rk := range set.Keys {
		var k jwk
		if json.Unmarshal(rk, &k) != nil || (k.Use != "" && k.Use != "sig") {
			continue
		}
		pub, err := k.publicKey()
		if err != nil {
			continue
		}
		keys = append(keys, publicKey{kid: k.Kid, alg: k.Alg, key: pub})
	}
	if len(keys) == 0 {
		return nil, errors.New("jwks: no usable signature keys")
	}
	return keys, nil
}

func (k jwk) publicKey() (crypto.PublicKey, error) {
	switch k.Kty {
	case "RSA":
		n, err1 := b64.DecodeString(k.N)
		e, err2 := b64.DecodeString(k.E)
		if err1 != nil || err2 != nil || len(e) == 0 || len(e) > 4 {
			return nil, errors.New("bad RSA key")
		}
		pub := &rsa.PublicKey{N: new(big.Int).SetBytes(n), E: int(new(big.Int).SetBytes(e).Int64())}
		if pub.N.BitLen() < minRSABits || pub.E < 3 || pub.E%2 == 0 {
			return nil, errors.New("weak RSA key")
		}
		return pub, nil
	case "EC":
		curve := curveByName(k.Crv)
		if curve == nil {
			return nil, fmt.Errorf("unsupported curve %q", k.Crv)
		}
		x, err1 := b64.DecodeString(k.X)
		y, err2 := b64.DecodeString(k.Y)
		size := (curve.Params().BitSize + 7) / 8
		if err1 != nil || err2 != nil || len(x) != size || len(y) != size {
			return nil, errors.New("bad EC key")
		}
		// ParseUncompressedPublicKey also checks that the point is on the curve.
		return ecdsa.ParseUncompressedPublicKey(curve, append(append([]byte{4}, x...), y...))
	}
	return nil, fmt.Errorf("unsupported key type %q", k.Kty)
}

func curveByName(name string) elliptic.Curve {
	switch name {
	case "P-256":
		return elliptic.P256()
	case "P-384":
		return elliptic.P384()
	case "P-521":
		return elliptic.P521()
	}
	return nil
}

// algorithm describes one accepted JWS "alg". Symmetric algorithms and
// "none" are never accepted: an ID token must be signed by the provider's
// published key, not by anyone who knows the client secret.
type algorithm struct {
	hash  crypto.Hash
	kind  string         // "RSA", "PSS" or "EC"
	curve elliptic.Curve // for EC
}

var algorithms = map[string]algorithm{
	"RS256": {crypto.SHA256, "RSA", nil},
	"RS384": {crypto.SHA384, "RSA", nil},
	"RS512": {crypto.SHA512, "RSA", nil},
	"PS256": {crypto.SHA256, "PSS", nil},
	"PS384": {crypto.SHA384, "PSS", nil},
	"PS512": {crypto.SHA512, "PSS", nil},
	"ES256": {crypto.SHA256, "EC", elliptic.P256()},
	"ES384": {crypto.SHA384, "EC", elliptic.P384()},
	"ES512": {crypto.SHA512, "EC", elliptic.P521()},
}

// jwsHeader is the protected header of a compact JWS.
type jwsHeader struct {
	Alg  string          `json:"alg"`
	Kid  string          `json:"kid"`
	Crit json.RawMessage `json:"crit"`
}

// parsedJWS is a compact JWS split into its parts, signature not yet checked.
type parsedJWS struct {
	header       jwsHeader
	payload      []byte
	signingInput []byte
	signature    []byte
}

// parseJWS splits a compact JWS and decodes its header and payload.
func parseJWS(token string) (*parsedJWS, error) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return nil, errors.New("token is not a compact JWS")
	}
	rawHeader, err := b64.DecodeString(parts[0])
	if err != nil {
		return nil, errors.New("token header is not base64url")
	}
	var h jwsHeader
	if err := json.Unmarshal(rawHeader, &h); err != nil {
		return nil, errors.New("token header is not JSON")
	}
	if len(h.Crit) > 0 {
		return nil, errors.New("token has critical header parameters")
	}
	if _, ok := algorithms[h.Alg]; !ok {
		return nil, fmt.Errorf("token algorithm %q is not accepted", h.Alg)
	}
	payload, err := b64.DecodeString(parts[1])
	if err != nil {
		return nil, errors.New("token payload is not base64url")
	}
	sig, err := b64.DecodeString(parts[2])
	if err != nil {
		return nil, errors.New("token signature is not base64url")
	}
	return &parsedJWS{header: h, payload: payload, signingInput: []byte(parts[0] + "." + parts[1]), signature: sig}, nil
}

// verify checks the signature with key, which must suit the header's alg.
func (p *parsedJWS) verify(k publicKey) error {
	alg := algorithms[p.header.Alg]
	if k.alg != "" && k.alg != p.header.Alg {
		return errors.New("key is for another algorithm")
	}
	h := alg.hash.New()
	h.Write(p.signingInput)
	digest := h.Sum(nil)
	switch pub := k.key.(type) {
	case *rsa.PublicKey:
		switch alg.kind {
		case "RSA":
			return rsa.VerifyPKCS1v15(pub, alg.hash, digest, p.signature)
		case "PSS":
			return rsa.VerifyPSS(pub, alg.hash, digest, p.signature, &rsa.PSSOptions{SaltLength: rsa.PSSSaltLengthEqualsHash})
		}
	case *ecdsa.PublicKey:
		if alg.kind != "EC" || pub.Curve != alg.curve {
			break
		}
		size := (alg.curve.Params().BitSize + 7) / 8
		if len(p.signature) != 2*size {
			return errors.New("bad signature length")
		}
		r := new(big.Int).SetBytes(p.signature[:size])
		s := new(big.Int).SetBytes(p.signature[size:])
		if !ecdsa.Verify(pub, digest, r, s) {
			return errors.New("bad signature")
		}
		return nil
	}
	return errors.New("key does not match the token algorithm")
}

// keyMatches reports whether k could have signed a token with this header:
// the same kid when the token names one, and a key type the alg uses.
func (p *parsedJWS) keyMatches(k publicKey) bool {
	if p.header.Kid != "" && k.kid != p.header.Kid {
		return false
	}
	switch k.key.(type) {
	case *rsa.PublicKey:
		kind := algorithms[p.header.Alg].kind
		return kind == "RSA" || kind == "PSS"
	case *ecdsa.PublicKey:
		return algorithms[p.header.Alg].kind == "EC"
	}
	return false
}
