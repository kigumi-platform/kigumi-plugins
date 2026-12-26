package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"strings"
	"unicode"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/authz"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/entitytemplate"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/workflowfields"
)

// runFields is what a run's entity fields resolved to.
type runFields struct {
	*workflowfields.Resolved
	names []string
}

// send sets every entity field in params, "" when empty, so the run's
// params name each exactly once, which a retry or rerun relies on to read
// them back.
func (f *runFields) send(params map[string]any) {
	for _, name := range f.names {
		params[name] = f.Values[name]
	}
}

// resolveFields resolves the Workflow's entity fields (spec.fields) in
// values as the user, as workflow.v1 asks, and puts their full refs in
// values, so the DAG's own checks then apply to what is sent. A field left
// out takes its default first, so the run never gets an entity that was
// not checked. A field with requires is checked too, as the user, with the
// Workflow and the target t, nil when there is none. Its picker fields are
// checked as the user with their pickers (checkPickers). It writes the
// error when it cannot.
func (s *server) resolveFields(w http.ResponseWriter, ctx context.Context, c *call, t *target, fields []field, values map[string]any) (*runFields, bool) {
	entityFields, err := workflowfields.Parse(c.entity.Spec)
	var pickerFields map[string]workflowfields.PickerField
	if err == nil {
		pickerFields, err = workflowfields.ParsePickers(c.entity.Spec)
	}
	if err == nil {
		err = checkEntityFields(entityFields, pickerFields, fields)
	}
	if err != nil {
		writeError(w, http.StatusUnprocessableEntity, "bad_fields", err.Error())
		return nil, false
	}
	out := &runFields{}
	for _, name := range append(slices.Collect(maps.Keys(entityFields)), slices.Collect(maps.Keys(pickerFields))...) {
		out.names = append(out.names, name)
		f := fields[slices.IndexFunc(fields, func(f field) bool { return f.Name == name })]
		if v := values[name]; (v == nil || v == "") && f.Default != nil {
			values[name] = fmt.Sprint(f.Default)
		}
	}
	slices.Sort(out.names)
	cx := workflowfields.Context{Workflow: c.raw}
	if t != nil {
		cx.Target = t.raw
	}
	resolved, problems, err := workflowfields.Resolve(ctx, entityFields, values, &s.catalog, &s.authz, c.identity, cx)
	if errors.Is(err, authz.ErrUnavailable) {
		slog.WarnContext(ctx, "permission check failed", "err", err)
		writeError(w, http.StatusServiceUnavailable, "permission_unavailable", "permissions cannot be checked")
		return nil, false
	}
	if err != nil {
		slog.WarnContext(ctx, "cannot read entity fields", "err", err)
		writeError(w, http.StatusServiceUnavailable, "upstream_error", "the catalog is unreachable")
		return nil, false
	}
	var targetRaw json.RawMessage
	if t != nil {
		targetRaw = t.raw
	}
	picked, pickerProblems, err := s.checkPickers(ctx, pickerFields, values, c.identity, targetRaw)
	if err != nil {
		slog.WarnContext(ctx, "cannot check picker fields", "err", err)
		writeError(w, http.StatusServiceUnavailable, "upstream_error", "a field's values can't be checked right now: "+err.Error())
		return nil, false
	}
	maps.Copy(problems, pickerProblems)
	if len(problems) > 0 {
		writeInvalid(w, "some values do not fit the workflow", problems)
		return nil, false
	}
	maps.Copy(resolved.Values, picked)
	for name, v := range resolved.Values {
		values[name] = v
	}
	out.Resolved = resolved
	return out, true
}

// checkPickers checks the values of the Workflow's picker fields as the
// person identity is, each with its picker (workflowfields.ResolvePickers),
// the parameters filled from target, the entity the run is for (nil for
// none). A value with a space is refused: Dagu gives a run's params back
// unquoted, so a retry could not read it back exactly to check it again.
func (s *server) checkPickers(ctx context.Context, fields map[string]workflowfields.PickerField, values map[string]any, identity string, target json.RawMessage) (map[string]string, map[string]string, error) {
	if len(fields) == 0 {
		return map[string]string{}, map[string]string{}, nil
	}
	space := map[string]string{}
	for name, f := range fields {
		vals, _ := f.Values(values[name])
		if slices.ContainsFunc(vals, func(v string) bool { return strings.ContainsFunc(v, unicode.IsSpace) }) {
			space[name] = "values with spaces can't be sent to Dagu"
		}
	}
	var t *entitytemplate.Entity
	if len(target) > 0 {
		t = &entitytemplate.Entity{}
		if err := json.Unmarshal(target, t); err != nil {
			return nil, nil, fmt.Errorf("the entity the run is for: %w", err)
		}
	}
	picked, problems, err := workflowfields.ResolvePickers(ctx, fields, values, &s.pickers, identity, t)
	if err != nil {
		return nil, nil, err
	}
	for name, p := range space {
		problems[name] = p
		delete(picked, name)
	}
	return picked, problems, nil
}

// checkEntityFields reports an entity or picker field the DAG has no text
// param for: the Workflow names a field its DAG does not take. A picker's
// depends must name params of the DAG too, or the picker could not be
// given them.
func checkEntityFields(entityFields map[string]workflowfields.Field, pickerFields map[string]workflowfields.PickerField, fields []field) error {
	has := func(name string) int { return slices.IndexFunc(fields, func(f field) bool { return f.Name == name }) }
	names := append(slices.Sorted(maps.Keys(entityFields)), slices.Sorted(maps.Keys(pickerFields))...)
	for _, name := range names {
		i := has(name)
		switch {
		case i < 0:
			return fmt.Errorf("spec.fields.%s: the DAG has no param %s", name, name)
		case fields[i].Type != "" && fields[i].Type != "string":
			return fmt.Errorf("spec.fields.%s: the DAG's param %s is %s, not text", name, name, fields[i].Type)
		}
		for _, d := range pickerFields[name].Depends {
			if has(d) < 0 {
				return fmt.Errorf("spec.fields.%s.picker.depends: the DAG has no param %s", name, d)
			}
		}
	}
	return nil
}
