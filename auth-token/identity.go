package main

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

const (
	jwtIssuer        = "kigumi"
	jwtLeeway        = 30 * time.Second
	jwksTimeout      = 2 * time.Second
	jwksRefetchGap   = 30 * time.Second
	jwksRetryBackoff = 2 * time.Second
	maxTokenLife     = 5 * time.Minute
	maxJWKSBytes     = 1 << 20
	jwksPathOnCore   = "/_kigumi/jwks"
	identityHeader   = "X-Kigumi-Identity"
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
// turn into a stream of requests to core. Fetches run outside mu, concurrent
// ones share a single request, and a lookup of a cached key never waits on one.
// While nothing is cached, a failed fetch is not retried for jwksRetryBackoff.
type keyStore struct {
	url    string
	client *http.Client
	now    func() time.Time

	mu        sync.Mutex
	keys      map[string]ed25519.PublicKey
	lastFetch time.Time // start of the latest fetch
	downUntil time.Time // no fetch before this while nothing is cached
	inflight  *keyFetch // the fetch in progress, if any
}

// keyFetch is one JWKS request that every concurrent caller waits on.
type keyFetch struct{ done chan struct{} }

func newKeyStore(url string, client *http.Client) *keyStore {
	if client == nil {
		client = &http.Client{Timeout: jwksTimeout}
	}
	return &keyStore{url: url, client: client, now: time.Now, keys: map[string]ed25519.PublicKey{}}
}

// key returns the public key for kid, fetching the JWKS when it is unknown.
func (k *keyStore) key(ctx context.Context, kid string) (ed25519.PublicKey, error) {
	k.mu.Lock()
	if pub, ok := k.keys[kid]; ok {
		k.mu.Unlock()
		return pub, nil
	}
	f := k.inflight
	if f == nil {
		now := k.now()
		if len(k.keys) == 0 {
			if now.Before(k.downUntil) {
				k.mu.Unlock()
				return nil, fmt.Errorf("%w: recent fetch failed", errKeysUnavailable)
			}
		} else if now.Sub(k.lastFetch) < jwksRefetchGap {
			k.mu.Unlock()
			return nil, fmt.Errorf("%w: unknown key id", errInvalidIdentity)
		}
		f = &keyFetch{done: make(chan struct{})}
		k.inflight, k.lastFetch = f, now
		k.mu.Unlock()
		k.runFetch(f)
	} else {
		k.mu.Unlock()
		select {
		case <-f.done:
		case <-ctx.Done():
			return nil, fmt.Errorf("%w: %v", errKeysUnavailable, ctx.Err())
		}
	}

	k.mu.Lock()
	defer k.mu.Unlock()
	if pub, ok := k.keys[kid]; ok {
		return pub, nil
	}
	if len(k.keys) == 0 {
		return nil, fmt.Errorf("%w: no keys from core", errKeysUnavailable)
	}
	return nil, fmt.Errorf("%w: unknown key id", errInvalidIdentity)
}

// runFetch performs the request for f without holding mu and publishes the
// result. It uses its own context: the caller that happens to run it must not
// cancel the fetch for the others waiting on it.
func (k *keyStore) runFetch(f *keyFetch) {
	keys, err := k.fetch(context.Background())
	k.mu.Lock()
	defer k.mu.Unlock()
	if err == nil && len(keys) > 0 {
		k.keys = keys
	} else {
		slog.Warn("cannot fetch core's identity keys", "url", k.url, "keys", len(keys), "err", err)
		if len(k.keys) == 0 {
			k.downUntil = k.now().Add(jwksRetryBackoff)
		}
	}
	k.inflight = nil
	close(f.done)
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
	IdP    string   `json:"idp"`
	// RecentSignIn says the user proved who they are within core's
	// auth.sessions.recentSignIn.
	RecentSignIn bool `json:"recentSignIn"`
}

// identity is the user of a request, as core signed it.
type identity struct {
	Sub    string
	Groups []string
	Guest  bool
	Name   string
	Email  string
	IdP    string // the auth plugin that recognised them
	// RecentSignIn: they proved who they are recently, for actions that
	// ask for that.
	RecentSignIn bool
}

// verifier checks identity tokens issued by core for this plugin. Copied
// from permission-rbac; plugins share no code.
type verifier struct {
	keys     *keyStore
	audience string
}

// Verify returns the identity in token. The error wraps errInvalidIdentity
// or errKeysUnavailable.
func (v *verifier) Verify(ctx context.Context, token string) (identity, error) {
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
			return identity{}, errKeysUnavailable
		}
		return identity{}, fmt.Errorf("%w: %v", errInvalidIdentity, err)
	}
	// Core issues short-lived tokens; one claiming a far-off exp is not one of its.
	if claims.ExpiresAt == nil || claims.ExpiresAt.After(time.Now().Add(maxTokenLife+jwtLeeway)) {
		return identity{}, fmt.Errorf("%w: exp too far in the future", errInvalidIdentity)
	}
	if claims.Subject == "" {
		return identity{}, fmt.Errorf("%w: missing sub", errInvalidIdentity)
	}
	return identity{Sub: claims.Subject, Groups: claims.Groups, Guest: claims.Guest, Name: claims.Name, Email: claims.Email, IdP: claims.IdP, RecentSignIn: claims.RecentSignIn}, nil
}
