package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
)

const (
	defaultLimit = 100
	maxLimit     = 1000
)

// ready returns the index, or writes 503 and returns nil before configuration.
func (s *server) ready(w http.ResponseWriter) *index {
	x := s.index()
	if x == nil {
		writeError(w, http.StatusServiceUnavailable, "not_configured", "plugin is not configured yet")
	}
	return x
}

// retryAfterIncomplete is the Retry-After, in seconds, of an entity not
// found while the catalog has not read every source.
const retryAfterIncomplete = "5"

func badRequest(w http.ResponseWriter, msg string) {
	writeError(w, http.StatusBadRequest, "bad_filter", msg)
}

func permissionUnavailable(w http.ResponseWriter) {
	writeError(w, http.StatusServiceUnavailable, "permission_unavailable", "cannot check permissions right now")
}

// callerIdentity returns the forwarded user identity of a capability call. A
// call without one is a system call (core, another plugin acting for itself)
// and is never filtered.
func callerIdentity(r *http.Request) string { return r.Header.Get("X-Kigumi-Identity") }

func (s *server) handleEntities(w http.ResponseWriter, r *http.Request) {
	x := s.ready(w)
	if x == nil {
		return
	}
	q := r.URL.Query()
	if k := q.Get("kind"); k != "" {
		if _, err := x.kindRef(k); err != nil {
			badRequest(w, "kind: "+err.Error())
			return
		}
	}
	f := Filter{Kind: q.Get("kind"), Namespace: strings.ToLower(q.Get("namespace")), Q: q.Get("q"),
		Type: q.Get("type"), Lifecycle: q.Get("lifecycle"), Tag: q.Get("tag")}
	if o := q.Get("owner"); o != "" {
		ref, err := parseRef(o, "group")
		if err != nil {
			badRequest(w, "owner: "+err.Error())
			return
		}
		f.Owner = ref
	}
	for _, l := range q["label"] {
		k, v, ok := strings.Cut(l, "=")
		if !ok || k == "" {
			badRequest(w, "label must be key=value, got "+strconv.Quote(l))
			return
		}
		f.Labels = append(f.Labels, [2]string{k, v})
	}
	f.Email = q.Get("email")
	for _, a := range q["annotation"] {
		k, v, ok := strings.Cut(a, "=")
		switch {
		case k == "":
			writeError(w, http.StatusBadRequest, "bad_filter", "annotation must be key or key=value, got "+strconv.Quote(a))
			return
		case ok:
			f.Annotations = append(f.Annotations, [2]string{k, v})
		default:
			f.AnnotationKeys = append(f.AnnotationKeys, k)
		}
	}
	limit, offset := defaultLimit, 0
	if v := q.Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > maxLimit {
			badRequest(w, "limit must be an integer from 1 to 1000")
			return
		}
		limit = n
	}
	if v := q.Get("offset"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 {
			badRequest(w, "offset must be a non-negative integer")
			return
		}
		offset = n
	}
	all := x.query(f)
	var rs *readSet
	if id := callerIdentity(r); id != "" {
		var err error
		if rs, err = s.readable(r.Context(), id, x, all, ""); err != nil {
			permissionUnavailable(w)
			return
		}
		all = rs.filter(all)
		// Filtering by an owner the user may not read would show what it owns.
		// The owner is a relation target of every match, so it was asked about.
		if o := x.get(f.Owner); f.Owner != "" && o != nil && !rs.can(o) {
			all = nil
		}
	}
	page := []*Entity{}
	if offset < len(all) {
		page = all[offset:min(offset+limit, len(all))]
	}
	if rs != nil {
		page = append(make([]*Entity, 0, len(page)), page...)
		for i, e := range page {
			page[i] = rs.redact(x, e)
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": page, "total": len(all), "complete": x.complete})
}

func (s *server) handleEntity(w http.ResponseWriter, r *http.Request) {
	x := s.ready(w)
	if x == nil {
		return
	}
	ref := x.refOf(r.PathValue("kind"), r.PathValue("namespace"), r.PathValue("name"))
	e := x.get(ref)
	if id := callerIdentity(r); id != "" {
		// A missing ref is still put to the provider, so that an outage looks
		// the same whether or not the entity exists.
		var asked []*Entity
		probe := ref
		if e != nil {
			asked, probe = []*Entity{e}, ""
		}
		rs, err := s.readable(r.Context(), id, x, asked, probe)
		if err != nil {
			permissionUnavailable(w)
			return
		}
		if e != nil {
			if !rs.can(e) {
				e = nil // same answer as a missing entity
			} else if v := rs.redact(x, e); v == e || r.URL.Query().Get("full") != "true" {
				e = v
			} else {
				// Less than the entity would let a permission check pass
				// that should not: refuse rather than answer less.
				writeError(w, http.StatusForbidden, "incomplete", ref+" refers to entities you don't have permission to read, so it cannot be read in full: grant catalog.entity.read on them")
				return
			}
		}
	}
	switch {
	case e == nil && !x.complete:
		// It may be in a source not read yet: absent is not known.
		w.Header().Set("Retry-After", retryAfterIncomplete)
		writeError(w, http.StatusServiceUnavailable, "not_complete", "no entity "+ref+" yet: the catalog has not read every source")
		return
	case e == nil:
		writeError(w, http.StatusNotFound, "entity_not_found", "no entity "+ref)
		return
	}
	writeJSON(w, http.StatusOK, e)
}

func (s *server) handleProblems(w http.ResponseWriter, r *http.Request) {
	x := s.ready(w)
	if x == nil {
		return
	}
	ps, _, err := s.visibleProblems(r.Context(), callerIdentity(r), x)
	if err != nil {
		permissionUnavailable(w)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": ps})
}

// ancestorItem is an entity of the listAncestors answer.
type ancestorItem struct {
	Ref       string   `json:"ref"`
	Ancestors []string `json:"ancestors"`
}

// onHierarchy are the entities inside another or with another inside them.
func (x *index) onHierarchy() []*Entity {
	holds := map[string]bool{}
	for _, e := range x.entities {
		for _, a := range e.ancestors {
			holds[a] = true
		}
	}
	var out []*Entity
	for _, e := range x.entities {
		if len(e.ancestors) > 0 || holds[strings.ToLower(e.Ref())] {
			out = append(out, e)
		}
	}
	return out
}

// ancestorsAnswer is the listAncestors answer of entities as rs may read
// them, and its ETag.
func ancestorsAnswer(x *index, rs *readSet, es []*Entity) ([]byte, string) {
	items := []ancestorItem{}
	for _, e := range es {
		if rs.can(e) {
			a := readableAncestors(x, rs, e)
			if a == nil {
				a = []string{}
			}
			items = append(items, ancestorItem{strings.ToLower(e.Ref()), a})
		}
	}
	b, _ := json.Marshal(map[string]any{"items": items, "complete": x.complete})
	sum := sha256.Sum256(b)
	return b, `"` + hex.EncodeToString(sum[:16]) + `"`
}

// handleAncestors answers listAncestors: the hierarchy, as the caller may
// read it.
func (s *server) handleAncestors(w http.ResponseWriter, r *http.Request) {
	x := s.ready(w)
	if x == nil {
		return
	}
	var body []byte
	var tag string
	if token := callerIdentity(r); token == "" {
		x.hierarchyOnce.Do(func() { x.hierarchy, x.hierarchyTag = ancestorsAnswer(x, &readSet{}, x.onHierarchy()) })
		body, tag = x.hierarchy, x.hierarchyTag
	} else {
		es := x.onHierarchy()
		rs, err := s.readable(r.Context(), token, x, es, "")
		if err != nil {
			permissionUnavailable(w)
			return
		}
		body, tag = ancestorsAnswer(x, rs, es)
	}
	w.Header().Set("ETag", tag)
	if r.Header.Get("If-None-Match") == tag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Write(body)
}
