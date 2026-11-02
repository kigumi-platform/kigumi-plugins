package main

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

const (
	jwtIssuer       = "kigumi"
	jwtLeeway       = 30 * time.Second
	jwksTimeout     = 2 * time.Second
	jwksRefetchGap  = 30 * time.Second
	maxJWKSBytes    = 1 << 20
	jwksPathOnCore  = "/_kigumi/jwks"
	identityHeader  = "X-Kigumi-Identity"
	errNoIdentity   = "identity_required"
	errBadIdentity  = "invalid_identity"
	errIdentityDown = "identity_unavailable"
)

var (
	// errInvalidIdentity: the token is not acceptable. Callers answer 401.
	errInvalidIdentity = errors.New("invalid identity")
	// errKeysUnavailable: core's keys could not be fetched and none are cached.
	// Callers answer 503; the token may well be fine.
	errKeysUnavailable = errors.New("identity keys unavailable")
)

// keyStore caches core's Ed25519 public keys by kid. An unknown kid triggers a
// refetch, at most once per jwksRefetchGap, so a stream of bogus tokens cannot
// turn into a stream of requests to core.
type keyStore struct {
	url    string
	client *http.Client
	now    func() time.Time

	mu        sync.Mutex
	keys      map[string]ed25519.PublicKey
	lastFetch time.Time
}

func newKeyStore(url string, client *http.Client) *keyStore {
	if client == nil {
		client = &http.Client{Timeout: jwksTimeout}
	}
	return &keyStore{url: url, client: client, now: time.Now, keys: map[string]ed25519.PublicKey{}}
}

// key returns the public key for kid, fetching the JWKS when it is unknown.
func (k *keyStore) key(ctx context.Context, kid string) (ed25519.PublicKey, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if pub, ok := k.keys[kid]; ok {
		return pub, nil
	}
	// With nothing cached there is nothing to protect, so retry freely.
	if len(k.keys) > 0 && !k.lastFetch.IsZero() && k.now().Sub(k.lastFetch) < jwksRefetchGap {
		return nil, fmt.Errorf("%w: unknown key id", errInvalidIdentity)
	}
	k.lastFetch = k.now()
	keys, err := k.fetch(ctx)
	if err != nil {
		if len(k.keys) == 0 {
			return nil, fmt.Errorf("%w: %v", errKeysUnavailable, err)
		}
		return nil, fmt.Errorf("%w: unknown key id", errInvalidIdentity)
	}
	k.keys = keys
	if pub, ok := keys[kid]; ok {
		return pub, nil
	}
	return nil, fmt.Errorf("%w: unknown key id", errInvalidIdentity)
}

// fetch downloads and parses the JWKS. Keys that are not Ed25519 OKP keys are
// ignored.
func (k *keyStore) fetch(ctx context.Context) (map[string]ed25519.PublicKey, error) {
	ctx, cancel := context.WithTimeout(ctx, jwksTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, k.url, nil)
	if err != nil {
		return nil, err
	}
	resp, err := k.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("jwks: status %d", resp.StatusCode)
	}
	var doc struct {
		Keys []struct {
			Kty string `json:"kty"`
			Crv string `json:"crv"`
			Kid string `json:"kid"`
			X   string `json:"x"`
		} `json:"keys"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxJWKSBytes)).Decode(&doc); err != nil {
		return nil, fmt.Errorf("jwks: %w", err)
	}
	keys := map[string]ed25519.PublicKey{}
	for _, jk := range doc.Keys {
		if jk.Kty != "OKP" || jk.Crv != "Ed25519" || jk.Kid == "" {
			continue
		}
		x, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(jk.X, "="))
		if err != nil || len(x) != ed25519.PublicKeySize {
			continue
		}
		keys[jk.Kid] = ed25519.PublicKey(x)
	}
	return keys, nil
}

// identityClaims are the claims core puts in X-Kigumi-Identity.
type identityClaims struct {
	jwt.RegisteredClaims
	Groups []string `json:"groups"`
	Guest  bool     `json:"guest"`
	Name   string   `json:"name"`
	Email  string   `json:"email"`
}

// verifier checks identity tokens issued by core for this plugin.
type verifier struct {
	keys     *keyStore
	audience string
}

// Verify returns the identity in token, with entity kinds lowercased to match
// how policy subjects are stored. The error wraps errInvalidIdentity or
// errKeysUnavailable.
func (v *verifier) Verify(ctx context.Context, token string) (Identity, error) {
	var claims identityClaims
	_, err := jwt.ParseWithClaims(token, &claims, func(t *jwt.Token) (any, error) {
		kid, _ := t.Header["kid"].(string)
		if kid == "" {
			return nil, errors.New("missing key id")
		}
		return v.keys.key(ctx, kid)
	},
		jwt.WithValidMethods([]string{"EdDSA"}),
		jwt.WithIssuer(jwtIssuer),
		jwt.WithAudience(v.audience),
		jwt.WithLeeway(jwtLeeway),
		jwt.WithExpirationRequired(),
	)
	if err != nil {
		if errors.Is(err, errKeysUnavailable) {
			return Identity{}, errKeysUnavailable
		}
		return Identity{}, fmt.Errorf("%w: %v", errInvalidIdentity, err)
	}
	if claims.Subject == "" {
		return Identity{}, fmt.Errorf("%w: missing sub", errInvalidIdentity)
	}
	id := Identity{Sub: lowerKind(claims.Subject), Guest: claims.Guest, Name: claims.Name, Email: claims.Email}
	for _, g := range claims.Groups {
		id.Groups = append(id.Groups, lowerKind(g))
	}
	return id, nil
}

// lowerKind lowercases the kind part of an entity ref (User:default/alice ->
// user:default/alice); the namespace and name keep their case.
func lowerKind(ref string) string {
	if i := strings.IndexByte(ref, ':'); i >= 0 {
		return strings.ToLower(ref[:i]) + ref[i:]
	}
	return ref
}
