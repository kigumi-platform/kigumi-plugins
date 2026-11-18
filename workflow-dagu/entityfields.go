package main

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"slices"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/workflowfields"
)

// runFields is what a run's entity fields resolved to.
type runFields struct {
	*workflowfields.Resolved
	names []string
}

// send sets every entity field in params, "" when empty, so the run's
// params name each exactly once, which catalog-dagu relies on to read
// them back for a retry or rerun.
func (f *runFields) send(params map[string]any) {
	for _, name := range f.names {
		params[name] = f.Values[name]
	}
}

// resolveFields resolves the Workflow's entity fields (spec.fields) in
// values as the user, as workflow.v1 asks, and puts their full refs in
// values, so the DAG's own checks then apply to what is sent. A field left
// out takes its default first, so the run never gets an entity that was
// not checked. It writes the error when it cannot.
func (s *server) resolveFields(w http.ResponseWriter, ctx context.Context, c *call, fields []field, values map[string]any) (*runFields, bool) {
	entityFields, err := workflowfields.Parse(c.entity.Spec)
	if err == nil {
		err = checkEntityFields(entityFields, fields)
	}
	if err != nil {
		writeError(w, http.StatusUnprocessableEntity, "bad_fields", err.Error())
		return nil, false
	}
	out := &runFields{}
	for name := range entityFields {
		out.names = append(out.names, name)
		f := fields[slices.IndexFunc(fields, func(f field) bool { return f.Name == name })]
		if v := values[name]; (v == nil || v == "") && f.Default != nil {
			values[name] = fmt.Sprint(f.Default)
		}
	}
	resolved, problems, err := workflowfields.Resolve(ctx, entityFields, values, &s.catalog, c.identity)
	if err != nil {
		slog.WarnContext(ctx, "cannot read entity fields", "err", err)
		writeError(w, http.StatusBadGateway, "upstream_error", "the catalog cannot be reached")
		return nil, false
	}
	if len(problems) > 0 {
		writeInvalid(w, "some values do not fit the workflow", problems)
		return nil, false
	}
	for name, v := range resolved.Values {
		values[name] = v
	}
	out.Resolved = resolved
	return out, true
}

// checkEntityFields reports an entity field the DAG has no text param for:
// the Workflow names a field its DAG does not take.
func checkEntityFields(entityFields map[string]workflowfields.Field, fields []field) error {
	for name := range entityFields {
		i := slices.IndexFunc(fields, func(f field) bool { return f.Name == name })
		switch {
		case i < 0:
			return fmt.Errorf("spec.fields.%s: the DAG has no param %s", name, name)
		case fields[i].Type != "" && fields[i].Type != "string":
			return fmt.Errorf("spec.fields.%s: the DAG's param %s is %s, not text", name, name, fields[i].Type)
		}
	}
	return nil
}
