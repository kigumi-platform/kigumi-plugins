package main

import (
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/audit"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/authz"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/identity"
)

const maxNameLen = 64

// item is a token as the API shows it: never the token itself.
type item struct {
	ID       string     `json:"id"`
	Name     string     `json:"name"`
	Hint     string     `json:"hint"`
	Created  time.Time  `json:"created"`
	Expires  time.Time  `json:"expires"`
	LastUsed *time.Time `json:"lastUsed"`
	LastFrom *client    `json:"lastFrom,omitempty"` // where it was last used from, when known
	// IdleUntil is when a token in force stops unless it is used before,
	// when that comes before it expires.
	IdleUntil   *time.Time `json:"idleUntil,omitempty"`
	Ended       *itemEnd   `json:"ended,omitempty"`     // how the token ended, when it has
	Scopes      []string   `json:"scopes"`              // empty: every plugin
	Permissions []string   `json:"permissions"`         // empty: every permission its owner has
	Owner       *itemOwner `json:"owner,omitempty"`     // in lists of other users' tokens
	CreatedBy   *itemOwner `json:"createdBy,omitempty"` // who made it, when known
	Client      *tool      `json:"client,omitempty"`    // the command-line tool it was made for, by signing it in
	Federated   *federated `json:"federated,omitempty"` // the platform token it was exchanged for
}

// itemEnd is how a token ended: when, why (one of endReasons) and, when a
// user ended it, who.
type itemEnd struct {
	At     time.Time `json:"at"`
	Reason string    `json:"reason"`
	By     string    `json:"by,omitempty"`
}

type itemOwner struct {
	Sub   string `json:"sub"`
	Name  string `json:"name,omitempty"`
	Email string `json:"email,omitempty"`
	// Active is when kigumi last knew the owner active and when their
	// tokens stop unless they are active again; absent when kigumi could
	// not say.
	Active *ownerActivity `json:"active,omitempty"`
}

func (s *server) item(r record, withOwner bool) item {
	it := item{ID: r.ID, Name: r.Name, Hint: r.Hint, Created: r.Created, Expires: r.Expires,
		Scopes: orEmpty(r.Scopes), Permissions: orEmpty(r.Permissions), Client: r.Client, Federated: r.Federated}
	idle := s.maxIdle()
	if e, ended := r.end(s.now(), idle); ended {
		it.Ended = &itemEnd{At: e.At, Reason: e.Reason, By: e.By}
	} else if at := r.idleAt(idle); idle > 0 && at.Before(r.Expires) {
		it.IdleUntil = &at
	}
	if r.CreatedBy.Sub != "" {
		it.CreatedBy = &itemOwner{Sub: r.CreatedBy.Sub, Name: r.CreatedBy.Name, Email: r.CreatedBy.Email}
	}
	if !r.LastUsed.IsZero() {
		t := r.LastUsed
		it.LastUsed = &t
	}
	if r.LastFrom.IP != "" {
		from := r.LastFrom
		it.LastFrom = &from
	}
	if withOwner {
		it.Owner = &itemOwner{Sub: r.Owner.Sub, Name: r.Owner.Name, Email: r.Owner.Email}
	}
	return it
}

// maxIdle is how long a token may go unused, 0 for ever.
func (s *server) maxIdle() time.Duration {
	if cfg := s.config(); cfg != nil {
		return time.Duration(cfg.MaxIdleDays) * day
	}
	return 0
}

// orEmpty answers l, or an empty list for nil.
func orEmpty(l []string) []string {
	if l == nil {
		return []string{}
	}
	return l
}

// caller is the signed-in user of a management request.
type caller struct {
	id  identity.Identity
	raw string // their X-Kigumi-Identity, for permission checks
}

// caller answers the user of a management request, or writes why there is
// none. Tokens are managed only by people signed in some other way: a
// token cannot make or revoke tokens, so a leaked one cannot outlive its
// expiry by making more.
func (s *server) caller(w http.ResponseWriter, r *http.Request) (caller, bool) {
	raw := r.Header.Get(identity.Header)
	if raw == "" {
		writeError(w, http.StatusUnauthorized, "unauthenticated", "sign in to manage API tokens")
		return caller{}, false
	}
	id, err := s.verifier.Verify(r.Context(), raw)
	switch {
	case errors.Is(err, identity.ErrUnavailable):
		writeError(w, http.StatusServiceUnavailable, "identity_unavailable", "cannot check who you are now; try again shortly")
		return caller{}, false
	case err != nil:
		writeError(w, http.StatusUnauthorized, "unauthenticated", "sign in to manage API tokens")
		return caller{}, false
	case id.Guest:
		writeError(w, http.StatusForbidden, "forbidden", "guests cannot have API tokens; sign in")
		return caller{}, false
	case id.IdP == s.name:
		writeError(w, http.StatusForbidden, "forbidden", "an API token cannot manage API tokens; sign in to do that")
		return caller{}, false
	}
	return caller{id, raw}, true
}

// recent reports whether c signed in recently, or writes 403
// recent_sign_in_required: making a token, or finding another user's by its
// value, is what a stolen session would be used for, so these need the user
// to have proved who they are recently, not only a session.
func recent(w http.ResponseWriter, c caller, what string) bool {
	if !c.id.RecentSignIn {
		writeError(w, http.StatusForbidden, "recent_sign_in_required", "sign in again to "+what+": it needs a recent sign-in")
		return false
	}
	return true
}

// canManage reports whether c may see and revoke every user's tokens.
// Without a permission.v1 provider nobody may.
func (s *server) canManage(r *http.Request, c caller) (bool, error) {
	allow, enforced, err := s.authz.Authorize(r.Context(), c.raw, []authz.Check{{Permission: s.managePermission()}})
	if err != nil {
		return false, err
	}
	return enforced && allow[0], nil
}

// canCreate reports whether c may make tokens: everyone may without a
// permission.v1 provider.
func (s *server) canCreate(r *http.Request, c caller) (bool, error) {
	allow, enforced, err := s.authz.Authorize(r.Context(), c.raw, []authz.Check{{Permission: s.createPermission()}})
	if err != nil {
		return false, err
	}
	return !enforced || allow[0], nil
}

// canSignIn reports whether c may approve command-line sign-ins: everyone
// may without a permission.v1 provider.
func (s *server) canSignIn(r *http.Request, c caller) (bool, error) {
	allow, enforced, err := s.authz.Authorize(r.Context(), c.raw, []authz.Check{{Permission: s.cliPermission()}})
	if err != nil {
		return false, err
	}
	return !enforced || allow[0], nil
}

// sameOrigin reports whether a browser sent r from this site's own pages.
// Requests from outside browsers carry neither header.
func sameOrigin(r *http.Request) bool {
	if v := r.Header.Get("Sec-Fetch-Site"); v != "" {
		return v == "same-origin"
	}
	if o := r.Header.Get("Origin"); o != "" {
		host := r.Header.Get("X-Forwarded-Host")
		if host == "" {
			host = r.Host
		}
		u, err := url.Parse(o)
		return err == nil && u.Host == host
	}
	return true
}

// serveAPI answers /api<mount>/tokens[/<id>]: rest is what follows
// /tokens.
func (s *server) serveAPI(w http.ResponseWriter, r *http.Request, rest string) {
	cfg := s.config()
	if cfg == nil {
		writeError(w, http.StatusServiceUnavailable, "not_configured", "the plugin has not received its configuration yet")
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead && !sameOrigin(r) {
		writeError(w, http.StatusForbidden, "cross_origin", "requests from other sites are refused")
		return
	}
	c, ok := s.caller(w, r)
	if !ok {
		return
	}
	switch {
	case rest == "" && r.Method == http.MethodGet && r.URL.Query().Has("account"):
		s.listAccountTokens(w, r, c, cfg, r.URL.Query().Get("account"))
	case rest == "" && r.Method == http.MethodGet:
		s.listTokens(w, r, c, cfg)
	case rest == "" && r.Method == http.MethodPost:
		s.createToken(w, r, c, cfg)
	case rest == "" && r.Method == http.MethodDelete:
		s.revokeUser(w, r, c)
	case strings.HasPrefix(rest, "/") && !strings.Contains(rest[1:], "/") && r.Method == http.MethodDelete:
		s.revokeToken(w, r, c, rest[1:])
	case rest == "/access" && r.Method == http.MethodGet:
		s.accessOptions(w, r, c)
	case rest == "/accounts" && r.Method == http.MethodGet:
		s.listAccounts(w, r, c)
	case rest == "/lookup" && r.Method == http.MethodPost:
		s.lookupToken(w, r, c)
	case strings.HasPrefix(rest, "/") && !strings.Contains(rest[1:], "/") && r.Method == http.MethodPatch:
		s.renameToken(w, r, c, rest[1:])
	case rest == "":
		w.Header().Set("Allow", "GET, POST, DELETE")
		writeError(w, http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed")
	case strings.HasPrefix(rest, "/") && !strings.Contains(rest[1:], "/"):
		w.Header().Set("Allow", "PATCH, DELETE")
		writeError(w, http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed")
	default:
		writeError(w, http.StatusNotFound, "not_found", "not found")
	}
}

// listTokens answers the caller's tokens; with ?all=true every user's, and
// with ?user=<ref> that user's, for those who may manage tokens, each with
// when its owner was last active. Listing one's own tokens also brings the
// owner's name and email up to date, and says by when the caller must be
// active again for their tokens to keep working.
func (s *server) listTokens(w http.ResponseWriter, r *http.Request, c caller, cfg *config) {
	manage, err := s.canManage(r, c)
	if err != nil {
		slog.WarnContext(r.Context(), "permission check failed", "err", err)
		manage = false
	}
	q := r.URL.Query()
	all, user := q.Get("all") == "true", q.Get("user")
	paged := all || user != ""
	var pg listPage
	if paged {
		var ok bool
		if pg, ok = readPage(w, q, s.now(), s.maxIdle()); !ok {
			return
		}
	}
	var recs []record
	switch {
	case (all || user != "" && user != c.id.Sub) && !manage:
		if err != nil {
			writeError(w, http.StatusServiceUnavailable, "permission_unavailable", "cannot check your permissions now; try again shortly")
			return
		}
		writeError(w, http.StatusForbidden, "forbidden", "you can only see your own tokens")
		return
	case all:
		recs = s.store.list(pg.match)
	case user != "":
		recs = s.store.list(func(r *record) bool { return r.Owner.Sub == user && pg.match(r) })
	default:
		if err := s.store.refresh(ownerOf(c.id)); err != nil {
			slog.ErrorContext(r.Context(), "cannot save tokens", "err", err)
		}
		recs = s.store.list(func(r *record) bool { return r.Owner.Sub == c.id.Sub })
	}
	var next string
	total := len(recs)
	if paged {
		recs, next = pg.cut(recs)
	}
	items := make([]item, len(recs))
	subs := []string{c.id.Sub}
	if paged {
		subs = nil // a page's owners, at most as many as core takes
	}
	for i, rec := range recs {
		items[i] = s.item(rec, paged)
		if !isAccount(rec.Owner.Sub) {
			subs = append(subs, rec.Owner.Sub) // an account is never active: its entity keeps it
		}
	}
	active, activityErr := s.activity(r, subs)
	if activityErr != nil {
		slog.WarnContext(r.Context(), "cannot ask kigumi when token owners were last active", "err", activityErr)
	}
	if paged && activityErr == nil {
		for i := range items {
			if !isAccount(items[i].Owner.Sub) {
				a := active[items[i].Owner.Sub]
				items[i].Owner.Active = &a
			}
		}
	}
	create, err := s.canCreate(r, c)
	if err != nil {
		slog.WarnContext(r.Context(), "permission check failed", "err", err)
		create = true // the page offers it; making one checks again
	}
	out := map[string]any{
		"items":  items,
		"manage": manage,
		"create": create,
		"limits": map[string]int{"maxLifetimeDays": cfg.MaxLifetimeDays, "defaultLifetimeDays": cfg.DefaultLifetimeDays, "maxPerUser": cfg.MaxPerUser},
	}
	if a, ok := active[c.id.Sub]; ok && a.Until != nil {
		out["activeUntil"] = a.Until
	}
	if next != "" {
		out["next"] = next
	}
	if paged {
		out["total"] = total
	}
	writeJSON(w, http.StatusOK, out)
}

func ownerOf(id identity.Identity) owner {
	return owner{Sub: id.Sub, Name: id.Name, Email: id.Email}
}

// readJSON decodes a JSON request body into v, or writes why it cannot.
func readJSON(w http.ResponseWriter, r *http.Request, v any) bool {
	if mt, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); mt != "application/json" {
		writeError(w, http.StatusUnsupportedMediaType, "unsupported_media_type", "send JSON")
		return false
	}
	dec := json.NewDecoder(io.LimitReader(r.Body, maxBodyBytes))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return false
	}
	return true
}

// cleanName answers a token's name without surrounding space, or writes
// why it is not one.
func cleanName(w http.ResponseWriter, name string) (string, bool) {
	name = strings.TrimSpace(name)
	if utf8.RuneCountInString(name) > maxNameLen || strings.ContainsFunc(name, unicode.IsControl) {
		writeError(w, http.StatusBadRequest, "bad_request", "a name has at most 64 characters, none of them control characters")
		return "", false
	}
	return name, true
}

// createToken makes a token for the caller, acting as the caller, or with
// account for a service account the caller may act for, acting as the
// account, and answers it: the only time it is shown.
func (s *server) createToken(w http.ResponseWriter, r *http.Request, c caller, cfg *config) {
	var in struct {
		Name          string   `json:"name"`
		ExpiresInDays *int     `json:"expiresInDays"`
		Scopes        []string `json:"scopes"`
		Permissions   []string `json:"permissions"`
		Account       string   `json:"account"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	// as is who the token acts as: the caller, or the account.
	as, tokOwner, what := c, ownerOf(c.id), "you have"
	if in.Account != "" {
		a, err := s.actFor(r, c, in.Account)
		if err != nil {
			writeAccountError(w, r, err)
			return
		}
		as, tokOwner, what = caller{identity.Identity{Sub: a.Sub, Groups: a.Groups}, a.raw}, owner{Sub: a.Sub, Name: a.Name}, "the account has"
	}
	can, deny := s.canCreate, "you don't have permission to make API tokens; ask an administrator"
	if in.Account != "" {
		can, deny = s.canCreateFor, "you don't have permission to make tokens for service accounts; ask an administrator"
	}
	switch ok, err := can(r, c); {
	case err != nil:
		slog.WarnContext(r.Context(), "permission check failed", "err", err)
		writeError(w, http.StatusServiceUnavailable, "permission_unavailable", "cannot check your permissions now; try again shortly")
		return
	case !ok:
		s.reportDenied(r, s.typeCreate(), "forbidden", nil)
		writeError(w, http.StatusForbidden, "forbidden", deny)
		return
	case !recent(w, c, "make an API token"):
		return
	}
	name, ok := cleanName(w, in.Name)
	if !ok {
		return
	}
	days := cfg.DefaultLifetimeDays
	if in.ExpiresInDays != nil {
		days = *in.ExpiresInDays
	}
	if days < 1 || days > cfg.MaxLifetimeDays {
		writeError(w, http.StatusBadRequest, "bad_request", "a token lasts 1 to "+strconv.Itoa(cfg.MaxLifetimeDays)+" days")
		return
	}
	scopes, perms, ok := s.checkAccess(w, r, as, in.Scopes, in.Permissions)
	if !ok {
		return
	}
	rec := &record{Name: name, Scopes: scopes, Permissions: perms, Owner: tokOwner, CreatedBy: ownerOf(c.id)}
	tok, err := s.mint(r, cfg, rec, time.Duration(days)*day, nil)
	switch {
	case errors.Is(err, errTooMany):
		writeError(w, http.StatusConflict, "too_many_tokens", what+" "+strconv.Itoa(cfg.MaxPerUser)+" tokens already; revoke one first")
		return
	case err != nil:
		slog.ErrorContext(r.Context(), "cannot make a token", "err", err)
		writeError(w, http.StatusInternalServerError, "internal", "cannot save the token")
		return
	}
	made := audit.Event{Type: s.typeCreate(), Outcome: audit.Success, Resource: tokenResource(rec.ID), Data: map[string]any{
		"owner": rec.Owner.Sub, "scopes": orEmpty(rec.Scopes), "permissions": orEmpty(rec.Permissions), "expiresInDays": days}}
	if !s.recordIssued(w, r, rec, made) {
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"token": tok, "item": s.item(*rec, false)})
}

// mint makes the token rec describes, lasting lasts, and answers it: the
// token is kept only as its hash, and rec gets its id, hint and dates. The
// owner's tokens in force that replace selects (nil for none) end as
// replaced in the same write, and do not count against maxPerUser (an
// exchanged token, against federation.maxInForce). Tokens made on the
// pages, by signing a command-line tool in and by exchange all come here,
// so all are logged and told alike; audit adds to the log line.
func (s *server) mint(r *http.Request, cfg *config, rec *record, lasts time.Duration, replace func(*record) bool, logAttrs ...any) (string, error) {
	ctx := r.Context()
	tok, err := newToken()
	if err != nil {
		return "", err
	}
	if rec.ID, err = newID(); err != nil {
		return "", err
	}
	now := s.now().UTC().Truncate(time.Second)
	rec.Hint, rec.Created, rec.Expires = tok[:hintLen], now, now.Add(lasts)
	max := cfg.MaxPerUser
	if rec.Federated != nil {
		max = cfg.Federation.MaxInForce
	}
	replaced, err := s.store.create(rec, tok, max, replace)
	if err != nil {
		return "", err
	}
	for _, old := range replaced {
		slog.InfoContext(ctx, "API token ended", "audit", true, "token", old.ID, "name", old.Name, "owner", old.Owner.Sub, "by", rec.Owner.Sub, "reason", endReplaced, "replacedBy", rec.ID)
	}
	s.reportEnded(r, replaced, endReplaced, rec.ID)
	attrs := append([]any{"audit", true, "token", rec.ID, "name", rec.Name, "scopes", rec.Scopes, "permissions", rec.Permissions, "owner", rec.Owner.Sub, "by", rec.CreatedBy.Sub, "expires", rec.Expires}, logAttrs...)
	slog.InfoContext(ctx, "API token created", attrs...)
	s.notifyCreated(cfg, *rec)
	return tok, nil
}

// revokeToken ends a token of the caller's, of a service account their
// group owns, or anyone's for those who may manage tokens, with
// ?reason=leaked when it leaked, so the history and the audit log tell an
// incident from routine clean-up. Someone else's token is not found for
// other users.
func (s *server) revokeToken(w http.ResponseWriter, r *http.Request, c caller, id string) {
	reason := endRevoked
	switch r.URL.Query().Get("reason") {
	case "":
	case "leaked":
		reason = endLeaked
	default:
		writeError(w, http.StatusBadRequest, "bad_request", "reason is leaked, or absent for a plain revoke")
		return
	}
	rec, ok := s.store.get(id)
	if ok {
		may, err := s.mayHandle(r, c, rec.Owner.Sub)
		if err != nil {
			writeError(w, http.StatusServiceUnavailable, "permission_unavailable", "cannot check your permissions now; try again shortly")
			return
		}
		ok = may
	}
	if !ok {
		writeError(w, http.StatusNotFound, "not_found", "no such token")
		return
	}
	gone, err := s.store.endTokens(func(r *record) bool { return r.ID == id }, reason, c.id.Sub)
	if err != nil {
		slog.ErrorContext(r.Context(), "cannot save tokens", "err", err)
		writeError(w, http.StatusInternalServerError, "internal", "cannot revoke the token")
		return
	}
	if len(gone) == 0 {
		writeError(w, http.StatusConflict, "token_ended", "the token has ended already")
		return
	}
	slog.InfoContext(r.Context(), "API token revoked", "audit", true, "token", id, "name", rec.Name, "owner", rec.Owner.Sub, "by", c.id.Sub, "reason", reason)
	s.reportEnded(r, gone, reason, "")
	s.notifyEnded(s.config(), gone, reason, c.id.Sub, c.id.Name)
	w.WriteHeader(http.StatusNoContent)
}

// renameToken changes the name of one of the caller's tokens, or of a
// service account's their group owns. Other users' tokens, administrators'
// included, are not found.
func (s *server) renameToken(w http.ResponseWriter, r *http.Request, c caller, id string) {
	var in struct {
		Name *string `json:"name"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	if in.Name == nil {
		writeError(w, http.StatusBadRequest, "bad_request", "send the new name, or \"\" for none")
		return
	}
	name, ok := cleanName(w, *in.Name)
	if !ok {
		return
	}
	sub := c.id.Sub
	if rec, ok := s.store.get(id); ok && isAccount(rec.Owner.Sub) {
		member, err := s.member(r, c, rec.Owner.Sub)
		if err != nil {
			writeError(w, http.StatusServiceUnavailable, "permission_unavailable", "cannot check your permissions now; try again shortly")
			return
		}
		if member {
			sub = rec.Owner.Sub
		}
	}
	old, rec, err := s.store.rename(id, sub, name)
	switch {
	case errors.Is(err, errNotFound):
		writeError(w, http.StatusNotFound, "not_found", "no such token")
		return
	case errors.Is(err, errEnded):
		writeError(w, http.StatusConflict, "token_ended", "the token has ended; it cannot be renamed")
		return
	case err != nil:
		slog.ErrorContext(r.Context(), "cannot save tokens", "err", err)
		writeError(w, http.StatusInternalServerError, "internal", "cannot rename the token")
		return
	}
	if old != name {
		slog.InfoContext(r.Context(), "API token renamed", "audit", true, "token", id, "from", old, "to", name, "owner", rec.Owner.Sub, "by", c.id.Sub)
		res := tokenResource(id)
		res.Owner = rec.Owner.Sub
		s.report(r, audit.Event{Type: s.typeRename(), Outcome: audit.Success, Resource: res, Data: map[string]any{"owner": rec.Owner.Sub},
			Changes: []audit.Change{{Field: "name", From: old, To: name}}})
	}
	writeJSON(w, http.StatusOK, s.item(rec, false))
}

// revokeUser ends every token in force of ?user=<ref>: the caller's own, a
// service account's their group owns, or anyone's for those who may manage
// tokens, as when someone leaves.
func (s *server) revokeUser(w http.ResponseWriter, r *http.Request, c caller) {
	user := r.URL.Query().Get("user")
	if user == "" {
		writeError(w, http.StatusBadRequest, "bad_request", "name the user: ?user=<ref>")
		return
	}
	origin, ok := readOrigin(w, r.URL.Query())
	if !ok {
		return
	}
	switch may, err := s.mayHandle(r, c, user); {
	case err != nil:
		writeError(w, http.StatusServiceUnavailable, "permission_unavailable", "cannot check your permissions now; try again shortly")
		return
	case !may:
		s.reportDenied(r, s.typeEnd(), "forbidden", &audit.Resource{Type: "user", ID: user})
		writeError(w, http.StatusForbidden, "forbidden", "you may revoke only your own tokens and your groups' service accounts'")
		return
	}
	gone, err := s.store.endTokens(func(r *record) bool { return r.Owner.Sub == user && origin.match(r) }, endRevoked, c.id.Sub)
	if err != nil {
		slog.ErrorContext(r.Context(), "cannot save tokens", "err", err)
		writeError(w, http.StatusInternalServerError, "internal", "cannot revoke the tokens")
		return
	}
	for _, rec := range gone {
		slog.InfoContext(r.Context(), "API token revoked", "audit", true, "token", rec.ID, "name", rec.Name, "owner", rec.Owner.Sub, "by", c.id.Sub, "exchanged", rec.Federated != nil)
	}
	s.reportEnded(r, gone, endRevoked, "")
	s.notifyEnded(s.config(), gone, endRevoked, c.id.Sub, c.id.Name)
	writeJSON(w, http.StatusOK, map[string]int{"revoked": len(gone)})
}

// lookupToken answers the token sent in the body: the caller's own, a
// service account's their group owns, or anyone's for those who may manage
// tokens, as when one is found leaked.
// Someone else's token is not found for other users. The token comes in
// the body so it stays out of URLs and their logs.
func (s *server) lookupToken(w http.ResponseWriter, r *http.Request, c caller) {
	var in struct {
		Token string `json:"token"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	tok := strings.TrimSpace(in.Token)
	if !wellFormed(tok) {
		writeError(w, http.StatusBadRequest, "bad_request", "that is not an API token: they start with "+tokenPrefix+" and end in a checksum")
		return
	}
	notFound := func() {
		writeError(w, http.StatusNotFound, "not_found", "no such token: it ended more than "+strconv.Itoa(s.config().HistoryDays)+" days ago, or was not made here")
	}
	rec, ok := s.store.find(tok)
	if !ok {
		notFound()
		return
	}
	member, err := s.member(r, c, rec.Owner.Sub)
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "permission_unavailable", "cannot check your permissions now; try again shortly")
		return
	}
	if rec.Owner.Sub != c.id.Sub && !member {
		manage, err := s.canManage(r, c)
		if err != nil {
			writeError(w, http.StatusServiceUnavailable, "permission_unavailable", "cannot check your permissions now; try again shortly")
			return
		}
		if !manage {
			notFound()
			return
		}
		if !recent(w, c, "look up another user's API token") {
			return
		}
	}
	slog.InfoContext(r.Context(), "API token looked up", "audit", true, "token", rec.ID, "owner", rec.Owner.Sub, "by", c.id.Sub)
	s.report(r, audit.Event{Type: s.typeLookup(), Outcome: audit.Success, Resource: tokenResource(rec.ID), Data: map[string]any{"owner": rec.Owner.Sub}})
	writeJSON(w, http.StatusOK, s.item(rec, true))
}

// maxLeaked is how many tokens one leak report may name.
const maxLeaked = 100

// revokeLeaked answers POST /api<mount>/revoke: it ends each token in the
// body, for anyone who holds them, signed in or not, such as a secret
// scanner that found them in a repository. Holding a token is proof enough
// to end it, and the call ends nothing else, so it needs no sign-in and no
// same-origin check. It answers how many it ended, and how many of the
// others had ended already, so a scanner knows they are dealt with.
func (s *server) revokeLeaked(w http.ResponseWriter, r *http.Request) {
	if s.config() == nil {
		writeError(w, http.StatusServiceUnavailable, "not_configured", "the plugin has not received its configuration yet")
		return
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		writeError(w, http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed")
		return
	}
	var in struct {
		Tokens []string `json:"tokens"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	if len(in.Tokens) == 0 || len(in.Tokens) > maxLeaked {
		writeError(w, http.StatusBadRequest, "bad_request", "send 1 to "+strconv.Itoa(maxLeaked)+" tokens")
		return
	}
	ids := map[string]bool{}
	for _, t := range in.Tokens {
		if tok := strings.TrimSpace(t); wellFormed(tok) {
			if rec, ok := s.store.find(tok); ok {
				ids[rec.ID] = true
			}
		}
	}
	gone, err := s.store.endTokens(func(r *record) bool { return ids[r.ID] }, endLeaked, "")
	if err != nil {
		slog.ErrorContext(r.Context(), "cannot save tokens", "err", err)
		writeError(w, http.StatusInternalServerError, "internal", "cannot revoke the tokens now; try again")
		return
	}
	for _, rec := range gone {
		slog.InfoContext(r.Context(), "API token revoked", "audit", true, "token", rec.ID, "name", rec.Name, "owner", rec.Owner.Sub, "by", "token holder", "reason", "reported leaked")
	}
	s.reportEnded(r, gone, endLeaked, "")
	s.notifyEnded(s.config(), gone, endLeaked, "", "")
	writeJSON(w, http.StatusOK, map[string]int{"revoked": len(gone), "alreadyEnded": len(ids) - len(gone)})
}
