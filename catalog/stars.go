package main

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/store"
)

// Each person's starred entities are in the plugin's store, by user ref. A
// star outlives the entity and the user's access to it: what is shown is
// only what they may read now (see visibleStars), so a star comes back with
// the access, and a gone entity looks as an unreadable one does.

//go:embed migrations/*.sql
var migrationFiles embed.FS

var migrations = store.MustLoad(migrationFiles, "migrations")

const (
	// maxStars is the most entities one person stars, counting those they
	// cannot read now.
	maxStars = 200
	// starredFirst is how many starred entities a search without text lists
	// first.
	starredFirst = 10
)

// errTooManyStars is a star past maxStars.
var errTooManyStars = fmt.Errorf("at most %d starred entities, counting any you cannot see now: unstar one first", maxStars)

// starStore keeps the stars; nil keeps none.
type starStore struct{ db *store.DB }

// list answers user's stars, newest first; none on a nil store.
func (st *starStore) list(ctx context.Context, user string) ([]string, error) {
	if st == nil || user == "" {
		return nil, nil
	}
	var refs []string
	err := st.db.Each(ctx, `SELECT entity FROM stars WHERE person = ? ORDER BY starred DESC, entity`, []any{user}, func(scan func(...any) error) error {
		var ref string
		err := scan(&ref)
		refs = append(refs, ref)
		return err
	})
	return refs, err
}

// shown is list for a page or an order that goes on without the stars
// while they cannot be read; ok says whether they could.
func (st *starStore) shown(ctx context.Context, user string) (refs []string, ok bool) {
	refs, err := st.list(ctx, user)
	if err != nil && !errors.Is(err, store.ErrUnavailable) {
		slog.ErrorContext(ctx, "cannot read the stars", "err", err)
	}
	return refs, err == nil
}

// add stars ref for user, first; one starred already moves nowhere.
func (st *starStore) add(ctx context.Context, user, ref string) error {
	return st.db.Tx(ctx, func(tx *store.Tx) error {
		var n, had int
		if err := tx.Row(`SELECT COUNT(*), COALESCE(SUM(CASE WHEN entity = ? THEN 1 ELSE 0 END), 0) FROM stars WHERE person = ?`, []any{ref, user}, &n, &had); err != nil {
			return err
		}
		if had == 0 && n >= maxStars {
			return errTooManyStars
		}
		_, err := tx.Exec(`INSERT INTO stars (person, entity, starred) VALUES (?, ?, ?) ON CONFLICT (person, entity) DO NOTHING`, user, ref, store.Nanos(time.Now()))
		return err
	})
}

// remove unstars ref for user, whether or not it was starred.
func (st *starStore) remove(ctx context.Context, user, ref string) error {
	_, err := st.db.Exec(ctx, `DELETE FROM stars WHERE person = ? AND entity = ?`, user, ref)
	return err
}

// starsFailed answers a call whose stars could not be read or saved.
func starsFailed(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, store.ErrUnavailable) {
		writeError(w, http.StatusServiceUnavailable, "store_unavailable", "your stars can't be reached right now; try again shortly")
		return
	}
	slog.ErrorContext(r.Context(), "cannot read or save the stars", "err", err)
	writeError(w, http.StatusInternalServerError, "internal", "your stars can't be read or saved right now")
}

// ---- the API ----

// The plugin's own API, under /api<mount>, which its pages call: the
// caller's stars (openapi.yml).

//go:embed openapi.yml
var openapiDoc []byte

// starSummary is a starred entity as the stars API lists it.
type starSummary struct {
	Ref         string `json:"ref"`
	Kind        string `json:"kind"`
	Title       string `json:"title,omitempty"`
	Description string `json:"description,omitempty"`
	Href        string `json:"href"`
}

// serveAPI answers /api<mount>/stars, a star and the API document.
func (s *server) serveAPI(w http.ResponseWriter, r *http.Request) {
	prefix := mountPrefix(r)
	rest, ok := strings.CutPrefix(r.URL.Path, "/api"+prefix)
	segs := strings.Split(strings.TrimPrefix(rest, "/stars/"), "/")
	one := strings.HasPrefix(rest, "/stars/") && len(segs) == 3 && !slices.Contains(segs, "")
	allow := ""
	switch {
	case !ok:
	case rest == "/openapi.yml", rest == "/stars":
		allow = "GET, HEAD"
	case one:
		allow = "PUT, DELETE"
	}
	method := r.Method
	if method == http.MethodHead {
		method = http.MethodGet
	}
	switch {
	case allow == "":
		writeError(w, http.StatusNotFound, "not_found", "no such endpoint")
		return
	case !strings.Contains(allow, method):
		w.Header().Set("Allow", allow)
		writeError(w, http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed")
		return
	case rest == "/openapi.yml":
		w.Header().Set("Content-Type", "application/yaml")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Write(openapiDoc)
		return
	case method != http.MethodGet && !sameOrigin(r):
		writeError(w, http.StatusForbidden, "forbidden", "changes must come from this site's own pages")
		return
	}
	x := s.ready(w)
	if x == nil {
		return
	}
	token := callerIdentity(r)
	user, err := s.starrer(r.Context(), token)
	switch {
	case errors.Is(err, errIdentityDown):
		writeError(w, http.StatusServiceUnavailable, "identity_unavailable", "cannot check who you are right now")
		return
	case err != nil:
		writeError(w, http.StatusUnauthorized, "invalid_identity", "the identity is not valid")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	switch {
	case method == http.MethodGet:
		s.listStars(w, r, x, token, user, prefix)
	case user == "":
		writeError(w, http.StatusForbidden, "forbidden", "only signed-in people star entities")
	case s.stars == nil:
		writeError(w, http.StatusServiceUnavailable, "stars_unavailable", "this catalog keeps no stars: it has no data directory")
	case method == http.MethodPut:
		s.putStar(w, r, x, token, user, x.refOf(segs[0], segs[1], segs[2]))
	default:
		if err := s.stars.remove(r.Context(), user, x.refOf(segs[0], segs[1], segs[2])); err != nil {
			starsFailed(w, r, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

// starsError is visibleStars failing to read the stars, not permissions.
type starsError struct{ error }

func (e *starsError) Unwrap() error { return e.error }

// visibleStars is the entities of user's stars that the user whose identity
// is token may read now, newest star first, with what they may read.
func (s *server) visibleStars(ctx context.Context, token string, x *index, user string) ([]*Entity, *readSet, error) {
	refs, err := s.stars.list(ctx, user)
	if err != nil {
		return nil, nil, &starsError{err}
	}
	var es []*Entity
	for _, ref := range refs {
		if e := x.get(ref); e != nil {
			es = append(es, e)
		}
	}
	if len(es) == 0 {
		return nil, &readSet{}, nil
	}
	rs, err := s.readable(ctx, token, x, es, "")
	if err != nil {
		return nil, nil, err
	}
	return rs.filter(es), rs, nil
}

// listStars answers the caller's stars they may read now.
func (s *server) listStars(w http.ResponseWriter, r *http.Request, x *index, token, user, prefix string) {
	items := []starSummary{}
	es, _, err := s.visibleStars(r.Context(), token, x, user)
	if se := (*starsError)(nil); errors.As(err, &se) {
		starsFailed(w, r, err)
		return
	}
	if err != nil {
		permissionUnavailable(w)
		return
	}
	for _, e := range es {
		items = append(items, starSummary{Ref: e.Ref(), Kind: e.Kind, Title: e.Metadata.Title, Description: e.Metadata.Description, Href: entityHref(prefix, e)})
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

// putStar stars ref for user, who must be able to read it: else it is not
// found, as one that is not there.
func (s *server) putStar(w http.ResponseWriter, r *http.Request, x *index, token, user, ref string) {
	e := x.get(ref)
	// A missing ref is still put to the provider, so that an outage looks
	// the same whether or not the entity exists.
	var asked []*Entity
	probe := ref
	if e != nil {
		asked, probe = []*Entity{e}, ""
	}
	rs, err := s.readable(r.Context(), token, x, asked, probe)
	if err != nil {
		permissionUnavailable(w)
		return
	}
	if e != nil && !rs.can(e) {
		e = nil // same answer as a missing entity
	}
	switch {
	case e == nil && !x.complete:
		w.Header().Set("Retry-After", retryAfterIncomplete)
		writeError(w, http.StatusServiceUnavailable, "not_complete", "no entity "+ref+" yet: the catalog has not read every source")
		return
	case e == nil:
		writeError(w, http.StatusNotFound, "entity_not_found", "no entity "+ref)
		return
	}
	switch err := s.stars.add(r.Context(), user, e.key()); {
	case errors.Is(err, errTooManyStars):
		writeError(w, http.StatusConflict, "too_many_stars", err.Error())
		return
	case err != nil:
		starsFailed(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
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
