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

// ErrNotAssumable is an account the plugin may not assume: kigumi.yml does
// not let it assume accounts (plugins[].assumeServiceAccounts), or the
// account's entity does not name it in spec.assumableBy.
var ErrNotAssumable = errors.New("the plugin may not assume this service account: it needs plugins[].assumeServiceAccounts in kigumi.yml and the plugin in the account's spec.assumableBy")

// maxAssumed bounds the identities an Assumer keeps.
const maxAssumed = 1000

// Account is a service account as core answers it with its identity.
type Account struct {
	Sub    string   `json:"sub"`
	Name   string   `json:"name,omitempty"`
	Owner  string   `json:"owner"`
	Groups []string `json:"groups"`
}

// Assumer gives a plugin that kigumi.yml lets assume service accounts
// (plugins[].assumeServiceAccounts) the identity of an account whose
// ServiceAccount entity names it in spec.assumableBy, for the work of one
// entity, such as a Workflow whose trigger names the account. Core audits
// each identity it gives with that entity. Forward the token as
// identity.Header; it is kept, by account and entity, until a minute
// before it ends.
//
// Check that the account fits the work before using it, such as that its
// owner is the entity's: core checks only that its owner let the plugin.
type Assumer struct {
	core, token string
	client      *http.Client
	now         func() time.Time

	mu   sync.Mutex
	kept map[[2]string]assumed
}

type assumed struct {
	token   string
	account Account
	until   time.Time
}

// NewAssumer is an Assumer asking core at coreURL with the plugin's
// bearer token; a nil client is a default one.
func NewAssumer(coreURL, token string, client *http.Client) *Assumer {
	if client == nil {
		client = &http.Client{Timeout: timeout, Transport: logs.Transport(nil)}
	}
	return &Assumer{core: strings.TrimRight(coreURL, "/"), token: token, client: client, now: time.Now, kept: map[[2]string]assumed{}}
}

// Assume is the identity of the account sub, such as
// serviceaccount:default/ci-builder, for the entity for, such as
// workflow:default/build, and the account. ErrNotAssumable and
// ErrNoAccount are answers; ErrUnavailable is core or its catalog that
// cannot answer now.
func (a *Assumer) Assume(ctx context.Context, sub, forRef string) (string, Account, error) {
	key := [2]string{sub, forRef}
	a.mu.Lock()
	k, ok := a.kept[key]
	a.mu.Unlock()
	if ok && a.now().Before(k.until.Add(-renewEarly)) {
		return k.token, k.account, nil
	}
	tok, acct, until, err := a.ask(ctx, sub, forRef)
	if err != nil {
		return "", Account{}, err
	}
	a.mu.Lock()
	if len(a.kept) >= maxAssumed {
		for k, v := range a.kept {
			if !a.now().Before(v.until) {
				delete(a.kept, k)
			}
		}
		if len(a.kept) >= maxAssumed {
			a.kept = map[[2]string]assumed{}
		}
	}
	a.kept[key] = assumed{tok, acct, until}
	a.mu.Unlock()
	return tok, acct, nil
}

func (a *Assumer) ask(ctx context.Context, sub, forRef string) (string, Account, time.Time, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	body, _ := json.Marshal(map[string]string{"sub": sub, "for": forRef})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, a.core+path, bytes.NewReader(body))
	if err != nil {
		return "", Account{}, time.Time{}, err
	}
	req.Header.Set("Authorization", "Bearer "+a.token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := a.client.Do(req)
	if err != nil {
		return "", Account{}, time.Time{}, fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusForbidden:
		return "", Account{}, time.Time{}, ErrNotAssumable
	case http.StatusNotFound:
		return "", Account{}, time.Time{}, ErrNoAccount
	case http.StatusBadRequest:
		return "", Account{}, time.Time{}, fmt.Errorf("core refused the request: sub %q, for %q", sub, forRef)
	default:
		return "", Account{}, time.Time{}, fmt.Errorf("%w: status %d", ErrUnavailable, resp.StatusCode)
	}
	var out struct {
		Identity  string    `json:"identity"`
		ExpiresAt time.Time `json:"expiresAt"`
		Account   Account   `json:"account"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxBody)).Decode(&out); err != nil || out.Identity == "" || out.Account.Sub == "" || out.ExpiresAt.IsZero() {
		return "", Account{}, time.Time{}, fmt.Errorf("%w: a malformed answer", ErrUnavailable)
	}
	return out.Identity, out.Account, out.ExpiresAt, nil
}
