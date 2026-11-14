package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strings"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/authz"
)

// A service account is a ServiceAccount catalog entity, for pipelines and
// other machines. Its tokens act as the account, with what its groups may
// do, not as the person who made them. The members of the group that owns
// the account make and revoke its tokens; those who may manage tokens may
// for any account.

const (
	accountPrefix = "serviceaccount:"
	// serviceIdentitiesPath is core's host API that answers an account and
	// its identity, for this plugin to check what the account may do.
	serviceIdentitiesPath = "/_kigumi/service-identities"
	// catalogEntities lists entities, for the accounts a user's groups own.
	catalogEntities = "/_kigumi/cap/catalog.v1/entities"
	maxAccounts     = 1000
)

var (
	errNoAccount  = errors.New("no such service account")
	errNotYours   = errors.New("not an owner of the service account")
	errNoCatalog  = errors.New("no catalog")
	errBadAccount = errors.New("not a service account ref")
)

// isAccount reports whether sub is a service account's.
func isAccount(sub string) bool { return strings.HasPrefix(sub, accountPrefix) }

// accountPermission lets a user make tokens for the service accounts their
// groups own. Without a permission.v1 provider everyone may.
func (s *server) accountPermission() string { return s.name + ".service-accounts.tokens" }

// account is a service account as core reads it from its entity.
type account struct {
	Sub    string   `json:"sub"`
	Name   string   `json:"name,omitempty"`
	Owner  string   `json:"owner"`
	Groups []string `json:"groups"`
}

// actor is a service account a user acts for, with the account's identity
// for this plugin, to ask what it may do.
type actor struct {
	account
	raw string
}

// serviceIdentity asks core for the account sub and its identity.
func (s *server) serviceIdentity(r *http.Request, sub string) (actor, error) {
	if !isAccount(sub) {
		return actor{}, errBadAccount
	}
	body, _ := json.Marshal(map[string]string{"sub": sub})
	req, err := http.NewRequestWithContext(r.Context(), http.MethodPost, s.core+serviceIdentitiesPath, bytes.NewReader(body))
	if err != nil {
		return actor{}, err
	}
	req.Header.Set("Authorization", "Bearer "+s.authz.Token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := s.client.Do(req)
	if err != nil {
		return actor{}, fmt.Errorf("%w: %v", errCoreUnavailable, err)
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusNotFound:
		return actor{}, errNoAccount
	case http.StatusBadRequest:
		return actor{}, errBadAccount
	default:
		return actor{}, fmt.Errorf("%w: %s: status %d", errCoreUnavailable, serviceIdentitiesPath, resp.StatusCode)
	}
	var out struct {
		Identity string  `json:"identity"`
		Account  account `json:"account"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&out); err != nil || out.Identity == "" || out.Account.Sub != sub {
		return actor{}, fmt.Errorf("%w: %s: bad answer", errCoreUnavailable, serviceIdentitiesPath)
	}
	return actor{out.Account, out.Identity}, nil
}

// actFor answers the account sub when c may act for it: a member of the
// group that owns it, or someone who may manage tokens.
func (s *server) actFor(r *http.Request, c caller, sub string) (actor, error) {
	a, err := s.serviceIdentity(r, sub)
	if err != nil {
		return actor{}, err
	}
	if slices.Contains(c.id.Groups, a.Owner) {
		return a, nil
	}
	manage, err := s.canManage(r, c)
	switch {
	case err != nil:
		return actor{}, err
	case !manage:
		return actor{}, errNotYours
	}
	return a, nil
}

// member reports whether c is in the group that owns account sub. A
// service account that is gone has no members.
func (s *server) member(r *http.Request, c caller, sub string) (bool, error) {
	if !isAccount(sub) {
		return false, nil
	}
	a, err := s.serviceIdentity(r, sub)
	switch {
	case errors.Is(err, errNoAccount):
		return false, nil
	case err != nil:
		return false, err
	}
	return slices.Contains(c.id.Groups, a.Owner), nil
}

// mayHandle reports whether c may see, rename and revoke the tokens of
// sub: their own, a service account's their group owns, or anyone's for
// those who may manage tokens.
func (s *server) mayHandle(r *http.Request, c caller, sub string) (bool, error) {
	if sub == c.id.Sub {
		return true, nil
	}
	if ok, err := s.member(r, c, sub); ok || err != nil {
		return ok, err
	}
	return s.canManage(r, c)
}

// canCreateFor reports whether c, who may act for an account, may make it
// tokens: the permission, or managing tokens.
func (s *server) canCreateFor(r *http.Request, c caller) (bool, error) {
	allow, enforced, err := s.authz.Authorize(r.Context(), c.raw, []authz.Check{{Permission: s.accountPermission()}, {Permission: s.managePermission()}})
	if err != nil {
		return false, err
	}
	return !enforced || allow[0] || allow[1], nil
}

// writeAccountError answers an account c cannot act for.
func writeAccountError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, errBadAccount):
		writeError(w, http.StatusBadRequest, "bad_request", "name a service account: serviceaccount:default/<name>")
	case errors.Is(err, errNoAccount), errors.Is(err, errNotYours):
		writeError(w, http.StatusNotFound, "not_found", "no such service account, or your groups do not own it")
	default:
		slog.WarnContext(r.Context(), "cannot check a service account", "err", err)
		writeError(w, http.StatusServiceUnavailable, "permission_unavailable", "cannot check the service account now; try again shortly")
	}
}

// listAccountTokens answers the tokens of the service account in
// ?account=, for those who may act for it, with who made each.
func (s *server) listAccountTokens(w http.ResponseWriter, r *http.Request, c caller, cfg *config, sub string) {
	a, err := s.actFor(r, c, sub)
	if err != nil {
		writeAccountError(w, r, err)
		return
	}
	if err := s.store.refresh(owner{Sub: a.Sub, Name: a.Name}); err != nil {
		slog.ErrorContext(r.Context(), "cannot save tokens", "err", err)
	}
	recs := s.store.list(func(r *record) bool { return r.Owner.Sub == a.Sub })
	items := make([]item, len(recs))
	for i, rec := range recs {
		items[i] = s.item(rec, true)
	}
	create, err := s.canCreateFor(r, c)
	if err != nil {
		slog.WarnContext(r.Context(), "permission check failed", "err", err)
		create = true // the page offers it; making one checks again
	}
	manage, err := s.canManage(r, c)
	if err != nil {
		slog.WarnContext(r.Context(), "permission check failed", "err", err)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"items":   items,
		"account": accountItem{Sub: a.Sub, Name: a.Name, Owner: a.Owner},
		"manage":  manage,
		"create":  create,
		"limits":  map[string]int{"maxLifetimeDays": cfg.MaxLifetimeDays, "defaultLifetimeDays": cfg.DefaultLifetimeDays, "maxPerUser": cfg.MaxPerUser},
	})
}

// accountItem is an account a user may act for.
type accountItem struct {
	Sub   string `json:"sub"`
	Name  string `json:"name,omitempty"`
	Owner string `json:"owner"`
}

// listAccounts answers the service accounts c may act for: those their
// groups own, or every one for those who may manage tokens.
func (s *server) listAccounts(w http.ResponseWriter, r *http.Request, c caller) {
	manage, err := s.canManage(r, c)
	if err != nil {
		slog.WarnContext(r.Context(), "permission check failed", "err", err)
		manage = false
	}
	all, err := s.accounts(r)
	if err != nil && !errors.Is(err, errNoCatalog) {
		slog.WarnContext(r.Context(), "cannot list service accounts", "err", err)
		writeError(w, http.StatusServiceUnavailable, "catalog_unavailable", "cannot list service accounts now; try again shortly")
		return
	}
	items := []accountItem{}
	for _, a := range all {
		if manage || slices.Contains(c.id.Groups, a.Owner) {
			items = append(items, a)
		}
	}
	create, err := s.canCreateFor(r, c)
	if err != nil {
		slog.WarnContext(r.Context(), "permission check failed", "err", err)
		create = true // the page offers it; making one checks again
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items, "create": create})
}

// accounts lists every service account in the catalog, by name, with its
// owner. errNoCatalog: there is no catalog, so no accounts.
func (s *server) accounts(r *http.Request) ([]accountItem, error) {
	var list struct {
		Items []struct {
			Metadata struct {
				Namespace string `json:"namespace"`
				Name      string `json:"name"`
				Title     string `json:"title"`
			} `json:"metadata"`
			Relations []struct {
				Type      string `json:"type"`
				TargetRef string `json:"targetRef"`
			} `json:"relations"`
		} `json:"items"`
	}
	err := s.coreGet(r, catalogEntities+"?kind=serviceaccount&limit="+fmt.Sprint(maxAccounts), &list)
	if se := (*statusError)(nil); errors.As(err, &se) && se.code == http.StatusNotFound {
		return nil, errNoCatalog // no catalog.v1 provider: no accounts
	}
	if err != nil {
		return nil, err
	}
	out := []accountItem{}
	for _, e := range list.Items {
		ns := e.Metadata.Namespace
		if ns == "" {
			ns = "default"
		}
		a := accountItem{Sub: accountPrefix + ns + "/" + e.Metadata.Name, Name: e.Metadata.Title}
		for _, rel := range e.Relations {
			if rel.Type == "ownedBy" {
				a.Owner = rel.TargetRef
			}
		}
		if a.Owner != "" && ns == "default" {
			out = append(out, a)
		}
	}
	slices.SortFunc(out, func(a, b accountItem) int { return strings.Compare(a.Sub, b.Sub) })
	return out, nil
}
