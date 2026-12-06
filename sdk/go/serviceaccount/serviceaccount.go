// Package serviceaccount gives a plugin the identity of the service account
// kigumi.yml binds to it (plugins[].serviceAccount), to call capabilities
// as the account when no user is asking: forward Identity's token as
// identity.Header. Core signs it for this plugin, for 5 minutes; Source
// asks again a minute before it ends, once for all callers.
//
// Check the user's own permission first, and ask only about what the user
// asked about: the account may read more than the user, and what it reads
// must not reach a user who may not.
package serviceaccount

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/logs"
)

const (
	path       = "/_kigumi/service-identities"
	renewEarly = time.Minute
	maxBody    = 1 << 20
	timeout    = 5 * time.Second
)

var (
	// ErrNotBound is a plugin kigumi.yml binds no service account to.
	ErrNotBound = errors.New("no service account is bound to this plugin (plugins[].serviceAccount in kigumi.yml)")
	// ErrNoAccount is a bound account the catalog has no ServiceAccount
	// entity for, or whose owner is gone.
	ErrNoAccount = errors.New("the bound service account is not in the catalog, or its owner is gone")
	// ErrUnavailable is core, or its catalog, that cannot answer now.
	ErrUnavailable = errors.New("cannot get the service account's identity now")
)

// Source holds the bound account's identity and renews it.
type Source struct {
	core, token string
	client      *http.Client
	now         func() time.Time

	mu      sync.Mutex
	current string
	sub     string
	until   time.Time
	pending *fetch
}

type fetch struct {
	done chan struct{}
	err  error
}

// New is a Source asking core at coreURL with the plugin's bearer token;
// a nil client is a default one.
func New(coreURL, token string, client *http.Client) *Source {
	if client == nil {
		client = &http.Client{Timeout: timeout, Transport: logs.Transport(nil)}
	}
	return &Source{core: strings.TrimRight(coreURL, "/"), token: token, client: client, now: time.Now}
}

// Identity is the account's identity, to forward as X-Kigumi-Identity,
// and its sub, such as serviceaccount:default/deploy-bot.
func (s *Source) Identity(ctx context.Context) (token, sub string, err error) {
	s.mu.Lock()
	if s.current != "" && s.now().Before(s.until.Add(-renewEarly)) {
		token, sub = s.current, s.sub
		s.mu.Unlock()
		return token, sub, nil
	}
	f := s.pending
	if f == nil {
		f = &fetch{done: make(chan struct{})}
		s.pending = f
		go s.renew(f)
	}
	s.mu.Unlock()
	select {
	case <-f.done:
	case <-ctx.Done():
		return "", "", ctx.Err()
	}
	if f.err != nil {
		return "", "", f.err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.current, s.sub, nil
}

// renew asks core once, for every caller waiting on f.
func (s *Source) renew(f *fetch) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	tok, sub, until, err := s.ask(ctx)
	s.mu.Lock()
	if err == nil {
		s.current, s.sub, s.until = tok, sub, until
	}
	f.err = err
	s.pending = nil
	s.mu.Unlock()
	close(f.done)
}

func (s *Source) ask(ctx context.Context) (string, string, time.Time, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.core+path, bytes.NewReader([]byte("{}")))
	if err != nil {
		return "", "", time.Time{}, err
	}
	req.Header.Set("Authorization", "Bearer "+s.token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := s.client.Do(req)
	if err != nil {
		return "", "", time.Time{}, fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusForbidden:
		return "", "", time.Time{}, ErrNotBound
	case http.StatusNotFound:
		return "", "", time.Time{}, ErrNoAccount
	default:
		return "", "", time.Time{}, fmt.Errorf("%w: status %d", ErrUnavailable, resp.StatusCode)
	}
	var out struct {
		Identity  string    `json:"identity"`
		ExpiresAt time.Time `json:"expiresAt"`
		Account   struct {
			Sub string `json:"sub"`
		} `json:"account"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxBody)).Decode(&out); err != nil || out.Identity == "" || out.Account.Sub == "" || out.ExpiresAt.IsZero() {
		return "", "", time.Time{}, fmt.Errorf("%w: a malformed answer", ErrUnavailable)
	}
	return out.Identity, out.Account.Sub, out.ExpiresAt, nil
}
