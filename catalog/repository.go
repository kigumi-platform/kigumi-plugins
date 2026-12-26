package main

import (
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"

	catalogspec "kigumi.sadman.xyz/kigumi/spec/catalog"
)

// Repositories, by their URL's identity, and the entities kept in them,
// by their spec.repositories: what catalog.v1 lookupRepository answers
// from, and the Repository page shows.

// repoLink is one item of an entity's spec.repositories.
type repoLink struct {
	e    *Entity
	repo string // the Repository's full ref
	path string // the folder; "" for the whole repository
	at   int    // its index in spec.repositories
}

// repoIndex is the catalog's repositories, built with the index.
type repoIndex struct {
	byIdentity map[string][]*Entity  // identity -> Repositories, in the catalog's order
	users      map[string][]repoLink // Repository ref -> the links to it, in the catalog's order
}

// linksOf answers e's spec.repositories, those with a ref; the catalog
// has expanded the refs.
func linksOf(e *Entity) []repoLink {
	l, _ := e.Spec["repositories"].([]any)
	var out []repoLink
	for i, item := range l {
		m, _ := item.(map[string]any)
		ref, _ := m["repository"].(string)
		if !strings.HasPrefix(ref, "repository:") {
			continue
		}
		p, _ := m["path"].(string)
		if catalogspec.CheckRepositoryPath(p) != "" {
			p = "" // a problem already; not a folder to match
		}
		out = append(out, repoLink{e, ref, strings.TrimSuffix(p, "/"), i})
	}
	return out
}

// indexRepositories fills x.repos from x.entities, sorted, and warns of
// links to a deprecated Repository.
func (x *index) indexRepositories(probs *[]Problem) {
	x.repos = repoIndex{byIdentity: map[string][]*Entity{}, users: map[string][]repoLink{}}
	for _, e := range x.entities {
		if e.is("Repository") {
			if id, err := catalogspec.RepositoryIdentity(specString(e, "url")); err == nil {
				x.repos.byIdentity[id] = append(x.repos.byIdentity[id], e)
			}
		}
		if !builtinWithRepositories(e) {
			continue
		}
		for _, l := range linksOf(e) {
			x.repos.users[l.repo] = append(x.repos.users[l.repo], l)
			if r := x.byRef[l.repo]; r != nil && strings.EqualFold(specString(r, "lifecycle"), "deprecated") {
				*probs = append(*probs, Problem{Source: e.Source, Line: e.Line, Severity: "warning", Entity: e.Ref(),
					Field: "spec.repositories[" + strconv.Itoa(l.at) + "].repository", Message: l.repo + " is deprecated: move to the repository that replaces it"})
			}
		}
	}
}

// builtinWithRepositories reports whether e is of a built-in kind whose
// spec.repositories names Repositories.
func builtinWithRepositories(e *Entity) bool {
	if strings.Contains(e.KindRef(), ".") {
		return false // a group's kind
	}
	return slices.ContainsFunc(catalogspec.RefFields, func(f catalogspec.RefField) bool {
		return f.Kind == e.KindRef() && f.Name == "repositories[].repository"
	})
}

const (
	maxLookupPaths = 1000
	maxLookupPath  = 4096
	maxLookupBody  = 8 << 20
)

// lookupItem is a folder of an entity kept in a Repository.
type lookupItem struct {
	Entity     map[string]any `json:"entity"`
	Repository string         `json:"repository"`
	Path       string         `json:"path,omitempty"`
	Paths      []string       `json:"paths,omitempty"`
	e          *Entity
	depth      int
}

// handleRepositoryLookup is catalog.v1 lookupRepository.
func (s *server) handleRepositoryLookup(w http.ResponseWriter, r *http.Request) {
	x := s.ready(w)
	if x == nil {
		return
	}
	var in struct {
		URL   string    `json:"url"`
		Paths *[]string `json:"paths"`
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxLookupBody))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			writeError(w, http.StatusBadRequest, "bad_request", "the lookup is larger than 8 MiB")
			return
		}
		writeError(w, http.StatusBadRequest, "bad_request", "want {\"url\", \"paths\"}: "+err.Error())
		return
	}
	var paths []string
	if in.Paths != nil {
		paths = *in.Paths
		if len(paths) > maxLookupPaths {
			writeError(w, http.StatusBadRequest, "bad_request", "paths is 0 to 1000 paths; send more in several lookups")
			return
		}
		for _, p := range paths {
			if p == "" || len(p) > maxLookupPath {
				writeError(w, http.StatusBadRequest, "bad_request", "every path is 1 to 4096 bytes")
				return
			}
		}
	}
	if in.URL == "" || len(in.URL) > 2048 {
		writeError(w, http.StatusBadRequest, "bad_request", "url is required, at most 2048 bytes")
		return
	}
	id, err := catalogspec.RepositoryIdentity(in.URL)
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_url", "not a repository URL: "+err.Error())
		return
	}
	repos := x.repos.byIdentity[id]
	var links []repoLink
	asked := slices.Clone(repos)
	for _, repo := range repos {
		for _, l := range x.repos.users[repo.Ref()] {
			links = append(links, l)
			asked = append(asked, l.e)
		}
	}
	rs := &readSet{}
	if token := callerIdentity(r); token != "" {
		if rs, err = s.readable(r.Context(), token, x, asked, ""); err == nil {
			var hidden []*Entity
			for _, e := range asked {
				if !rs.can(e) {
					hidden = append(hidden, e)
				}
			}
			err = s.discover(r.Context(), token, rs, hidden)
		}
		if err != nil {
			permissionUnavailable(w)
			return
		}
	}
	view := func(e *Entity) (map[string]any, bool) {
		switch {
		case rs.can(e):
			return asMap(rs.redact(x, e)), true
		case rs.limited(e):
			st := stub(e)
			st.Metadata.Labels, st.Metadata.Annotations, st.Metadata.Tags = map[string]string{}, map[string]string{}, []string{}
			m := asMap(st)
			m["limited"] = true
			return m, true
		}
		return nil, false
	}
	out := map[string]any{"identity": id, "complete": x.complete}
	shown := []any{}
	visible := map[string]bool{}
	for _, repo := range repos {
		if m, ok := view(repo); ok {
			shown = append(shown, m)
			visible[repo.Ref()] = true
		}
	}
	if len(shown) == 0 {
		if !x.complete {
			w.Header().Set("Retry-After", retryAfterIncomplete)
			writeError(w, http.StatusServiceUnavailable, "not_complete", "no Repository for "+id+" yet: the catalog has not read every source")
			return
		}
		writeError(w, http.StatusNotFound, "repository_not_found", "no Repository in the catalog for "+id+"; declare one")
		return
	}
	out["repositories"] = shown

	// One item for each folder of an entity, the entity seen once a
	// Repository; with paths, each path to the deepest folder of each
	// entity's that holds it.
	var items []*lookupItem
	at := map[string]*lookupItem{}
	views := map[string]map[string]any{}
	held := make([]bool, len(paths))
	for _, l := range links {
		if !visible[l.repo] {
			continue
		}
		m, ok := views[l.e.Ref()]
		if !ok {
			if m, ok = view(l.e); !ok {
				views[l.e.Ref()] = nil
				continue
			}
			views[l.e.Ref()] = m
		}
		if m == nil {
			continue
		}
		key := l.repo + "\x00" + l.e.Ref() + "\x00" + l.path
		if at[key] == nil {
			at[key] = &lookupItem{Entity: m, Repository: l.repo, Path: l.path, e: l.e, depth: depthOf(l.path)}
			items = append(items, at[key])
		}
	}
	if in.Paths != nil {
		for i, p := range paths {
			p = strings.Trim(p, "/")
			// For each entity of each Repository, its deepest folder holding p.
			best := map[string]*lookupItem{}
			for _, it := range items {
				owner := it.Repository + "\x00" + it.e.Ref()
				if catalogspec.RepositoryPathContains(it.Path, p) && (best[owner] == nil || it.depth > best[owner].depth) {
					best[owner] = it
				}
			}
			for _, it := range items {
				owner := it.Repository + "\x00" + it.e.Ref()
				if best[owner] == it {
					it.Paths = append(it.Paths, paths[i])
					held[i] = true
				}
			}
		}
		items = slices.DeleteFunc(items, func(it *lookupItem) bool { return len(it.Paths) == 0 })
		unowned := []string{}
		for i, p := range paths {
			if !held[i] {
				unowned = append(unowned, p)
			}
		}
		out["unowned"] = unowned
	}
	slices.SortStableFunc(items, func(a, b *lookupItem) int { return b.depth - a.depth })
	if items == nil {
		items = []*lookupItem{}
	}
	out["entities"] = items
	writeJSON(w, http.StatusOK, out)
}

// depthOf is how many folders deep a spec.repositories path is.
func depthOf(p string) int {
	if p = strings.Trim(p, "/"); p == "" {
		return 0
	}
	return strings.Count(p, "/") + 1
}

// kindsWithRepositories are the built-in kinds whose spec.repositories
// names Repositories, from their schemas.
func kindsWithRepositories() []string {
	var out []string
	for _, f := range catalogspec.RefFields {
		if f.Name == "repositories[].repository" {
			out = append(out, f.Kind)
		}
	}
	return out
}

// repoView is a Repository's card: where it is and where its credentials
// are kept, never more.
type repoView struct {
	Type, URL, SSHURL, Purpose, Lifecycle, DefaultBranch, Identity string
	// Open is the URL a browser opens, an https one; none for oci://.
	Open        string
	Credentials []credView
}

// credView is one of a Repository's credentials, by where it is kept.
// Store is the SecretStore's name, "" when the viewer may not see it, and
// Href its page, when the catalog has it.
type credView struct{ Use, Store, Href, Key, Property string }

// credUses are the credentials a Repository names, in the order shown.
var credUses = []struct{ key, label string }{{"read", "Read"}, {"write", "Write"}, {"webhook", "Webhook"}}

func repoViewOf(x *index, rs *readSet, prefix string, e *Entity) *repoView {
	v := &repoView{Type: specString(e, "type"), URL: specString(e, "url"), SSHURL: specString(e, "sshUrl"),
		Purpose: specString(e, "purpose"), Lifecycle: specString(e, "lifecycle"), DefaultBranch: specString(e, "defaultBranch")}
	v.Identity, _ = catalogspec.RepositoryIdentity(v.URL)
	if strings.HasPrefix(strings.ToLower(v.URL), "https://") && catalogspec.CheckLinkURL(v.URL) == "" {
		v.Open = v.URL
	}
	creds, _ := e.Spec["credentials"].(map[string]any)
	for _, u := range credUses {
		c, _ := creds[u.key].(map[string]any)
		store, _ := c["store"].(string)
		key, _ := c["key"].(string)
		prop, _ := c["property"].(string)
		if key != "" { // the store is gone from a spec whose viewer may not see it
			c := credView{Use: u.label, Key: key, Property: prop}
			if o := x.get(store); o == nil {
				_, c.Store, _ = strings.Cut(store, "/")
			} else if rs == nil || rs.can(o) {
				c.Store, c.Href = displayName(o), entityHref(prefix, o)
			}
			v.Credentials = append(v.Credentials, c)
		}
	}
	return v
}

// repoRow is a row of a Repository's Used by card, or of the Repositories
// card of an entity that names it.
type repoRow struct {
	Name, Href, Kind, Folder string
	Owner, OwnerHref         string
	Type, Lifecycle          string // of the Repository, on the Repositories card
}

// usedByRows are the entities kept in the Repository e that the user may
// read, each folder once, in the catalog's order.
func usedByRows(x *index, rs *readSet, prefix string, e *Entity) []repoRow {
	var rows []repoRow
	for _, l := range x.repos.users[e.Ref()] {
		if rs != nil && !rs.can(l.e) {
			continue
		}
		row := repoRow{Name: displayName(l.e), Href: entityHref(prefix, l.e), Kind: l.e.Kind, Folder: l.path}
		if o := x.get(specString(l.e, "owner")); o != nil && (rs == nil || rs.can(o)) {
			row.Owner, row.OwnerHref = displayName(o), entityHref(prefix, o)
		}
		if !slices.Contains(rows, row) {
			rows = append(rows, row)
		}
	}
	return rows
}

// repositoryRows are the Repositories e names that the user may read, with
// its folder in each.
func repositoryRows(x *index, rs *readSet, prefix string, e *Entity) []repoRow {
	if x == nil || e == nil || !builtinWithRepositories(e) {
		return nil
	}
	var rows []repoRow
	for _, l := range linksOf(e) {
		r := x.get(l.repo)
		if r == nil || rs != nil && !rs.can(r) {
			continue
		}
		rows = append(rows, repoRow{Name: displayName(r), Href: entityHref(prefix, r), Kind: r.Kind, Folder: l.path,
			Type: specString(r, "type"), Lifecycle: specString(r, "lifecycle")})
	}
	return rows
}
