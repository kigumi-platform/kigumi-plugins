package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"strings"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/authz"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/catalog"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/entitymatch"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/picker"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/workflowfields"
)

// The plugin's picker.v1 picker "field" suggests the entities an entity
// field of a Workflow takes (spec.fields.<name>.entity), for the form to
// draw as <kigumi-picker source="workflows/field">. It is shaped by the
// Workflow's own data, so the Workflow and the field are its parameters;
// its suggestions are the catalog's answer to the field's entity selector,
// for the user, so they are exactly the values the engine takes.
//
// A field that says requires (a permission) has each row checked, as the
// user, with the question the engine asks of a value (workflowfields.Field's
// Check): a row they may not use is listed, disabled, so they see it is
// there. The engine checks again when the run starts.
const (
	pickerCapability = picker.Capability
	fieldPicker      = "field"
	// permFieldUse is the permission a field's requires usually names.
	permFieldUse = "workflow.field.use"
)

func (s *server) handlePickers(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"items": []map[string]any{{
		"id": fieldPicker, "label": "Workflow entity field",
		"description": "The entities an entity field of a Workflow takes, as you may read them",
		"params": []map[string]any{
			{"name": "workflow", "description": "The Workflow, as a ref such as workflow:default/new-service"},
			{"name": "field", "description": "The name of the entity field in the Workflow's spec.fields"},
			{"name": "target", "description": "The entity the form is for, as a ref, when it is for one; a field whose requires is a permission asks it with the target"},
		},
	}}})
}

// pickerCall is a picker request once its picker, parameters, user and
// field are known.
type pickerCall struct {
	identity string
	field    workflowfields.Field
	cat      *catalog.Client
	// az and cx are for a field with requires: who answers, and the Workflow
	// and target the question is asked with.
	az *authz.Client
	cx workflowfields.Context
}

// pickerParams are the parameters each picker operation takes besides the
// picker's own.
var pickerParams = map[string][]string{
	"suggest": {"q", "cursor", "limit"},
	"lookup":  {"value"},
}

// readPickerCall checks the picker, the user and the picker's parameters and
// reads the field, or writes the error. op is the picker.v1 operation.
func (s *server) readPickerCall(w http.ResponseWriter, r *http.Request, op string) (*pickerCall, bool) {
	if r.PathValue("id") != fieldPicker {
		writeError(w, http.StatusNotFound, "picker_not_found", "no picker "+strconv.Quote(r.PathValue("id")))
		return nil, false
	}
	identity, ok := s.signedIn(w, r)
	if !ok {
		return nil, false
	}
	q := r.URL.Query()
	for name := range q {
		switch name {
		case "workflow", "field", "target":
		default:
			if !contains(pickerParams[op], name) {
				writeError(w, http.StatusBadRequest, "bad_param", "the picker takes no parameter "+strconv.Quote(name))
				return nil, false
			}
		}
	}
	kind, ns, name, ok := splitRef(strings.ToLower(q.Get("workflow")))
	if !ok || kind != "workflow" {
		writeError(w, http.StatusBadRequest, "bad_param", "workflow must be a ref such as workflow:default/new-service")
		return nil, false
	}
	fieldName := q.Get("field")
	if fieldName == "" {
		writeError(w, http.StatusBadRequest, "bad_param", "field is required: the name of an entity field of the workflow")
		return nil, false
	}
	if t := q.Get("target"); t != "" {
		if _, _, _, ok := splitRef(t); !ok {
			writeError(w, http.StatusBadRequest, "bad_param", "target must be an entity ref, kind:namespace/name")
			return nil, false
		}
	}
	// A Workflow the user may not read is no picker to them, as one that is
	// not there.
	e, code, err := s.loadWorkflow(r.Context(), identity, ns, name)
	switch {
	case err == nil && (code == http.StatusNotFound || code == http.StatusForbidden):
		writeError(w, http.StatusNotFound, "picker_not_found", "no such workflow or field")
		return nil, false
	case err != nil || code != http.StatusOK:
		slog.WarnContext(r.Context(), "cannot read the catalog", "status", code, "err", err)
		writeError(w, http.StatusServiceUnavailable, "unavailable", "the catalog cannot be read")
		return nil, false
	}
	fields, err := e.entityFields()
	if err != nil {
		writeError(w, http.StatusNotFound, "picker_not_found", "the workflow's fields cannot be read: "+err.Error())
		return nil, false
	}
	f, ok := fields[fieldName]
	if !ok {
		writeError(w, http.StatusNotFound, "picker_not_found", "no such workflow or field")
		return nil, false
	}
	c := &pickerCall{identity: identity, field: f, cat: &catalog.Client{Core: s.core, Token: s.coreToken, HTTP: s.client}, az: &s.authz}
	if f.Requires != "" && !c.readContext(w, r, "workflow:"+ns+"/"+name, q.Get("target")) {
		return nil, false
	}
	return c, true
}

// readContext reads, as the user and in full, the Workflow and the target (a
// ref, "" for none) a requires check is asked with, as the engine does, or
// writes the error.
func (c *pickerCall) readContext(w http.ResponseWriter, r *http.Request, workflow, target string) bool {
	wf, err := c.cat.Read(r.Context(), workflow, c.identity)
	switch {
	case errors.Is(err, catalog.ErrNotFound):
		writeError(w, http.StatusNotFound, "picker_not_found", "no such workflow or field")
		return false
	case err != nil:
		unavailable(w, r, err)
		return false
	}
	c.cx.Workflow = wf.Full
	if target == "" {
		return true
	}
	t, err := c.cat.Read(r.Context(), target, c.identity)
	switch {
	case errors.Is(err, catalog.ErrNotFound):
		writeError(w, http.StatusBadRequest, "bad_param", "target is not an entity you may read")
		return false
	case err != nil:
		unavailable(w, r, err)
		return false
	}
	c.cx.Target = t.Full
	return true
}

// disable sets disabled on the rows the user may not use for a field with
// requires, from one check of all of them, as the user. A row is the entity
// the catalog gave, so the check is asked of it in full, as the engine asks
// it. A permission check that cannot be answered disables every row, with
// text that says so: nothing is offered that was not checked, and the picker
// still answers.
func (c *pickerCall) disable(ctx context.Context, rows []map[string]any) {
	if c.field.Requires == "" || len(rows) == 0 {
		return
	}
	var (
		checked []map[string]any
		checks  []authz.Check
		err     error
	)
	for _, row := range rows {
		ref, _ := row["value"].(string)
		raw, e := c.cat.ReadFull(ctx, ref)
		if errors.Is(e, catalog.ErrNotFound) { // gone since it was listed
			row["disabled"] = picker.NotPermitted
			continue
		}
		if e != nil {
			err = e
			break
		}
		checked, checks = append(checked, row), append(checks, c.field.Check(ref, raw, c.cx))
	}
	var allow []bool
	if err == nil {
		allow, err = c.az.AllowedBatch(ctx, c.identity, checks)
	}
	if err != nil {
		slog.WarnContext(ctx, "cannot check who may use an entity for a field", "err", err)
		for _, row := range rows {
			row["disabled"] = picker.PermissionsUnavailable
		}
		return
	}
	for i, reason := range picker.Reasons(len(checks), allow, nil) {
		if reason != "" {
			checked[i]["disabled"] = reason
		}
	}
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// unavailable writes a catalog that cannot answer.
func unavailable(w http.ResponseWriter, r *http.Request, err error) {
	slog.WarnContext(r.Context(), "cannot ask the catalog", "err", err)
	writeError(w, http.StatusServiceUnavailable, "unavailable", "the catalog cannot be asked")
}

// handleSuggest serves picker.v1 suggestions: the entities the field's
// selector picks and q finds, as the catalog answers for the user, best
// first, a page at a time.
func (s *server) handleSuggest(w http.ResponseWriter, r *http.Request) {
	c, ok := s.readPickerCall(w, r, "suggest")
	if !ok {
		return
	}
	req, err := picker.ParseSuggest(r)
	if err != nil {
		picker.Reject(w, err)
		return
	}
	page, err := c.cat.QueryEntities(r.Context(), c.identity, catalog.Select{Selector: c.field.Match, Q: req.Q, Limit: req.Limit, Cursor: req.Cursor})
	if e := (*catalog.Error)(nil); errors.As(err, &e) && e.Status == http.StatusBadRequest && strings.Contains(e.Code, "cursor") {
		writeError(w, http.StatusBadRequest, "bad_param", "cursor is not one this picker gave for this search")
		return
	}
	if err != nil {
		unavailable(w, r, err)
		return
	}
	items := make([]map[string]any, 0, len(page.Items))
	for _, raw := range page.Items[:min(len(page.Items), req.Limit)] {
		if it, ok := suggestion(raw); ok {
			items = append(items, it)
		}
	}
	c.disable(r.Context(), items)
	out := map[string]any{"items": items}
	if page.NextCursor != "" {
		out["nextCursor"] = page.NextCursor
	}
	picker.WriteAnswer(w, out)
}

// handleLookup serves picker.v1 lookup: what suggest shows for each value,
// in order, from the entity as the user reads it. A value that is not an
// entity ref, that does not exist or that the user may not read is missing,
// all alike. As the contract has it, an entity the field's selector does not
// select is named all the same: the engine, which asks the catalog about
// each value, is what refuses it. A value the user may not use for a field
// with requires is named too, disabled, as in suggest, so a form that kept
// it shows why it will be refused.
func (s *server) handleLookup(w http.ResponseWriter, r *http.Request) {
	c, ok := s.readPickerCall(w, r, "lookup")
	if !ok {
		return
	}
	req, err := picker.ParseLookup(r)
	if err != nil {
		picker.Reject(w, err)
		return
	}
	values := req.Values
	one := c.field
	one.Multiple, one.MaxItems = false, 1
	items := make([]map[string]any, len(values))
	var found []map[string]any
	for i, v := range values {
		items[i] = map[string]any{"value": v, "missing": true}
		refs, problem := one.Refs(v)
		if problem != "" || len(refs) != 1 {
			continue
		}
		e, err := c.cat.Read(r.Context(), refs[0], c.identity)
		if errors.Is(err, catalog.ErrNotFound) {
			continue
		}
		if err != nil {
			unavailable(w, r, err)
			return
		}
		if it, ok := suggestion(e.AsUser); ok {
			items[i] = it
			found = append(found, it)
		}
	}
	c.disable(r.Context(), found)
	picker.WriteAnswer(w, map[string]any{"items": items})
}

// suggestion is the picker's answer for an entity as the catalog gave it for
// the user: its full ref, named by its profile's display name, title or
// name, its kind as the group, its lifecycle as a badge, and what it is
// related to as detail. The catalog's JSON has neither the entity's tier
// nor its problems, so the row has no badge for the tier and no count, and
// it has no link: the plugin does not know where the catalog's pages are.
func suggestion(raw json.RawMessage) (map[string]any, bool) {
	ref, ok := workflowfields.EntityRef(raw)
	if !ok {
		return nil, false
	}
	var e struct {
		APIVersion string `json:"apiVersion"`
		Kind       string `json:"kind"`
		Metadata   struct {
			Name        string `json:"name"`
			Title       string `json:"title"`
			Description string `json:"description"`
		} `json:"metadata"`
		Spec struct {
			Lifecycle string `json:"lifecycle"`
			Profile   struct {
				DisplayName string `json:"displayName"`
			} `json:"profile"`
		} `json:"spec"`
		Relations []struct {
			Type      string `json:"type"`
			TargetRef string `json:"targetRef"`
		} `json:"relations"`
	}
	if json.Unmarshal(raw, &e) != nil {
		return nil, false
	}
	label := cmp.Or(e.Spec.Profile.DisplayName, e.Metadata.Title, e.Metadata.Name)
	group := e.Kind
	if _, g, ok := strings.Cut(entitymatch.KindRef(e.APIVersion, e.Kind), "."); ok {
		group += " (" + g + ")"
	}
	out := map[string]any{"value": ref, "label": truncate(label, 128), "group": truncate(group, 64)}
	if label != ref {
		out["description"] = truncate(ref, 256)
	}
	if l := e.Spec.Lifecycle; l != "" {
		tone := map[string]string{"production": "ok", "experimental": "warn", "deprecated": "danger"}[strings.ToLower(l)]
		out["badges"] = []map[string]string{{"label": truncate(l, 32), "tone": cmp.Or(tone, "neutral")}}
	}
	var detail []map[string]string
	add := func(label, value string) {
		if value != "" {
			detail = append(detail, map[string]string{"label": label, "value": truncate(value, 256)})
		}
	}
	related := func(typ, prefix string) string {
		for _, rel := range e.Relations {
			if rel.Type == typ && strings.HasPrefix(rel.TargetRef, prefix) {
				return rel.TargetRef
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
	return out, true
}

func truncate(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n-1]) + "…"
	}
	return s
}
