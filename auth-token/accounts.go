package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/authz"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/identity"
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
func (s *server) accountPermission() string { return s.name + ".service-account-tokens.create" }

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
func (s *server) serviceIdentity(ctx context.Context, sub string) (actor, error) {
	if !isAccount(sub) {
		return actor{}, errBadAccount
	}
	body, _ := json.Marshal(map[string]string{"sub": sub})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.core+serviceIdentitiesPath, bytes.NewReader(body))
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
	a, err := s.serviceIdentity(r.Context(), sub)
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
	a, err := s.serviceIdentity(r.Context(), sub)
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
	origin, ok := readOrigin(w, r.URL.Query())
	if !ok {
		return
	}
	all := s.store.list(func(r *record) bool { return r.Owner.Sub == a.Sub })
	items := []item{}
	for _, rec := range all {
		if origin.match(&rec) {
			items = append(items, s.item(rec, true))
		}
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
	out := map[string]any{
		"items":   items,
		"account": accountItem{Sub: a.Sub, Name: a.Name, Owner: a.Owner},
		"manage":  manage,
		"create":  create,
		"limits":  map[string]int{"maxLifetimeDays": cfg.MaxLifetimeDays, "defaultLifetimeDays": cfg.DefaultLifetimeDays, "maxPerUser": cfg.MaxPerUser},
	}
	if fed := s.federationSummary(r.Context(), cfg, a.Sub, all); fed != nil {
		out["federation"] = fed
	}
	writeJSON(w, http.StatusOK, out)
}

// accountItem is an account a user may act for.
type accountItem struct {
	Sub   string `json:"sub"`
	Name  string `json:"name,omitempty"`
	Owner string `json:"owner"`
}

// listAccounts answers the service accounts c's groups own, for the
// accounts page. Those who manage tokens find any other account's on the
// page of every user's tokens: there may be hundreds.
func (s *server) listAccounts(w http.ResponseWriter, r *http.Request, c caller) {
	all, err := s.accounts(r)
	if err != nil && !errors.Is(err, errNoCatalog) {
		slog.WarnContext(r.Context(), "cannot list service accounts", "err", err)
		writeError(w, http.StatusServiceUnavailable, "catalog_unavailable", "cannot list service accounts now; try again shortly")
		return
	}
	items := []accountItem{}
	for _, a := range all {
		if slices.Contains(c.id.Groups, a.Owner) {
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

const (
	// accountCheckEvery is how often the accounts with tokens in force are
	// looked up, to end the tokens of those removed from the catalog.
	accountCheckEvery = 5 * time.Minute
	// accountGrace is how long an account must be missing before its
	// tokens end for good, so a catalog briefly without it, as while a
	// source reloads, breaks no pipeline. Core refuses the tokens meanwhile.
	accountGrace = time.Hour
)

// checkAccounts ends the tokens of service accounts missing from the
// catalog for accountGrace, so lists say they no longer work and an account
// made later under the same name never brings them back. missing holds
// when each account was first found missing; an account core cannot look
// up now is neither.
func (s *server) checkAccounts(ctx context.Context, missing map[string]time.Time) {
	subs := map[string]bool{}
	for _, rec := range s.store.list(func(r *record) bool { _, ended := s.store.ended(r); return !ended && isAccount(r.Owner.Sub) }) {
		subs[rec.Owner.Sub] = true
	}
	for sub := range missing {
		if !subs[sub] {
			delete(missing, sub)
		}
	}
	now := s.now()
	for sub := range subs {
		_, err := s.serviceIdentity(ctx, sub)
		switch {
		case err == nil:
			delete(missing, sub)
			continue
		case !errors.Is(err, errNoAccount):
			slog.Warn("cannot look up a service account", "account", sub, "err", err)
			continue
		}
		if _, ok := missing[sub]; !ok {
			missing[sub] = now
		}
		if now.Sub(missing[sub]) < accountGrace {
			continue
		}
		gone, err := s.store.endTokens(func(r *record) bool { return r.Owner.Sub == sub }, endRemoved, "")
		if err != nil {
			slog.Error("cannot save tokens", "err", err)
			continue
		}
		delete(missing, sub)
		for _, rec := range gone {
			slog.Info("API token ended", "audit", true, "token", rec.ID, "name", rec.Name, "owner", rec.Owner.Sub, "reason", endRemoved)
		}
		s.reportEnded(nil, gone, endRemoved, "")
	}
}

// accountCardModule is the catalog card's module (catalog-entity-ui.v1),
// public: sandboxed frames load it without a user.
const accountCardModule = "/assets/account-card.js"

// extensions is the catalog-entity-ui.v1 answer: the Tokens card on
// ServiceAccount and User entities, plain markup the page draws with its
// kit.
var extensions, extensionsETag = func() ([]byte, string) {
	b, _ := json.Marshal(map[string]any{"items": []any{map[string]any{
		"id":        "tokens",
		"title":     "Tokens",
		"placement": "card",
		"module":    accountCardModule,
		"element":   "auth-token-account",
		"match":     map[string]any{"kinds": []string{"serviceaccount", "user"}},
		"kit":       true,
		"presence":  true,
	}}})
	sum := sha256.Sum256(b)
	return b, `"` + hex.EncodeToString(sum[:8]) + `"`
}()

// handleExtensions answers the catalog's question of what this plugin adds
// to entity pages.
func handleExtensions(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Set("ETag", extensionsETag)
	if r.Header.Get("If-None-Match") == extensionsETag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	h.Set("Content-Type", "application/json")
	w.Write(extensions)
}

// handlePresence answers whether the Tokens card has something for the
// user on an account's or a person's page: it does for those who may see
// their tokens, the person themselves or the account's owning group's
// members, and those who manage tokens. The operator decides whether the
// card shows to others.
func (s *server) handlePresence(w http.ResponseWriter, r *http.Request) {
	sub := r.URL.Query().Get("entity")
	if !strings.Contains(sub, ":") || !strings.Contains(sub, "/") {
		writeError(w, http.StatusBadRequest, "bad_entity", "entity is a ref, kind:namespace/name")
		return
	}
	answer := func(present bool) {
		writeJSON(w, http.StatusOK, map[string]any{"items": map[string]any{"tokens": map[string]bool{"present": present}}})
	}
	raw := r.Header.Get(identity.Header)
	id, err := s.verifier.Verify(r.Context(), raw)
	switch {
	case !isAccount(sub) && !strings.HasPrefix(sub, "user:") || raw == "" || errors.Is(err, identity.ErrInvalid) || id.Guest:
		answer(false)
		return
	case err != nil:
		writeError(w, http.StatusServiceUnavailable, "identity_unavailable", "cannot check who the user is now")
		return
	}
	c := caller{id, raw}
	if sub == id.Sub {
		answer(true)
		return
	}
	member, err := s.member(r, c, sub)
	if err != nil {
		writeError(w, http.StatusBadGateway, "account_unavailable", "cannot look up the service account now")
		return
	}
	if member {
		answer(true)
		return
	}
	manage, err := s.canManage(r, c)
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "permission_unavailable", "cannot check permissions now")
		return
	}
	answer(manage)
}
