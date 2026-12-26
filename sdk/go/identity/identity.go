// Package identity checks the X-Kigumi-Identity token core sends with a
// request made for a person: an EdDSA JWT core signs for the plugin it
// calls, verified with core's keys (GET /_kigumi/jwks), which are fetched
// once and again when a token names a key not yet known, at most every
// 30 seconds. Answer 401 for ErrInvalid and 503 for ErrUnavailable: core's
// keys could not be fetched, and the token may well be fine.
package identity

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

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/logs"
)

// Header carries the token.
const Header = "X-Kigumi-Identity"

const (
	jwtIssuer        = "kigumi"
	jwtLeeway        = 30 * time.Second
	jwksTimeout      = 2 * time.Second
	jwksRefetchGap   = time.Second
	jwksRetryBackoff = 2 * time.Second
	maxTokenLife     = 5 * time.Minute
	maxJWKSBytes     = 1 << 20
	jwksPath         = "/_kigumi/jwks"
)

var (
	// ErrInvalid is a token that is not acceptable: answer 401.
	ErrInvalid = errors.New("invalid identity")
	// ErrUnavailable is core's keys that could not be fetched, none being
	// known yet: answer 503.
	ErrUnavailable = errors.New("identity keys unavailable")
)

// keyStore caches core's Ed25519 public keys by kid. Each replica of core has a
// key of its own, so a kid unknown here may be of one that just started: it
// triggers a refetch, at most one per jwksRefetchGap, so a stream of bogus
// tokens cannot turn into a stream of requests to core. A lookup that comes
// too soon for that waits for the next. Fetches run outside mu, concurrent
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
	failed    bool      // the latest fetch did
}

// keyFetch is one JWKS request that every concurrent caller waits on.
type keyFetch struct{ done chan struct{} }

func newKeyStore(url string, client *http.Client) *keyStore {
	if client == nil {
		client = &http.Client{Timeout: jwksTimeout, Transport: logs.Transport(nil)}
	}
	return &keyStore{url: url, client: client, now: time.Now, keys: map[string]ed25519.PublicKey{}}
}

// key returns the public key for kid, fetching the JWKS when it is unknown.
// Only a fetch that began after the call can say that core has no such key.
func (k *keyStore) key(ctx context.Context, kid string) (ed25519.PublicKey, error) {
	asked := k.now()
	for {
		k.mu.Lock()
		if pub, ok := k.keys[kid]; ok {
			k.mu.Unlock()
			return pub, nil
		}
		now, f := k.now(), k.inflight
		if f == nil && len(k.keys) == 0 && now.Before(k.downUntil) {
			k.mu.Unlock()
			return nil, fmt.Errorf("%w: recent fetch failed", ErrUnavailable)
		}
		if f == nil && !k.lastFetch.IsZero() && !k.lastFetch.Before(asked) {
			failed := k.failed
			k.mu.Unlock()
			if failed {
				return nil, fmt.Errorf("%w: cannot fetch core's keys", ErrUnavailable)
			}
			return nil, fmt.Errorf("%w: unknown key id", ErrInvalid)
		}
		wait := time.Duration(0)
		if f == nil {
			if since := now.Sub(k.lastFetch); len(k.keys) > 0 && since >= 0 && since < jwksRefetchGap {
				wait = jwksRefetchGap - since
			} else {
				f = &keyFetch{done: make(chan struct{})}
				k.inflight, k.lastFetch = f, now
				k.mu.Unlock()
				k.runFetch(f)
				continue
			}
		}
		k.mu.Unlock()
		var next <-chan time.Time
		var done chan struct{}
		if f != nil {
			done = f.done
		} else {
			next = time.After(wait)
		}
		select {
		case <-done:
		case <-next:
		case <-ctx.Done():
			return nil, fmt.Errorf("%w: %v", ErrUnavailable, ctx.Err())
		}
	}
}

// runFetch performs the request for f without holding mu and publishes the
// result. It uses its own context: the caller that happens to run it must not
// cancel the fetch for the others waiting on it.
func (k *keyStore) runFetch(f *keyFetch) {
	keys, err := k.fetch(context.Background())
	k.mu.Lock()
	defer k.mu.Unlock()
	k.failed = err != nil || len(keys) == 0
	if !k.failed {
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

// Identity is the user of a request, as core signed it.
type Identity struct {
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

// Verifier checks the identity tokens core issues for one plugin.
type Verifier struct {
	keys     *keyStore
	audience string
}

// NewVerifier answers a verifier of the tokens core, at its address (such
// as KIGUMI_CORE), issues for the plugin audience, which is its name
// (KIGUMI_PLUGIN_NAME). client fetches core's keys; nil for a default
// with a short timeout.
func NewVerifier(core, audience string, client *http.Client) *Verifier {
	return &Verifier{keys: newKeyStore(strings.TrimSuffix(core, "/")+jwksPath, client), audience: audience}
}

// Verify answers the identity in token, the value of the Header a request
// came with. The error wraps ErrInvalid or ErrUnavailable.
func (v *Verifier) Verify(ctx context.Context, token string) (Identity, error) {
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
		if errors.Is(err, ErrUnavailable) {
			return Identity{}, ErrUnavailable
		}
		return Identity{}, fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	// Core issues short-lived tokens; one claiming a far-off exp is not one of its.
	if claims.ExpiresAt == nil || claims.ExpiresAt.After(time.Now().Add(maxTokenLife+jwtLeeway)) {
		return Identity{}, fmt.Errorf("%w: exp too far in the future", ErrInvalid)
	}
	if claims.Subject == "" {
		return Identity{}, fmt.Errorf("%w: missing sub", ErrInvalid)
	}
	return Identity{Sub: claims.Subject, Groups: claims.Groups, Guest: claims.Guest, Name: claims.Name, Email: claims.Email, IdP: claims.IdP, RecentSignIn: claims.RecentSignIn}, nil
}
