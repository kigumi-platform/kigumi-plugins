package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/authz"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/identity"
)

// A token may be narrowed to scopes, the plugins it may read or write, and
// permissions, the only permissions any check may allow it. kigumi enforces
// both on every request the token makes, on top of its owner's own
// permissions: a token never does more than its owner may.

const (
	maxScopes = 50 // as many as kigumi takes of each

	// pluginAccess is kigumi's own permission to open a plugin, which scopes
	// govern for tokens.
	pluginAccess = "plugin.access"
	// scopeCore names kigumi's own API, such as the sessions API, in scopes.
	scopeCore = "core"
)

var scopeRE = regexp.MustCompile(`^(\*|[a-z][a-z0-9-]{0,62}):(read|write)$`)

// grantable is a permission a token may be limited to.
type grantable struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Plugin      string `json:"plugin"`
	// Some is true when the owner holds it for some resources only, or for
	// none yet: the token then may only ever do it where the owner may.
	Some bool `json:"some,omitempty"`
}

// errCoreUnavailable is core not answering a list the plugin needs.
var errCoreUnavailable = errors.New("core unavailable")

// statusError is core answering a list with an error status.
type statusError struct {
	path string
	code int
}

func (e *statusError) Error() string {
	return fmt.Sprintf("%s: %s: status %d", errCoreUnavailable, e.path, e.code)
}
func (e *statusError) Unwrap() error { return errCoreUnavailable }

// coreGet fetches a list core serves to plugins into v.
func (s *server) coreGet(r *http.Request, path string, v any) error {
	req, err := http.NewRequestWithContext(r.Context(), http.MethodGet, s.core+path, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+s.authz.Token)
	resp, err := s.client.Do(req)
	if err != nil {
		return fmt.Errorf("%w: %v", errCoreUnavailable, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return &statusError{path, resp.StatusCode}
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(v); err != nil {
		return fmt.Errorf("%w: %s: %v", errCoreUnavailable, path, err)
	}
	return nil
}

// plugins answers the names a scope may name: every plugin, core and *.
func (s *server) plugins(r *http.Request) (map[string]bool, error) {
	var list []struct {
		Name string `json:"name"`
	}
	if err := s.coreGet(r, "/_kigumi/plugins", &list); err != nil {
		return nil, err
	}
	names := map[string]bool{"*": true, scopeCore: true}
	for _, p := range list {
		names[p.Name] = true
	}
	return names, nil
}

// grantables answers the permissions c may limit a token to: those other
// plugins declare that c holds, or that apply to resources (c may hold them
// for some). enforced is false without a permission.v1 provider, when
// nothing is checked and there is nothing to limit.
func (s *server) grantables(r *http.Request, c caller) (list []grantable, enforced bool, err error) {
	var declared struct {
		Items []struct {
			Name        string `json:"name"`
			Description string `json:"description"`
			Resource    string `json:"resource"`
			Plugin      string `json:"plugin"`
		} `json:"items"`
	}
	if err := s.coreGet(r, "/_kigumi/permissions", &declared); err != nil {
		return nil, false, err
	}
	var checks []authz.Check
	for _, p := range declared.Items {
		checks = append(checks, authz.Check{Permission: p.Name})
	}
	allow, enforced, err := s.authz.Authorize(r.Context(), c.raw, checks)
	if err != nil || !enforced {
		return nil, enforced, err
	}
	list = []grantable{}
	for i, p := range declared.Items {
		// plugin.access is for scopes, and a token cannot use this
		// plugin's permissions: it cannot manage tokens.
		if p.Name == pluginAccess || p.Plugin == s.name || (!allow[i] && p.Resource == "") {
			continue
		}
		if n := len(list); n > 0 && list[n-1].Name == p.Name {
			continue // declared by more than one plugin
		}
		list = append(list, grantable{Name: p.Name, Description: p.Description, Plugin: p.Plugin, Some: !allow[i]})
	}
	return list, true, nil
}

// accessOptions answers what c may limit a new token to, or with
// ?account= a token of that service account, which c may act for.
func (s *server) accessOptions(w http.ResponseWriter, r *http.Request, c caller) {
	if sub := r.URL.Query().Get("account"); sub != "" {
		a, err := s.actFor(r, c, sub)
		if err != nil {
			writeAccountError(w, r, err)
			return
		}
		c = caller{identity.Identity{Sub: a.Sub, Groups: a.Groups}, a.raw}
	}
	perms, enforced, err := s.grantables(r, c)
	if err != nil {
		writeCheckError(w, r, err)
		return
	}
	if !enforced {
		perms = nil
	}
	writeJSON(w, http.StatusOK, map[string]any{"permissions": perms, "maxScopes": maxScopes})
}

// writeCheckError answers a list or permission check that failed.
func writeCheckError(w http.ResponseWriter, r *http.Request, err error) {
	slog.WarnContext(r.Context(), "cannot list what a token may be limited to", "err", err)
	writeError(w, http.StatusServiceUnavailable, "permission_unavailable", "cannot check your permissions now; try again shortly")
}

// checkAccess cleans the scopes and permissions asked for a new token,
// sorted without repeats, or writes why they cannot be had.
func (s *server) checkAccess(w http.ResponseWriter, r *http.Request, c caller, scopes, perms []string) ([]string, []string, bool) {
	scopes, perms = tidy(scopes), tidy(perms)
	if len(scopes) > maxScopes || len(perms) > maxScopes {
		writeError(w, http.StatusBadRequest, "bad_request", "a token takes at most "+strconv.Itoa(maxScopes)+" scopes and "+strconv.Itoa(maxScopes)+" permissions")
		return nil, nil, false
	}
	if len(scopes) > 0 {
		for _, sc := range scopes {
			if !scopeRE.MatchString(sc) {
				writeError(w, http.StatusBadRequest, "bad_request", "scope "+strconv.Quote(sc)+" must be a plugin name, then :read or :write")
				return nil, nil, false
			}
		}
		names, err := s.plugins(r)
		if err != nil {
			writeCheckError(w, r, err)
			return nil, nil, false
		}
		for _, sc := range scopes {
			if p, _, _ := strings.Cut(sc, ":"); !names[p] {
				writeError(w, http.StatusBadRequest, "bad_request", "scope "+strconv.Quote(sc)+" names no plugin")
				return nil, nil, false
			}
		}
	}
	if len(perms) > 0 {
		list, enforced, err := s.grantables(r, c)
		if err != nil {
			writeCheckError(w, r, err)
			return nil, nil, false
		}
		if !enforced {
			writeError(w, http.StatusBadRequest, "bad_request", "permissions are not checked on this site, so a token cannot be limited to some")
			return nil, nil, false
		}
		for _, p := range perms {
			if !slices.ContainsFunc(list, func(g grantable) bool { return g.Name == p }) {
				writeError(w, http.StatusBadRequest, "bad_request", "you cannot limit a token to "+strconv.Quote(p)+": no plugin checks it, or you do not hold it")
				return nil, nil, false
			}
		}
	}
	return scopes, perms, true
}

// tidy sorts a list and drops repeats; empty stays nil.
func tidy(l []string) []string {
	if len(l) == 0 {
		return nil
	}
	l = slices.Clone(l)
	slices.Sort(l)
	return slices.Compact(l)
}

// ownerActivity is when kigumi last knew a token's owner active, signed in
// or confirmed by their sign-in plugin, and when their tokens stop unless
// they are active again. A zero LastActive is an owner kigumi does not know
// active: their tokens do not work until they sign in.
type ownerActivity struct {
	LastActive *time.Time `json:"lastActive"`
	Until      *time.Time `json:"until,omitempty"`
}

// activity asks core when each of subs was last active.
func (s *server) activity(r *http.Request, subs []string) (map[string]ownerActivity, error) {
	q := url.Values{}
	for _, sub := range tidy(subs) {
		q.Add("user", sub)
	}
	var out struct {
		Items []struct {
			User       string     `json:"user"`
			LastActive time.Time  `json:"lastActive"`
			Until      *time.Time `json:"until"`
		} `json:"items"`
	}
	if err := s.coreGet(r, "/_kigumi/users/activity?"+q.Encode(), &out); err != nil {
		return nil, err
	}
	m := map[string]ownerActivity{}
	for _, it := range out.Items {
		at := it.LastActive
		m[it.User] = ownerActivity{LastActive: &at, Until: it.Until}
	}
	return m, nil
}
