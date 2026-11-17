package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/entitytemplate"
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
)

var runParams = []string{paramStartedBy, paramWorkflow, paramEntity, paramValues}

// formFields are the fields the user fills: all but the run params.
func formFields(fields []field) []field {
	return slices.DeleteFunc(slices.Clone(fields), func(f field) bool { return slices.Contains(runParams, f.Name) })
}

// addRunParams sets the run params the DAG declares in params, which holds
// the form's values.
func (s *server) addRunParams(c *call, fields []field, t *target, params map[string]any) {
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
	e   *entity
	raw json.RawMessage
}

// readTarget reads the entity ref names as the user. A malformed ref, or
// one the user cannot read, answers 422; a catalog that cannot answer 502.
func (s *server) readTarget(ctx context.Context, c *call, ref string) (*target, int, error) {
	ref = strings.ToLower(ref)
	kind, rest, ok := strings.Cut(ref, ":")
	ns, name, ok2 := strings.Cut(rest, "/")
	if !ok || !ok2 || !nameRE.MatchString(kind) || !nameRE.MatchString(ns) || !nameRE.MatchString(name) {
		return nil, http.StatusUnprocessableEntity, errors.New("no such entity")
	}
	var raw json.RawMessage
	path := "/_kigumi/cap/catalog.v1/entities/" + url.PathEscape(kind) + "/" + url.PathEscape(ns) + "/" + url.PathEscape(name)
	code, err := s.coreGet(ctx, c.identity, path, &raw)
	switch {
	case err != nil:
		return nil, http.StatusBadGateway, errors.New("the catalog cannot be reached")
	case code == http.StatusNotFound || code == http.StatusForbidden:
		return nil, http.StatusUnprocessableEntity, errors.New("no such entity")
	case code != http.StatusOK:
		return nil, http.StatusBadGateway, errors.New("the catalog answered with an error")
	}
	var e entity
	if err := json.Unmarshal(raw, &e); err != nil {
		return nil, http.StatusBadGateway, errors.New("malformed answer from the catalog")
	}
	return &target{ref, &e, raw}, 0, nil
}

// enforcePrefill holds values to the Workflow's spec.prefill for t: a field
// t has a value for must have that value, and takes it when left out. A
// field t has no value for, or whose template does not parse, stays free,
// as the workflows plugin leaves it. It answers what is wrong by field.
func enforcePrefill(wf *entity, t *target, fields []field, values map[string]any) map[string]string {
	problems := map[string]string{}
	templates, _ := wf.Spec["prefill"].(map[string]any)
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
			if formString(v) != want {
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
