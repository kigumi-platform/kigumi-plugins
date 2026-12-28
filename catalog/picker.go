package main

import (
	"context"
	"errors"
	"log/slog"
	"maps"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/authz"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/entitymatch"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/picker"
)

// The catalog's picker.v1 picker "entity" suggests entities the user may
// read, for fields that take an entity ref.
const (
	pickerCapability = picker.Capability
	entityPicker     = "entity"
	// pickerBatch is how many matches are checked for read access at a time:
	// a short query matches much of the catalog, but only limit are shown.
	// Each further batch is four times as large, up to maxPickerBatch, so
	// that someone who may read few of them waits for a few calls, not for
	// hundreds.
	pickerBatch    = 100
	maxPickerBatch = 25600
	// requiresParam names a permission the user must hold on each entity.
	requiresParam = "requires"
	// discoverParam, true, also offers the entities the user may only find,
	// for a field that only names an entity, such as an owner, as a
	// Workflow field's discover does. Never with requires, which asks a
	// permission of the entity in full.
	discoverParam = "discover"
)

// permissionRE is permission.v1's pattern for a permission name.
var permissionRE = regexp.MustCompile(`^[a-z][a-z0-9-]*(\.[a-z][a-z0-9-]*)+$`)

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
	{"system", "Refs of the systems the entity is directly part of", true},
	{"environment", "Refs of the environments the entity is in", true},
	{"within", "Refs, with their kind, of what the entity is inside at any depth, such as domain:commerce", true},
	{"label", "A label as key=pattern; repeat for more, all must match", false},
	{"annotation", "An annotation as key=pattern; repeat for more, all must match", false},
	{"field", "A metadata or spec field as path=pattern, such as spec.region=eu-*; repeat for more", false},
	{"relation", "A relation as type:target, such as hasMember:me; targets may be several, comma-separated; repeat for more", true},
	{"problems", "none for entities with no problems, no-errors for none with errors", false},
	{"group-depth", "How many parent groups my-groups reaches, 0 to 5", false},
}

func (s *server) handlePickers(w http.ResponseWriter, r *http.Request) {
	params := make([]map[string]any, 0, len(entityPickerParams)+1)
	for _, p := range entityPickerParams {
		item := map[string]any{"name": p.name, "description": p.description}
		if p.multiple {
			item["multiple"] = true
		}
		params = append(params, item)
	}
	params = append(params, map[string]any{"name": requiresParam, "description": "A permission the user must hold on each entity, such as workflows.field.use; one they do not hold it on is listed, disabled"})
	params = append(params, map[string]any{"name": discoverParam, "description": "true also offers the entities you may only find, by kind, namespace, name, owner and name or title, marked limited; not with requires"})
	item := map[string]any{
		"id": entityPicker, "label": "Catalog entity",
		"description": "Entities in the catalog that you may read, by name, title, description or profile",
		"params":      params,
	}
	if h := s.createHref.Load(); h != nil && *h != "" {
		item["createHref"] = *h
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": []map[string]any{item}})
}

// pickerSelector reads the entity picker's parameters from q as an entity
// selector. It returns a message for the first one it cannot take.
func pickerSelector(q url.Values) (entitymatch.Match, string) {
	q = maps.Clone(q)
	delete(q, requiresParam) // not part of the selector; see pickerRequires
	delete(q, discoverParam) // nor this; see pickerDiscover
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

// pickerRequires reads the entity picker's requires parameter: the
// permission each suggestion is checked for, "" for none. It returns a message
// when there is more than one or it is not a permission name.
func pickerRequires(q url.Values) (string, string) {
	vs := q[requiresParam]
	switch {
	case len(vs) == 0:
		return "", ""
	case len(vs) > 1 || !permissionRE.MatchString(vs[0]):
		return "", requiresParam + " must be one permission name, such as workflows.field.use"
	}
	return vs[0], ""
}

// pickerDiscover reads the entity picker's discover parameter: whether it
// also offers entities the user may only find. It returns a message for a
// value that is not true or false, more than one, and discover with
// requires, which needs the entity in full.
func pickerDiscover(q url.Values) (bool, string) {
	vs := q[discoverParam]
	if len(vs) == 0 {
		return false, ""
	}
	switch {
	case len(vs) > 1 || vs[0] != "true" && vs[0] != "false":
		return false, discoverParam + " must be true or false"
	case vs[0] == "true" && len(q[requiresParam]) > 0:
		return false, discoverParam + "=true cannot go with " + requiresParam + ", which needs entities the user may read"
	}
	return vs[0] == "true", ""
}

// useReasons checks, as the user and in one batch, the permission requires on
// each of es, as the entity in full without context, and gives for each the
// text of its disabled: "" where they hold it. A check that cannot be
// answered is the answer for every entity, which the picker lists, disabled:
// nothing is offered that was not checked. Without a permission provider
// permissions are off, so none is disabled.
func (s *server) useReasons(ctx context.Context, identity, requires string, es []*Entity) []string {
	if requires == "" || len(es) == 0 {
		return make([]string, len(es))
	}
	checks := make([]authz.Check, len(es))
	for i, e := range es {
		checks[i] = entityCheck(requires, e)
	}
	allow, enforced, err := s.authorize(ctx, identity, checks)
	if err != nil {
		slog.WarnContext(ctx, "cannot check who may use entities", "permission", requires, "err", err)
	}
	if err == nil && !enforced {
		return make([]string, len(es))
	}
	return picker.Reasons(len(es), allow, err)
}

// handleSuggest serves picker.v1 suggestions: entities matching q and the
// picker's parameters that the user may read, best first, a page at a time,
// the user's starred ones first (see search); with discover=true, also those
// they may only find, as limited rows.
func (s *server) handleSuggest(w http.ResponseWriter, r *http.Request) {
	if r.PathValue("id") != entityPicker {
		writeError(w, http.StatusNotFound, "picker_not_found", "no picker "+strconv.Quote(r.PathValue("id")))
		return
	}
	start := time.Now()
	token, ok := picker.RequireIdentity(w, r)
	if !ok {
		return
	}
	x := s.ready(w)
	if x == nil {
		return
	}
	req, err := picker.ParseSuggest(r)
	if err != nil {
		picker.Reject(w, err)
		return
	}
	m, msg := pickerSelector(req.Params)
	if msg != "" {
		writeError(w, http.StatusBadRequest, "bad_param", msg)
		return
	}
	requires, msg := pickerRequires(req.Params)
	if msg != "" {
		writeError(w, http.StatusBadRequest, "bad_param", msg)
		return
	}
	discover, msg := pickerDiscover(req.Params)
	if msg != "" {
		writeError(w, http.StatusBadRequest, "bad_param", msg)
		return
	}
	who, ok := s.whoOrFail(w, r, token, x, &m)
	if !ok {
		return
	}
	page, next, err := s.search(r.Context(), token, x, m, who, req.Q, req.Limit, req.Cursor, discover, s.userStars(r.Context(), token))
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
	var shown []*Entity
	var rows []map[string]any
	for i, f := range page {
		if f.rs.limited(f.e) {
			items[i] = limitedSuggestion(x, f, prefix)
			continue
		}
		items[i] = suggestion(x, f, prefix, counts)
		shown, rows = append(shown, f.e), append(rows, items[i])
	}
	for i, reason := range s.useReasons(r.Context(), token, requires, shown) {
		if reason != "" {
			rows[i]["disabled"] = reason
		}
	}
	out := map[string]any{"items": items}
	if next != "" {
		out["nextCursor"] = next
	}
	s.searched(r.Context(), searchSuggest, start, len(items))
	picker.WriteAnswer(w, out)
}

// handleLookup serves picker.v1 lookup: what suggest shows for each value
// given, in order, or that it is missing. An entity the user may not read is
// missing, as one that does not exist is. One they may read that the
// picker's parameters leave out is named, disabled as not offered, so a kept
// value keeps its name but is not picked again; with requires, one they may
// read but not use is named, disabled, so a value they kept shows why it
// will be refused. With discover=true, one they may only find is named as
// its limited row, disabled when suggest would not find it.
func (s *server) handleLookup(w http.ResponseWriter, r *http.Request) {
	if r.PathValue("id") != entityPicker {
		writeError(w, http.StatusNotFound, "picker_not_found", "no picker "+strconv.Quote(r.PathValue("id")))
		return
	}
	start := time.Now()
	token, ok := picker.RequireIdentity(w, r)
	if !ok {
		return
	}
	x := s.ready(w)
	if x == nil {
		return
	}
	req, err := picker.ParseLookup(r)
	if err != nil {
		picker.Reject(w, err)
		return
	}
	m, msg := pickerSelector(req.Params)
	if msg != "" {
		writeError(w, http.StatusBadRequest, "bad_param", msg)
		return
	}
	requires, msg := pickerRequires(req.Params)
	if msg != "" {
		writeError(w, http.StatusBadRequest, "bad_param", msg)
		return
	}
	discover, msg := pickerDiscover(req.Params)
	if msg != "" {
		writeError(w, http.StatusBadRequest, "bad_param", msg)
		return
	}
	who, ok := s.whoOrFail(w, r, token, x, &m)
	if !ok {
		return
	}
	rm := x.resolveKinds(m)
	values := req.Values
	var asked []*Entity
	ents := make([]*Entity, len(values))
	for i, v := range values {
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
	if discover {
		var hidden []*Entity
		for _, e := range asked {
			if !rs.can(e) {
				hidden = append(hidden, e)
			}
		}
		if err := s.discover(r.Context(), token, rs, hidden); err != nil {
			permissionUnavailable(w)
			return
		}
	}
	finds := findableBy(m)
	counts, prefix := s.problemCounts(x), mountPrefix(r)
	items := make([]map[string]any, len(values))
	var shown []*Entity
	var rows []map[string]any
	for i, e := range ents {
		switch {
		case e != nil && rs.limited(e):
			// Named as finding shows it; offered only as suggest finds it.
			items[i] = limitedSuggestion(x, found{e: e, rs: rs}, prefix)
			if !finds || !x.offers(rm, who, e, rs, counts) {
				items[i]["disabled"] = picker.NotOffered
			}
			continue
		case e == nil || !rs.can(e):
			items[i] = map[string]any{"value": values[i], "missing": true}
			continue
		}
		items[i] = suggestion(x, found{e: e, rs: rs}, prefix, counts)
		if !x.offers(rm, who, e, rs, counts) {
			items[i]["disabled"] = picker.NotOffered
			continue
		}
		shown, rows = append(shown, e), append(rows, items[i])
	}
	for i, reason := range s.useReasons(r.Context(), token, requires, shown) {
		if reason != "" {
			rows[i]["disabled"] = reason
		}
	}
	s.searched(r.Context(), searchLookup, start, len(items))
	s.lookedUp(items)
	picker.WriteAnswer(w, map[string]any{"items": items})
}

// suggestion is the entity picker's answer for f: its ref, named by its
// profile's display name, title or name, with its kind as the group, its
// tier and lifecycle as badges (the tier named as one, so the two never
// read alike), what it is related to as
// detail, where its page is, how many errors it has, and whether it is
// listed first as starred. Of what it is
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
	add("Instance of", related("instanceOf", ""))
	add("System", related("partOf", "system:"))
	add("Environment", related("inEnvironment", "environment:"))
	add("Description", e.Metadata.Description)
	if len(detail) > 0 {
		out["detail"] = detail
	}
	if n := counts[e.key()][1]; n > 0 {
		out["problems"] = n
	}
	if f.starred {
		out["starred"] = true
	}
	return out
}

// limitedSuggestion is the entity picker's answer for f, an entity the user
// may only find: what the list's Limited row shows of it, its ref, named by
// its title or name, its kind as the group, and its owner as detail, named
// as the row names it; where its page is, which shows the same; and that it
// is limited. Nothing else: no description, badges or problems.
func limitedSuggestion(x *index, f found, prefix string) map[string]any {
	e := stub(f.e)
	ref, label := e.Ref(), e.Metadata.Title
	if label == "" {
		label = e.Metadata.Name
	}
	out := map[string]any{"value": ref, "label": truncate(label, 128), "group": truncate(x.kindLabel(e.KindRef()), 64),
		"href": entityHref(prefix, e), "limited": true}
	if label != ref {
		out["description"] = ref
	}
	if o := ownerName(x, f.rs, e); o != "" {
		out["detail"] = []map[string]string{{"label": "Owner", "value": truncate(o, 256)}}
	}
	return out
}

func truncate(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n-1]) + "…"
	}
	return s
}
