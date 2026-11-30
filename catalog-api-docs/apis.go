package main

import (
	"cmp"
	"context"
	"net/http"
	"slices"
	"strings"
	"sync"
)

const (
	maxAPIs      = 100 // the APIs one entity's tab lists
	parallelAPIs = 8   // API entities read at once
)

// apiRelations are the relations from an entity to the APIs its tab lists,
// in the order it lists them: a component's provided APIs, a system's own,
// then the APIs consumed.
var apiRelations = []string{"providesApi", "hasPart", "consumesApi"}

// apiItem is an API as the APIs tab lists it.
type apiItem struct {
	Ref       string   `json:"ref"`
	Title     string   `json:"title"`
	Type      string   `json:"type"`
	Relations []string `json:"relations"`
}

// apis are the APIs e is related to, in its relations' order, with how. The
// catalog leaves out of e's relations the entities the user may not read.
func (e *catalogEntity) apis() []apiItem {
	var out []apiItem
	for _, rel := range e.Relations {
		if !slices.Contains(apiRelations, rel.Type) || !strings.HasPrefix(rel.TargetRef, "api:") {
			continue
		}
		i := slices.IndexFunc(out, func(a apiItem) bool { return a.Ref == rel.TargetRef })
		if i < 0 {
			out = append(out, apiItem{Ref: rel.TargetRef})
			i = len(out) - 1
		}
		if !slices.Contains(out[i].Relations, rel.Type) {
			out[i].Relations = append(out[i].Relations, rel.Type)
		}
	}
	return out
}

// userEntity reads the entity named by the query parameter ref as the
// signed-in user, answering the error itself when it cannot.
func (s *server) userEntity(w http.ResponseWriter, r *http.Request, identity string) (*catalogEntity, bool) {
	m := refRE.FindStringSubmatch(r.URL.Query().Get("ref"))
	if m == nil {
		writeError(w, http.StatusBadRequest, "bad_ref", "ref must be kind:namespace/name")
		return nil, false
	}
	e, code, err := s.entity(r.Context(), identity, m[1], m[2], m[3])
	if err != nil {
		writeError(w, code, errorCode(code), err.Error())
		return nil, false
	}
	return e, true
}

// signedIn answers GET requests of the signed-in user and reports whether
// r is one.
func signedIn(w http.ResponseWriter, r *http.Request) (string, bool) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", "GET")
		writeError(w, http.StatusMethodNotAllowed, "method_not_allowed", "use GET")
		return "", false
	}
	identity := r.Header.Get("X-Kigumi-Identity")
	if identity == "" {
		writeError(w, http.StatusUnauthorized, "unauthenticated", "sign in first")
		return "", false
	}
	return identity, true
}

// handlePresence answers catalog-entity-ui.v1's presence call: whether an
// API entity has a definition for its summary card and Definition tab, and
// whether an entity with the APIs tab has APIs the user may read.
func (s *server) handlePresence(w http.ResponseWriter, r *http.Request) {
	identity := r.Header.Get("X-Kigumi-Identity")
	if identity == "" || s.core == "" {
		writeError(w, http.StatusServiceUnavailable, "unavailable", "asked without a user, or core's address is not known")
		return
	}
	m := refRE.FindStringSubmatch(r.URL.Query().Get("entity"))
	if m == nil {
		writeError(w, http.StatusBadRequest, "bad_ref", "entity must be kind:namespace/name")
		return
	}
	e, code, err := s.entity(r.Context(), identity, m[1], m[2], m[3])
	if err != nil {
		writeError(w, code, errorCode(code), err.Error())
		return
	}
	present := func(ok bool) map[string]bool { return map[string]bool{"present": ok} }
	items := map[string]any{}
	if matches(openAPIMatch, e) {
		has := e.definition() != ""
		items["summary"], items["definition"] = present(has), present(has)
	}
	if st := s.settings.Load(); st != nil && st.tab != nil && s.hasTab(r.Context(), st.tab, e) {
		items["apis"] = present(len(e.apis()) > 0)
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

// handleAPIs serves GET /api<mount>/apis?ref=<entity ref>: the APIs that
// entity, which must have the APIs tab, provides, holds or consumes, in
// that order and by title. Each is read as the user, so only those the user may read are
// listed.
func (s *server) handleAPIs(w http.ResponseWriter, r *http.Request) {
	identity, ok := signedIn(w, r)
	if !ok {
		return
	}
	e, ok := s.userEntity(w, r, identity)
	if !ok {
		return
	}
	if st := s.settings.Load(); st == nil || st.tab == nil || !s.hasTab(r.Context(), st.tab, e) {
		writeError(w, http.StatusNotFound, "not_found", "this entity has no APIs tab")
		return
	}
	items := e.apis()
	if len(items) > maxAPIs {
		items = items[:maxAPIs]
	}
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	var (
		wg      sync.WaitGroup
		mu      sync.Mutex
		failed  int // a status other than 404, the first
		sem     = make(chan struct{}, parallelAPIs)
		missing = make([]bool, len(items))
	)
	for i := range items {
		wg.Go(func() {
			sem <- struct{}{}
			defer func() { <-sem }()
			m := refRE.FindStringSubmatch(items[i].Ref)
			if m == nil {
				missing[i] = true
				return
			}
			a, code, err := s.entity(ctx, identity, m[1], m[2], m[3])
			switch {
			case code == http.StatusNotFound:
				missing[i] = true // gone since, or not readable
			case err != nil:
				mu.Lock()
				failed = cmp.Or(failed, code)
				mu.Unlock()
				cancel()
			default:
				items[i].Title = cmp.Or(a.Metadata.Title, a.Metadata.Name)
				items[i].Type = a.Spec.Type
			}
		})
	}
	wg.Wait()
	if failed != 0 {
		writeError(w, failed, errorCode(failed), "the catalog cannot be read")
		return
	}
	out := []apiItem{}
	for i, a := range items {
		if !missing[i] {
			out = append(out, a)
		}
	}
	slices.SortStableFunc(out, func(a, b apiItem) int {
		return cmp.Or(cmp.Compare(firstRelation(a), firstRelation(b)),
			strings.Compare(strings.ToLower(a.Title), strings.ToLower(b.Title)), strings.Compare(a.Ref, b.Ref))
	})
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{"items": out})
}

// firstRelation is where a's closest relation comes in apiRelations.
func firstRelation(a apiItem) int {
	return slices.IndexFunc(apiRelations, func(r string) bool { return slices.Contains(a.Relations, r) })
}

// handleDefinition serves GET /api<mount>/definition?ref=<API entity ref>:
// that API's spec.definition, read as the user, for the APIs tab to show.
func (s *server) handleDefinition(w http.ResponseWriter, r *http.Request) {
	identity, ok := signedIn(w, r)
	if !ok {
		return
	}
	e, ok := s.userEntity(w, r, identity)
	if !ok {
		return
	}
	if !strings.EqualFold(e.Kind, "api") {
		writeError(w, http.StatusNotFound, "not_found", "the entity is not an API")
		return
	}
	def := e.definition()
	if def == "" {
		writeError(w, http.StatusUnprocessableEntity, "no_definition", "the entity has no definition")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]string{"type": e.Spec.Type, "definition": def})
}
