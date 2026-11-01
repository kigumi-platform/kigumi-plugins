package main

import (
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

func badRequest(w http.ResponseWriter, msg string) {
	writeError(w, http.StatusBadRequest, "invalid_query", msg)
}

func (s *server) handleEntities(w http.ResponseWriter, r *http.Request) {
	x := s.ready(w)
	if x == nil {
		return
	}
	q := r.URL.Query()
	f := Filter{Kind: q.Get("kind"), Namespace: strings.ToLower(q.Get("namespace")), Q: q.Get("q")}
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
		if !ok || k == "" {
			writeError(w, http.StatusBadRequest, "bad_filter", "annotation must be key=value, got "+strconv.Quote(a))
			return
		}
		f.Annotations = append(f.Annotations, [2]string{k, v})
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
	page := []*Entity{}
	if offset < len(all) {
		page = all[offset:min(offset+limit, len(all))]
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": page, "total": len(all)})
}

func (s *server) handleEntity(w http.ResponseWriter, r *http.Request) {
	x := s.ready(w)
	if x == nil {
		return
	}
	ref := strings.ToLower(r.PathValue("kind") + ":" + r.PathValue("namespace") + "/" + r.PathValue("name"))
	e := x.get(ref)
	if e == nil {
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
	writeJSON(w, http.StatusOK, map[string]any{"items": x.problems})
}
