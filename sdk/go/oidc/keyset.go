package oidc

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"sync"
	"time"
)

const (
	// KeysTTL is how long a fetched JWK Set is used before it is fetched
	// again.
	KeysTTL = time.Hour
	// MinRefetch limits fetches for a kid no cached key has, so tokens with
	// made-up kids cannot make a plugin hammer the issuer.
	MinRefetch = 10 * time.Second
	// maxKeysBody bounds a JWK Set's size.
	maxKeysBody = 1 << 20
)

// ErrNoKey is a token no key of the issuer's can have signed: its kid is
// not in the JWK Set, even fetched again.
var ErrNoKey = errors.New("no key matches the token's kid")

// KeySet caches an issuer's JWK Set. It fetches the set when first needed,
// after KeysTTL, and when a token names a kid no cached key has (the issuer
// rotated its keys), at most every MinRefetch. When a fetch fails the keys
// it had are kept, so a short outage of the issuer does not stop tokens it
// signed before; with none, Keys fails, and callers refuse the token.
type KeySet struct {
	// Client fetches the set; nil is http.DefaultClient.
	Client *http.Client
	// Now is the clock; nil is time.Now.
	Now func() time.Time
	// MinRefetch overrides the package's MinRefetch when not zero, as tests
	// do.
	MinRefetch time.Duration

	mu    sync.Mutex
	url   string
	keys  []PublicKey
	at    time.Time
	tried time.Time // the last fetch, whether it worked or not
}

func (s *KeySet) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

// Keys returns the keys of the set at url that could have signed j, from
// the cache or fetched as KeySet says. A url other than the cached set's
// starts the cache afresh.
func (s *KeySet) Keys(ctx context.Context, url string, j *JWS) ([]PublicKey, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if url != s.url {
		s.url, s.keys, s.at, s.tried = url, nil, time.Time{}, time.Time{}
	}
	now := s.now()
	match := func() []PublicKey {
		var out []PublicKey
		for _, k := range s.keys {
			if j.KeyMatches(k) {
				out = append(out, k)
			}
		}
		return out
	}
	minRefetch := MinRefetch
	if s.MinRefetch != 0 {
		minRefetch = s.MinRefetch
	}
	if s.keys != nil && now.Sub(s.at) < KeysTTL {
		if ks := match(); len(ks) > 0 {
			return ks, nil
		}
		if now.Sub(s.tried) < minRefetch {
			return nil, ErrNoKey
		}
	}
	s.tried = now
	keys, err := s.fetch(ctx, url)
	if err != nil {
		if s.keys == nil {
			return nil, err
		}
		slog.WarnContext(ctx, "jwks refresh failed; keeping the previous keys", "url", url, "err", err)
	} else {
		s.keys, s.at = keys, now
	}
	if ks := match(); len(ks) > 0 {
		return ks, nil
	}
	return nil, ErrNoKey
}

// Verify checks that j is signed by a key of the set at url.
func (s *KeySet) Verify(ctx context.Context, url string, j *JWS) error {
	keys, err := s.Keys(ctx, url, j)
	if err != nil {
		return err
	}
	for _, k := range keys {
		if j.Verify(k) == nil {
			return nil
		}
	}
	return errors.New("bad token signature")
}

func (s *KeySet) fetch(ctx context.Context, url string) ([]PublicKey, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	c := s.Client
	if c == nil {
		c = http.DefaultClient
	}
	resp, err := c.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxKeysBody))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("GET %s: HTTP %d", url, resp.StatusCode)
	}
	return ParseJWKS(body)
}
