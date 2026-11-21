package main

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
)

// Each person's starred entities are in <data dir>/stars.json (mode 0600),
// rewritten on every change, by user ref. One replica keeps them; several
// need a shared store. A star outlives the entity and the user's access to
// it: what is shown is only what they may read now (see visibleStars), so a
// star comes back with the access, and a gone entity looks as an unreadable
// one does.

const (
	starsFileName = "stars.json"
	// maxStars is the most entities one person stars, counting those they
	// cannot read now.
	maxStars = 200
	// starredFirst is how many starred entities a search without text lists
	// first.
	starredFirst = 10
)

// errTooManyStars is a star past maxStars.
var errTooManyStars = fmt.Errorf("at most %d starred entities, counting any you cannot see now: unstar one first", maxStars)

type starStore struct {
	path string

	mu  sync.Mutex
	all map[string][]string // user ref -> entity refs (lowercase), newest first
}

// openStars loads dir's file. One that cannot be parsed is set aside, not
// fatal: everyone starts with none.
func openStars(dir string) (*starStore, error) {
	st := &starStore{path: filepath.Join(dir, starsFileName), all: map[string][]string{}}
	b, err := os.ReadFile(st.path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		return nil, err
	case json.Unmarshal(b, &st.all) != nil:
		bad := st.path + ".corrupt"
		if err := os.Rename(st.path, bad); err != nil {
			return nil, err
		}
		st.all = map[string][]string{}
		slog.Warn("the starred entities were corrupt; starting with none", "moved to", bad)
	}
	return st, nil
}

// list answers user's stars, newest first; none on a nil store.
func (st *starStore) list(user string) []string {
	if st == nil {
		return nil
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	return slices.Clone(st.all[user])
}

// add stars ref for user, first; one starred already moves nowhere.
func (st *starStore) add(user, ref string) error {
	st.mu.Lock()
	defer st.mu.Unlock()
	old := st.all[user]
	if slices.Contains(old, ref) {
		return nil
	}
	if len(old) >= maxStars {
		return errTooManyStars
	}
	return st.replace(user, old, append([]string{ref}, old...))
}

// remove unstars ref for user, whether or not it was starred.
func (st *starStore) remove(user, ref string) error {
	st.mu.Lock()
	defer st.mu.Unlock()
	old := st.all[user]
	if !slices.Contains(old, ref) {
		return nil
	}
	return st.replace(user, old, slices.DeleteFunc(slices.Clone(old), func(r string) bool { return r == ref }))
}

// replace sets user's stars from old to next and saves, putting old back
// when that fails. st.mu is held.
func (st *starStore) replace(user string, old, next []string) error {
	if len(next) == 0 {
		delete(st.all, user)
	} else {
		st.all[user] = next
	}
	if err := st.save(); err != nil {
		if old == nil {
			delete(st.all, user)
		} else {
			st.all[user] = old
		}
		return err
	}
	return nil
}

// save writes the file whole, through a temporary one, so a crash leaves
// the old or the new.
func (st *starStore) save() error {
	b, err := json.Marshal(st.all)
	if err != nil {
		return err
	}
	tmp := st.path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, st.path)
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
		if err := s.stars.remove(user, x.refOf(segs[0], segs[1], segs[2])); err != nil {
			slog.ErrorContext(r.Context(), "cannot save the stars", "err", err)
			writeError(w, http.StatusInternalServerError, "internal", "cannot save your stars now")
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

// visibleStars is the entities of user's stars that the user whose identity
// is token may read now, newest star first, with what they may read.
func (s *server) visibleStars(ctx context.Context, token string, x *index, user string) ([]*Entity, *readSet, error) {
	var es []*Entity
	for _, ref := range s.stars.list(user) {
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
	switch err := s.stars.add(user, e.key()); {
	case errors.Is(err, errTooManyStars):
		writeError(w, http.StatusConflict, "too_many_stars", err.Error())
		return
	case err != nil:
		slog.ErrorContext(r.Context(), "cannot save the stars", "err", err)
		writeError(w, http.StatusInternalServerError, "internal", "cannot save your stars now")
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
