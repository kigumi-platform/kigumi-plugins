package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/authz"
	records "kigumi.sadman.xyz/kigumi-plugins/sdk/go/store"
)

// A kigumi user name belongs to the provider account (its sub) it first
// signed in with. Another account that comes with the same name is refused,
// never merged into that user: with several usernameDomains, carol@a.example
// and carol@b.example are both carol; a provider may give a departed
// person's name to a new hire, or let a user rename their account. Merging
// would hand the other account the user's groups, sessions and API tokens.
// An administrator releases the name when the new account should have it.

type subjectStore struct {
	db  *records.DB
	now func() time.Time
}

// bind answers whether user may sign in as provider account sub, binding the
// name to it when it is new. Of two accounts that come at once one gets it.
func (st *subjectStore) bind(ctx context.Context, user, sub string) (bool, error) {
	if records.Text(sub) != sub {
		return false, nil // kept, it could be another account's
	}
	if _, err := st.db.Exec(ctx, `INSERT INTO subjects (person, subject, since) VALUES (?, ?, ?) ON CONFLICT (person) DO NOTHING`, user, sub, records.Nanos(st.now())); err != nil {
		return false, err
	}
	var has string
	err := st.db.Row(ctx, `SELECT subject FROM subjects WHERE person = ?`, []any{user}, &has)
	if errors.Is(err, records.ErrNoRows) {
		return false, nil // released this moment
	}
	return err == nil && has == sub, err
}

// release forgets which account user belongs to, and its refresh token, so
// the next account that signs in with the name takes it. It answers whether
// there was one.
func (st *subjectStore) release(ctx context.Context, user string) (had bool, err error) {
	err = st.db.Tx(ctx, func(tx *records.Tx) error {
		n, err := tx.Exec(`DELETE FROM subjects WHERE person = ?`, user)
		if had = n > 0; err != nil || !had {
			return err
		}
		_, err = tx.Exec(`DELETE FROM grants WHERE person = ?`, user)
		return err
	})
	return had && err == nil, err
}

// managePermission lets a user release user names.
func (s *server) managePermission() string { return s.name + ".usernames.manage" }

// permissions answers the client for permission checks at core.
func (s *server) permissions() *authz.Client {
	s.permsOnce.Do(func() { s.perms = &authz.Client{Core: s.core, Token: s.coreToken, HTTP: s.coreClient} })
	return s.perms
}

// handleRelease serves DELETE /api<mount>/subjects/<user>: it releases the
// user name for another provider account, and forgets the refresh token of
// the account that had it. The caller needs the plugin's .manage
// permission; without a permission plugin nobody may. In a browser session
// they must have signed in recently: a released name goes to whoever signs
// in with it next, which is what a stolen session would be used for. An API
// token was made with a recent sign-in, so it needs no other.
func (s *server) handleRelease(w http.ResponseWriter, r *http.Request, user string) {
	if r.Method != http.MethodDelete {
		w.Header().Set("Allow", http.MethodDelete)
		writeAPIError(w, http.StatusMethodNotAllowed, "method_not_allowed", "use DELETE")
		return
	}
	raw := r.Header.Get("X-Kigumi-Identity")
	if raw == "" {
		writeAPIError(w, http.StatusUnauthorized, "unauthenticated", "sign in to release user names")
		return
	}
	allow, enforced, err := s.permissions().Authorize(r.Context(), raw, []authz.Check{{Permission: s.managePermission()}})
	switch {
	case err != nil:
		slog.WarnContext(r.Context(), "cannot check who may release user names", "err", err)
		writeAPIError(w, http.StatusServiceUnavailable, "permission_unavailable", "cannot check your permissions now; try again shortly")
		return
	case !enforced:
		writeAPIError(w, http.StatusForbidden, "forbidden", "releasing user names needs a permission plugin, so an administrator can be given "+s.managePermission())
		return
	case !allow[0]:
		writeAPIError(w, http.StatusForbidden, "forbidden", "you need "+s.managePermission()+" to release user names")
		return
	}
	who := claimsOf(raw)
	if who.AuthTime != 0 && !who.RecentSignIn {
		writeAPIError(w, http.StatusForbidden, "recent_sign_in_required", "sign in again to release a user name: it needs a recent sign-in")
		return
	}
	if !usernameRE.MatchString(user) {
		writeAPIError(w, http.StatusBadRequest, "bad_request", "not a user name")
		return
	}
	released, err := s.subjects.release(r.Context(), user)
	if err != nil {
		writeStoreError(w, r, err)
		return
	}
	if !released {
		writeAPIError(w, http.StatusNotFound, "not_found", "no account has signed in with this user name")
		return
	}
	slog.InfoContext(r.Context(), "user name released for another account at the provider", "user", user, "by", who.Sub)
	w.WriteHeader(http.StatusNoContent)
}

// callerClaims are the claims of an X-Kigumi-Identity token the plugin reads.
type callerClaims struct {
	Sub string `json:"sub"`
	// AuthTime is when the user last proved who they are: core sets it for
	// every browser session, and for nothing else.
	AuthTime     int64 `json:"auth_time"`
	RecentSignIn bool  `json:"recentSignIn"`
}

// claimsOf reads an X-Kigumi-Identity token without checking the signature:
// call it only once core has, by allowing the call.
func claimsOf(token string) callerClaims {
	var c callerClaims
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return c
	}
	b, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return c
	}
	_ = json.Unmarshal(b, &c)
	return c
}

// writeAPIError answers an API error as kigumi does.
func writeAPIError(w http.ResponseWriter, code int, errCode, msg string) {
	writeJSON(w, code, map[string]any{"error": map[string]string{"code": errCode, "message": msg}})
}
