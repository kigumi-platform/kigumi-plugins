package main

import (
	"net/http"
	"slices"
	"strconv"
	"strings"
)

// The catalog's picker.v1 picker "entity" suggests entities the user may
// read, for fields that take an entity ref.
const (
	pickerCapability = "picker.v1"
	entityPicker     = "entity"
	pickerLimit      = 10
	pickerMaxLimit   = 50
	pickerMaxQuery   = 256
	// pickerBatch is how many matches are checked for read access at a time:
	// a short query matches much of the catalog, but only limit are shown.
	pickerBatch = 100
)

// entityPickerParams are the parameters that narrow the entity picker, each
// taking comma-separated values, any of which may match.
var entityPickerParams = []struct{ name, description string }{
	{"kind", "Entity kinds, such as User or Group"},
	{"namespace", "Namespaces"},
	{"owner", "Owner refs, such as group:default/team-a"},
	{"type", "spec.type values, such as service"},
	{"lifecycle", "spec.lifecycle values, such as production"},
	{"tag", "Tags"},
	{"label", "Labels as key=value"},
}

func (s *server) handlePickers(w http.ResponseWriter, r *http.Request) {
	params := make([]map[string]any, 0, len(entityPickerParams))
	for _, p := range entityPickerParams {
		params = append(params, map[string]any{"name": p.name, "description": p.description, "multiple": true})
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": []map[string]any{{
		"id": entityPicker, "label": "Catalog entity",
		"description": "Entities in the catalog that you may read, by name, title, description or profile",
		"params":      params,
	}}})
}

// entityMatch narrows the entity picker's matches by its parameters.
type entityMatch struct {
	kinds, namespaces, owners, types, lifecycles, tags []string
	labels                                             [][2]string
}

func (m entityMatch) matches(e *Entity) bool {
	anyOf := func(want []string, got string, fold bool) bool {
		if len(want) == 0 {
			return true
		}
		return slices.ContainsFunc(want, func(w string) bool {
			if fold {
				return strings.EqualFold(w, got)
			}
			return w == got
		})
	}
	if !anyOf(m.kinds, e.KindRef(), true) || !anyOf(m.namespaces, e.Metadata.Namespace, false) ||
		!anyOf(m.types, specString(e, "type"), true) || !anyOf(m.lifecycles, specString(e, "lifecycle"), true) {
		return false
	}
	if len(m.owners) > 0 && !slices.ContainsFunc(m.owners, func(o string) bool { return slices.Contains(e.Relations, Relation{"ownedBy", o}) }) {
		return false
	}
	if len(m.tags) > 0 && !slices.ContainsFunc(m.tags, func(t string) bool { return slices.Contains(e.Metadata.Tags, t) }) {
		return false
	}
	if len(m.labels) > 0 && !slices.ContainsFunc(m.labels, func(l [2]string) bool { v, ok := e.Metadata.Labels[l[0]]; return ok && v == l[1] }) {
		return false
	}
	return true
}

// parseEntityMatch reads the entity picker's parameters from q. It returns
// a message for the first one it cannot take.
func parseEntityMatch(q map[string][]string) (entityMatch, string) {
	var m entityMatch
	list := func(name string) []string {
		var out []string
		for _, v := range q[name] {
			for _, part := range strings.Split(v, ",") {
				if part = strings.TrimSpace(part); part != "" {
					out = append(out, part)
				}
			}
		}
		return out
	}
	for name := range q {
		switch name {
		case "q", "limit", "kind", "namespace", "owner", "type", "lifecycle", "tag", "label":
		default:
			return m, "the entity picker takes no parameter " + strconv.Quote(name)
		}
	}
	m.kinds, m.namespaces, m.types, m.lifecycles, m.tags = list("kind"), list("namespace"), list("type"), list("lifecycle"), list("tag")
	for _, o := range list("owner") {
		ref, err := parseRef(o, "group")
		if err != nil {
			return m, "owner: " + err.Error()
		}
		m.owners = append(m.owners, ref)
	}
	for _, l := range list("label") {
		k, v, ok := strings.Cut(l, "=")
		if !ok || k == "" {
			return m, "label must be key=value, got " + strconv.Quote(l)
		}
		m.labels = append(m.labels, [2]string{k, v})
	}
	return m, ""
}

// handleSuggest serves picker.v1 suggestions: entities matching q and the
// picker's parameters that the user may read, at most limit.
func (s *server) handleSuggest(w http.ResponseWriter, r *http.Request) {
	if r.PathValue("id") != entityPicker {
		writeError(w, http.StatusNotFound, "picker_not_found", "no picker "+strconv.Quote(r.PathValue("id")))
		return
	}
	identity := callerIdentity(r)
	if identity == "" {
		writeError(w, http.StatusUnauthorized, "unauthenticated", "picker calls are made for a user")
		return
	}
	x := s.ready(w)
	if x == nil {
		return
	}
	q := r.URL.Query()
	text := q.Get("q")
	if len(text) > pickerMaxQuery {
		writeError(w, http.StatusBadRequest, "bad_param", "q is longer than "+strconv.Itoa(pickerMaxQuery)+" characters")
		return
	}
	limit := pickerLimit
	if v := q.Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > pickerMaxLimit {
			writeError(w, http.StatusBadRequest, "bad_param", "limit must be an integer from 1 to "+strconv.Itoa(pickerMaxLimit))
			return
		}
		limit = n
	}
	m, msg := parseEntityMatch(q)
	if msg != "" {
		writeError(w, http.StatusBadRequest, "bad_param", msg)
		return
	}
	var matches []*Entity
	for _, e := range x.query(Filter{Q: text}) {
		if m.matches(e) {
			matches = append(matches, e)
		}
	}
	items := []map[string]string{}
	for start := 0; start < len(matches) && len(items) < limit; start += pickerBatch {
		batch := matches[start:min(start+pickerBatch, len(matches))]
		rs, err := s.readable(r.Context(), identity, x, batch, "")
		if err != nil {
			permissionUnavailable(w)
			return
		}
		for _, e := range rs.filter(batch) {
			if len(items) == limit {
				break
			}
			items = append(items, suggestion(e))
		}
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

// suggestion is e as the entity picker offers it: its ref, named by its
// profile's display name, title or name.
func suggestion(e *Entity) map[string]string {
	ref := e.Ref()
	label := e.Metadata.Name
	if p, _ := e.Spec["profile"].(map[string]any); p != nil {
		if n, _ := p["displayName"].(string); n != "" {
			label = n
		}
	}
	if label == e.Metadata.Name && e.Metadata.Title != "" {
		label = e.Metadata.Title
	}
	out := map[string]string{"value": ref, "label": truncate(label, 128)}
	if label != ref {
		out["description"] = ref
	}
	return out
}

func truncate(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n-1]) + "…"
	}
	return s
}
