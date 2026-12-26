package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/catalog"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/entitytemplate"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/logs"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/workflowfields"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/workflowsecrets"
)

// A DAG may declare params with these names to be told about its run, such
// as a template that writes who created an entity into it. The plugin fills
// them, whatever the form sent, and they are never fields of the form. Dagu
// refuses params a DAG does not declare, so only those it declares are
// sent; one that does not apply is "".
const (
	paramStartedBy = "KIGUMI_STARTED_BY" // the user who started the run, as a user ref
	paramWorkflow  = "KIGUMI_WORKFLOW"   // the Workflow entity, as a ref
	paramEntity    = "KIGUMI_ENTITY"     // the entity it was started from, which the user may read
	paramValues    = "KIGUMI_VALUES"     // the form's values, defaults included, as a JSON object
	// paramTrace is the W3C traceparent of the request that started the
	// run, under OpenTelemetry's name for a trace carried in the
	// environment, so a step's OpenTelemetry-aware tool joins its trace.
	paramTrace = "TRACEPARENT"
	// paramSecrets is where the Workflow's spec.secrets are kept, as one
	// JSON object by name, {} for none; never a value.
	paramSecrets = workflowsecrets.Param
)

var runParams = []string{paramStartedBy, paramWorkflow, paramEntity, paramValues, paramTrigger, paramTrace, paramSecrets}

// formFields are the fields the user fills: all but the run params.
func formFields(fields []field) []field {
	return slices.DeleteFunc(slices.Clone(fields), func(f field) bool { return slices.Contains(runParams, f.Name) })
}

// addRunParams sets the run params the DAG declares in params, which holds
// the form's values; ctx is the request's that starts the run.
func (s *server) addRunParams(ctx context.Context, c *call, fields []field, t *target, params map[string]any) {
	values := formValues(formFields(fields), params)
	for _, f := range fields {
		switch f.Name {
		case paramStartedBy:
			params[f.Name] = subject(c.identity)
		case paramWorkflow:
			params[f.Name] = "workflow:" + namespace(c.entity) + "/" + c.entity.Metadata.Name
		case paramEntity:
			params[f.Name] = ""
			if t != nil {
				params[f.Name] = t.ref
			}
		case paramValues:
			params[f.Name] = values
		case paramTrace:
			params[f.Name] = logs.TraceParent(ctx)
		}
	}
}

// formValues answers every form field's value, or its default when the form
// left it out, as a JSON object with the types the form gave them, so a
// template can take them all without the DAG naming each.
func formValues(fields []field, params map[string]any) string {
	out := map[string]any{}
	for _, f := range fields {
		if v, given := params[f.Name]; given {
			out[f.Name] = v
		} else if f.Default != nil {
			out[f.Name] = f.Default
		}
	}
	b, _ := json.Marshal(out) // values decoded from JSON always encode
	return string(b)
}

// target is the entity a run is started for, read as the user: its ref,
// lowercased, and the catalog's answer.
type target struct {
	ref string
	e   *entity         // as the user reads it
	raw json.RawMessage // as the user reads it
}

// readTarget reads the entity ref names for the user, as they read it, for
// the prefill; a permission check names it by ref. A malformed ref,
// or one the user cannot read, answers 422; a catalog that cannot answer
// 502.
func (s *server) readTarget(ctx context.Context, c *call, ref string) (*target, int, error) {
	ref = strings.ToLower(ref)
	kind, rest, ok := strings.Cut(ref, ":")
	ns, name, ok2 := strings.Cut(rest, "/")
	if !ok || !ok2 || !nameRE.MatchString(kind) || !nameRE.MatchString(ns) || !nameRE.MatchString(name) {
		return nil, http.StatusUnprocessableEntity, errors.New("no such entity")
	}
	raw, err := s.catalog.ReadAs(ctx, ref, c.identity)
	switch {
	case errors.Is(err, catalog.ErrNotFound):
		return nil, http.StatusUnprocessableEntity, errors.New("no such entity")
	case err != nil:
		slog.WarnContext(ctx, "cannot read an entity", "err", err)
		return nil, http.StatusServiceUnavailable, errors.New("the catalog is unreachable")
	}
	var e entity
	if err := json.Unmarshal(raw, &e); err != nil {
		return nil, http.StatusServiceUnavailable, errors.New("malformed answer from the catalog")
	}
	return &target{ref, &e, raw}, 0, nil
}

// enforcePrefill holds values to the Workflow's spec.prefill for t: a field
// t has a value for must have that value, and takes it when left out. A
// field t has no value for, or whose template does not parse, stays free,
// as the workflows plugin leaves it. An entity field's value is held to it
// as refs, so a short ref of the same entity is the same value. It answers
// what is wrong by field.
func enforcePrefill(wf *entity, t *target, fields []field, values map[string]any) map[string]string {
	problems := map[string]string{}
	templates, _ := wf.Spec["prefill"].(map[string]any)
	entityFields, _ := workflowfields.Parse(wf.Spec)
	for name, src := range templates {
		str, ok := src.(string)
		if !ok {
			continue
		}
		tmpl, err := entitytemplate.Parse(str)
		if err != nil {
			continue
		}
		want, ok := tmpl.Expand(&t.e.Entity, nil)
		if !ok {
			continue
		}
		if v := values[name]; v != nil && v != "" {
			if !samePrefill(entityFields, name, formString(v), want) {
				problems[name] = fmt.Sprintf("must be %q, from %s", want, t.ref)
			}
			continue
		}
		if i := slices.IndexFunc(fields, func(f field) bool { return f.Name == name }); i >= 0 {
			values[name] = typed(fields[i], want)
		}
	}
	return problems
}

// samePrefill is whether got is the value want of the field name: the same
// refs for an entity field, in any order, else the same text.
func samePrefill(entityFields map[string]workflowfields.Field, name, got, want string) bool {
	f, ok := entityFields[name]
	if !ok {
		return got == want
	}
	a, problem := f.Refs(got)
	b, wantProblem := f.Refs(want)
	if problem != "" || wantProblem != "" {
		return got == want
	}
	slices.Sort(a)
	slices.Sort(b)
	return slices.Equal(a, b)
}

// formString is a form value as text, as a template would write it.
func formString(v any) string {
	switch v := v.(type) {
	case string:
		return v
	case float64:
		return strconv.FormatFloat(v, 'f', -1, 64)
	}
	return fmt.Sprint(v)
}

// typed is s as f's type takes it, or s when it does not read as one, for
// validate to refuse.
func typed(f field, s string) any {
	switch f.Type {
	case "integer", "number":
		if n, err := strconv.ParseFloat(s, 64); err == nil {
			return n
		}
	case "boolean":
		if b, err := strconv.ParseBool(s); err == nil {
			return b
		}
	}
	return s
}
