package main

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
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

// maxOutlineKinds is how many kinds one listOutline may ask for.
const maxOutlineKinds = 50

// outlineItem is an entity of the listOutline answer.
type outlineItem struct {
	Ref       string   `json:"ref"`
	Title     string   `json:"title,omitempty"`
	Owner     string   `json:"owner,omitempty"`
	Ancestors []string `json:"ancestors,omitempty"`
}

// handleOutline answers listOutline: every entity of some kinds in short,
// as the caller may read them.
func (s *server) handleOutline(w http.ResponseWriter, r *http.Request) {
	x := s.ready(w)
	if x == nil {
		return
	}
	asked := r.URL.Query()["kind"]
	if len(asked) == 0 || len(asked) > maxOutlineKinds {
		badRequest(w, "kind: 1 to "+strconv.Itoa(maxOutlineKinds)+" kinds")
		return
	}
	kinds := map[string]bool{}
	for _, k := range asked {
		kinds[x.filterKind(k)] = true
	}
	rs := &readSet{}
	if token := callerIdentity(r); token != "" {
		// About the whole catalog, as the list page asks: what is kept for
		// the person answers it, and nothing has to gather what the entities
		// refer to.
		var err error
		if rs, err = s.readable(r.Context(), token, x, x.entities, ""); err != nil {
			permissionUnavailable(w)
			return
		}
	}
	body, tag := x.outlines.answer(x, kinds, rs)
	w.Header().Set("ETag", tag)
	if r.Header.Get("If-None-Match") == tag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Write(body)
}

// outlines keeps an index's last big listOutline answers, which are the same
// for everyone who may read the same.
type outlines struct {
	mu   sync.Mutex
	kept []outline // the last used first
}

type outline struct {
	about [sha256.Size]byte // the kinds, and what may be read
	body  []byte
	tag   string
}

const (
	outlinesKept = 3
	bigOutline   = 1000 // entities; a smaller answer is quicker made than looked up
)

func (o *outlines) answer(x *index, kinds map[string]bool, rs *readSet) ([]byte, string) {
	h := sha256.New()
	fmt.Fprintf(h, "%q %t ", slices.Sorted(maps.Keys(kinds)), rs.enforced)
	binary.Write(h, binary.LittleEndian, []uint64(rs.read))
	about := [sha256.Size]byte(h.Sum(nil))
	o.mu.Lock()
	if i := slices.IndexFunc(o.kept, func(k outline) bool { return k.about == about }); i >= 0 {
		k := o.kept[i]
		o.kept = slices.Insert(slices.Delete(o.kept, i, i+1), 0, k)
		o.mu.Unlock()
		return k.body, k.tag
	}
	o.mu.Unlock()
	body, tag, n := outlineAnswer(x, kinds, rs)
	if n >= bigOutline {
		o.mu.Lock()
		o.kept = slices.Insert(o.kept, 0, outline{about, body, tag})
		o.kept = slices.Delete(o.kept, min(outlinesKept, len(o.kept)), len(o.kept))
		o.mu.Unlock()
	}
	return body, tag
}

// outlineAnswer is the listOutline answer of the entities of kinds as rs may
// read them, its ETag, and how many they are.
func outlineAnswer(x *index, kinds map[string]bool, rs *readSet) ([]byte, string, int) {
	items := []outlineItem{}
	for i, e := range x.entities {
		if !rs.canAt(int32(i)) || !kinds[e.KindRef()] {
			continue
		}
		it := outlineItem{Ref: strings.ToLower(e.Ref()), Title: e.Metadata.Title, Ancestors: readableAncestors(x, rs, e)}
		for _, rel := range e.Relations {
			if rel.Type != "ownedBy" {
				continue
			}
			if t := x.get(rel.TargetRef); t == nil || rs.can(t) {
				it.Owner = strings.ToLower(rel.TargetRef)
			}
			break
		}
		items = append(items, it)
	}
	b, _ := json.Marshal(map[string]any{"items": items, "complete": x.complete})
	sum := sha256.Sum256(b)
	return b, `"` + hex.EncodeToString(sum[:16]) + `"`, len(items)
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
