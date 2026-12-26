package main

import (
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

// docItem is a doc in the API's list.
type docItem struct {
	Namespace   string `json:"namespace"`
	Name        string `json:"name"`
	Title       string `json:"title"`
	Description string `json:"description,omitempty"`
	Type        string `json:"type,omitempty"`
	Href        string `json:"href"`
}

// serveAPI answers the tab's calls below /api<mount>/, all as the signed-in
// user.
func (s *server) serveAPI(w http.ResponseWriter, r *http.Request, rest string) {
	identity := r.Header.Get("X-Kigumi-Identity")
	if identity == "" {
		writeError(w, http.StatusUnauthorized, "unauthenticated", "sign in to read docs")
		return
	}
	if s.core == "" {
		writeError(w, http.StatusServiceUnavailable, "unavailable", "core's address is not known")
		return
	}
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "method_not_allowed", "only GET")
		return
	}
	segs := strings.Split(rest, "/")
	switch {
	case rest == "docs":
		s.handleList(w, r, identity)
	case rest == "search":
		s.handleSearch(w, r, identity)
	case len(segs) == 4 && segs[0] == "docs" && segs[3] == "page" && nameRE.MatchString(segs[1]) && nameRE.MatchString(segs[2]):
		s.handlePage(w, r, identity, segs[1], segs[2])
	default:
		writeError(w, http.StatusNotFound, "not_found", "no such endpoint")
	}
}

// entityOf reads the entity ref names, as the user, or writes the error.
func (s *server) entityOf(w http.ResponseWriter, r *http.Request, identity, ref string) (*entity, bool) {
	kind, rest, ok := strings.Cut(ref, ":")
	ns, name, ok2 := strings.Cut(rest, "/")
	if !ok || !ok2 || !nameRE.MatchString(kind) || !nameRE.MatchString(ns) || !nameRE.MatchString(name) {
		writeError(w, http.StatusBadRequest, "bad_entity", "entity must be kind:namespace/name")
		return nil, false
	}
	e, err := s.getEntity(r.Context(), identity, kind, ns, name)
	switch {
	case errors.Is(err, errNotFound):
		writeError(w, http.StatusNotFound, "not_found", "no such entity")
		return nil, false
	case err != nil:
		slog.WarnContext(r.Context(), "cannot read the catalog", "err", err)
		writeError(w, http.StatusServiceUnavailable, "catalog_error", "the catalog cannot be read")
		return nil, false
	}
	return e, true
}

// handlePresence answers catalog-entity-ui.v1's presence call: whether the
// Docs tab has docs for the entity that the user may read. A doc's own
// Pages tab always has its pages, so it does not declare presence.
func (s *server) handlePresence(w http.ResponseWriter, r *http.Request) {
	identity := r.Header.Get("X-Kigumi-Identity")
	if identity == "" || s.core == "" {
		writeError(w, http.StatusServiceUnavailable, "unavailable", "asked without a user, or core's address is not known")
		return
	}
	e, ok := s.entityOf(w, r, identity, r.URL.Query().Get("entity"))
	if !ok {
		return
	}
	items := map[string]any{}
	if !strings.EqualFold(e.Kind, docKind) {
		docs, err := s.listDocs(r.Context(), identity)
		if err != nil {
			slog.WarnContext(r.Context(), "cannot read the catalog", "err", err)
			writeError(w, http.StatusServiceUnavailable, "catalog_error", "the catalog cannot be read")
			return
		}
		refs := e.tabRefs()
		items["docs"] = map[string]bool{"present": slices.ContainsFunc(docs, func(d *entity) bool { return d.documentsAny(refs) })}
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

// handleList lists the docs the user may read; with ?entity=, those that
// document that entity, or for an Instance what it is an instance of
// (tabRefs), which must have the tab.
func (s *server) handleList(w http.ResponseWriter, r *http.Request, identity string) {
	ref := r.URL.Query().Get("entity")
	var refs []string
	if ref != "" {
		e, ok := s.entityOf(w, r, identity, ref)
		if !ok {
			return
		}
		if strings.EqualFold(e.Kind, docKind) {
			// A doc's own tab shows its pages.
			writeJSON(w, http.StatusOK, map[string]any{"items": []docItem{s.docItem(mountPrefix(r), e)}})
			return
		}
		if st := s.settings.Load(); st == nil || st.tab == nil || !s.hasTab(r.Context(), st.tab, e) {
			writeError(w, http.StatusNotFound, "not_found", "this entity has no docs tab")
			return
		}
		refs = e.tabRefs()
	}
	docs, err := s.listDocs(r.Context(), identity)
	if err != nil {
		slog.WarnContext(r.Context(), "cannot read the catalog", "err", err)
		writeError(w, http.StatusServiceUnavailable, "catalog_error", "the catalog cannot be read")
		return
	}
	prefix := mountPrefix(r)
	items := []docItem{}
	for _, e := range docs {
		if refs != nil && !e.documentsAny(refs) {
			continue
		}
		items = append(items, s.docItem(prefix, e))
	}
	slices.SortFunc(items, func(a, b docItem) int { return strings.Compare(strings.ToLower(a.Title), strings.ToLower(b.Title)) })
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

// docItem is doc e as the tab lists it.
func (s *server) docItem(prefix string, e *entity) docItem {
	return docItem{e.Metadata.Namespace, e.Metadata.Name, e.title(), e.Metadata.Description, e.spec("type"),
		prefix + "/" + url.PathEscape(e.Metadata.Namespace) + "/" + url.PathEscape(e.Metadata.Name) + "/"}
}

// handlePage answers a page of a doc as HTML to show in place, such as the
// tab does with an entity's only doc, with the doc's navigation and what is
// on the page. Its links
// are the site's: those below base are the doc's.
func (s *server) handlePage(w http.ResponseWriter, r *http.Request, identity, ns, name string) {
	prefix := mountPrefix(r)
	d, err := s.loadDoc(r.Context(), identity, prefix, ns, name)
	var se *sourceError
	switch {
	case errors.Is(err, errNotFound):
		writeError(w, http.StatusNotFound, "not_found", "no such documentation")
		return
	case errors.As(err, &se):
		slog.WarnContext(r.Context(), "docs source", "code", se.errCode, "err", se.msg)
		if se.errCode == errSourceDown {
			writeError(w, http.StatusServiceUnavailable, errSourceDown, se.msg)
			return
		}
		writeError(w, http.StatusServiceUnavailable, "source_error", se.msg)
		return
	case err != nil:
		slog.WarnContext(r.Context(), "cannot read pages", "err", err)
		writeError(w, http.StatusServiceUnavailable, "source_error", "the pages cannot be read right now")
		return
	}
	at := r.URL.Query().Get("path")
	p := d.site.byURL[at]
	if p == nil {
		writeError(w, http.StatusNotFound, "not_found", "no such page")
		return
	}
	nav := navViews(d.site, d.site.nav, p.url)
	if nav == nil {
		nav = []*navView{}
	}
	ans := map[string]any{
		"title": p.title,
		"html":  string(s.linkPage(r.Context(), identity, prefix, p)),
		"href":  d.site.href(p.url),
		"path":  p.url,
		"base":  d.site.base,
		"nav":   nav,
		"toc":   append([]heading{}, p.toc...),
	}
	if e := d.site.editHref(p); e != "" {
		ans["editHref"] = e
	}
	writeJSON(w, http.StatusOK, ans)
}

// handleSearch finds the pages with every word of q in the docs the user may
// read, or in one of them.
func (s *server) handleSearch(w http.ResponseWriter, r *http.Request, identity string) {
	q := r.URL.Query()
	text := strings.TrimSpace(q.Get("q"))
	if text == "" || utf8.RuneCountInString(text) > maxQueryRunes {
		writeError(w, http.StatusBadRequest, "bad_query", fmt.Sprintf("q must be 1 to %d characters", maxQueryRunes))
		return
	}
	limit := 20
	if l := q.Get("limit"); l != "" {
		n, err := strconv.Atoi(l)
		if err != nil || n < 1 || n > maxResults {
			writeError(w, http.StatusBadRequest, "bad_limit", fmt.Sprintf("limit must be 1 to %d", maxResults))
			return
		}
		limit = n
	}
	var ns, name string
	if d := q.Get("doc"); d != "" {
		var ok bool
		ns, name, ok = strings.Cut(d, "/")
		if !ok || !nameRE.MatchString(ns) || !nameRE.MatchString(name) {
			writeError(w, http.StatusBadRequest, "bad_doc", "doc must be namespace/name")
			return
		}
	}
	docs, err := s.listDocs(r.Context(), identity)
	if err != nil {
		slog.WarnContext(r.Context(), "cannot read the catalog", "err", err)
		writeError(w, http.StatusServiceUnavailable, "catalog_error", "the catalog cannot be read")
		return
	}
	if name != "" {
		docs = slices.DeleteFunc(docs, func(e *entity) bool { return e.Metadata.Namespace != ns || e.Metadata.Name != name })
		if len(docs) == 0 {
			writeError(w, http.StatusNotFound, "not_found", "no such documentation")
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": s.find(r.Context(), mountPrefix(r), text, docs, limit), "indexing": !s.index.isReady()})
}
