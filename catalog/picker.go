package main

import (
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/entitymatch"
)

// The catalog's picker.v1 picker "entity" suggests entities the user may
// read, for fields that take an entity ref.
const (
	pickerCapability = "picker.v1"
	entityPicker     = "entity"
	pickerLimit      = 10
	pickerMaxLimit   = 50
	pickerMaxQuery   = maxQueryText
	pickerMaxLookup  = 50
	// pickerBatch is how many matches are checked for read access at a time:
	// a short query matches much of the catalog, but only limit are shown.
	pickerBatch = 100
)

// entityPickerParams are the parameters that narrow the entity picker: the
// query-string form of an entity selector (entitymatch.FromParams), which a
// test ties to the selector's fields. multiple is where a comma separates
// values of which any may match.
var entityPickerParams = []struct {
	name, description string
	multiple          bool
}{
	{"kind", "Kinds, such as user, group or policy.rbac.kigumi", true},
	{"type", "spec.type patterns, such as service or web-*", true},
	{"lifecycle", "spec.lifecycle patterns, such as production", true},
	{"tier", "Tiers: production, staging, testing, development or other", true},
	{"namespace", "Namespace patterns", true},
	{"name", "Name patterns", true},
	{"tag", "Tag patterns", true},
	{"owner", "Owner refs, such as group:default/team-a, or me or my-groups", true},
	{"system", "Refs of the systems the entity is part of", true},
	{"environment", "Refs of the environments the entity is in", true},
	{"label", "A label as key=pattern; repeat for more, all must match", false},
	{"annotation", "An annotation as key=pattern; repeat for more, all must match", false},
	{"field", "A metadata or spec field as path=pattern, such as spec.region=eu-*; repeat for more", false},
	{"relation", "A relation as type:target, such as hasMember:me; targets may be several, comma-separated; repeat for more", true},
	{"problems", "none for entities with no problems, no-errors for none with errors", false},
	{"groupDepth", "How many parent groups my-groups reaches, 0 to 5", false},
}

func (s *server) handlePickers(w http.ResponseWriter, r *http.Request) {
	params := make([]map[string]any, 0, len(entityPickerParams))
	for _, p := range entityPickerParams {
		item := map[string]any{"name": p.name, "description": p.description}
		if p.multiple {
			item["multiple"] = true
		}
		params = append(params, item)
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": []map[string]any{{
		"id": entityPicker, "label": "Catalog entity",
		"description": "Entities in the catalog that you may read, by name, title, description or profile",
		"params":      params,
	}}})
}

// pickerSelector reads the entity picker's parameters from q as an entity
// selector. It returns a message for the first one it cannot take.
func pickerSelector(q url.Values) (entitymatch.Match, string) {
	for name := range q {
		switch name {
		case "q", "limit", "cursor":
			continue
		}
		known := false
		for _, p := range entityPickerParams {
			known = known || p.name == name
		}
		if !known {
			return entitymatch.Match{}, "the entity picker takes no parameter " + strconv.Quote(name)
		}
	}
	m, err := entitymatch.FromParams(q)
	if err == nil {
		err = m.Check()
	}
	if err != nil {
		return m, err.Error()
	}
	return m, ""
}

// handleSuggest serves picker.v1 suggestions: entities matching q and the
// picker's parameters that the user may read, best first, a page at a time.
func (s *server) handleSuggest(w http.ResponseWriter, r *http.Request) {
	if r.PathValue("id") != entityPicker {
		writeError(w, http.StatusNotFound, "picker_not_found", "no picker "+strconv.Quote(r.PathValue("id")))
		return
	}
	token := callerIdentity(r)
	if token == "" {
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
	cur := q.Get("cursor")
	if len(cur) > maxCursorLen {
		writeError(w, http.StatusBadRequest, "bad_param", "cursor is longer than "+strconv.Itoa(maxCursorLen)+" characters")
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
	m, msg := pickerSelector(q)
	if msg != "" {
		writeError(w, http.StatusBadRequest, "bad_param", msg)
		return
	}
	who, ok := s.whoOrFail(w, r, token, x, &m)
	if !ok {
		return
	}
	page, next, err := s.search(r.Context(), token, x, m, who, text, limit, cur)
	switch {
	case errors.Is(err, errBadCursor):
		writeError(w, http.StatusBadRequest, "bad_param", err.Error())
		return
	case err != nil:
		permissionUnavailable(w)
		return
	}
	counts, prefix := s.problemCounts(x), mountPrefix(r)
	items := make([]map[string]any, len(page))
	for i, f := range page {
		items[i] = suggestion(x, f, prefix, counts)
	}
	out := map[string]any{"items": items}
	if next != "" {
		out["nextCursor"] = next
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, out)
}

// handleLookup serves picker.v1 lookup: what suggest shows for each value
// given, in order, or that it is missing. An entity the user may not read is
// missing, as one that does not exist is.
func (s *server) handleLookup(w http.ResponseWriter, r *http.Request) {
	if r.PathValue("id") != entityPicker {
		writeError(w, http.StatusNotFound, "picker_not_found", "no picker "+strconv.Quote(r.PathValue("id")))
		return
	}
	token := callerIdentity(r)
	if token == "" {
		writeError(w, http.StatusUnauthorized, "unauthenticated", "picker calls are made for a user")
		return
	}
	x := s.ready(w)
	if x == nil {
		return
	}
	values := r.URL.Query()["value"]
	if len(values) == 0 || len(values) > pickerMaxLookup {
		writeError(w, http.StatusBadRequest, "bad_param", "give from 1 to "+strconv.Itoa(pickerMaxLookup)+" values")
		return
	}
	var asked []*Entity
	ents := make([]*Entity, len(values))
	for i, v := range values {
		if v == "" || len(v) > 512 {
			writeError(w, http.StatusBadRequest, "bad_param", "a value is empty or longer than 512 characters")
			return
		}
		if ref, err := x.kinds.ParseRef(v, ""); err == nil {
			if e := x.get(ref); e != nil {
				ents[i] = e
				asked = append(asked, e)
			}
		}
	}
	// Asked even when no value is an entity, so that an outage shows the
	// same whether or not they exist.
	rs, err := s.readable(r.Context(), token, x, asked, "")
	if err != nil {
		permissionUnavailable(w)
		return
	}
	counts, prefix := s.problemCounts(x), mountPrefix(r)
	items := make([]map[string]any, len(values))
	for i, e := range ents {
		if e == nil || !rs.can(e) {
			items[i] = map[string]any{"value": values[i], "missing": true}
			continue
		}
		items[i] = suggestion(x, found{e, rs}, prefix, counts)
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

// suggestion is the entity picker's answer for f: its ref, named by its
// profile's display name, title or name, with its kind as the group, its
// tier and lifecycle as badges (the tier named as one, so the two never
// read alike), what it is related to as
// detail, where its page is, and how many errors it has. Of what it is
// related to, only what the user may read is named.
func suggestion(x *index, f found, prefix string, counts problemCounts) map[string]any {
	e := f.e
	ref := e.Ref()
	label := displayName(e)
	out := map[string]any{"value": ref, "label": truncate(label, 128), "group": truncate(x.kindLabel(e.KindRef()), 64),
		"href": entityHref(prefix, e)}
	if label != ref {
		out["description"] = ref
	}
	var badges []map[string]string
	if e.tier != "" {
		tone := "neutral"
		if e.tier == "production" {
			tone = "info"
		}
		badges = append(badges, map[string]string{"label": "tier: " + e.tier, "tone": tone})
	}
	if l := specString(e, "lifecycle"); l != "" {
		tone := map[string]string{"production": "ok", "experimental": "warn", "deprecated": "danger"}[strings.ToLower(l)]
		if tone == "" {
			tone = "neutral"
		}
		badges = append(badges, map[string]string{"label": truncate(l, 32), "tone": tone})
	}
	if len(badges) > 0 {
		out["badges"] = badges
	}
	var detail []map[string]string
	add := func(label, value string) {
		if value != "" {
			detail = append(detail, map[string]string{"label": label, "value": truncate(value, 256)})
		}
	}
	related := func(typ, kind string) string {
		for _, rel := range e.Relations {
			if rel.Type != typ || !strings.HasPrefix(rel.TargetRef, kind) {
				continue
			}
			t := x.get(rel.TargetRef)
			switch {
			case t == nil:
				return rel.TargetRef
			case f.rs.can(t):
				return displayName(t)
			}
		}
		return ""
	}
	add("Owner", related("ownedBy", ""))
	add("System", related("partOf", "system:"))
	add("Environment", related("inEnvironment", "environment:"))
	add("Description", e.Metadata.Description)
	if len(detail) > 0 {
		out["detail"] = detail
	}
	if n := counts[e.key()][1]; n > 0 {
		out["problems"] = n
	}
	return out
}

func truncate(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n-1]) + "…"
	}
	return s
}
