package main

import (
	"context"
	"net/http"
	"net/url"
	"slices"
	"strings"
)

// A DAG may declare params with these names to be told about its run, such
// as a template that writes who created an entity into it. The plugin fills
// them, whatever the form sent, and they are never fields of the form. Dagu
// refuses params a DAG does not declare, so only those it declares are
// sent; one that does not apply is "".
const (
	paramStartedBy = "KIGUMI_STARTED_BY" // the user who started the run, as a user ref
	paramWorkflow  = "KIGUMI_WORKFLOW"   // the Workflow entity, as a ref
	paramEntity    = "KIGUMI_ENTITY"     // the entity it was started from, when the user may read it
)

var runParams = []string{paramStartedBy, paramWorkflow, paramEntity}

// formFields are the fields the user fills: all but the run params.
func formFields(fields []field) []field {
	return slices.DeleteFunc(slices.Clone(fields), func(f field) bool { return slices.Contains(runParams, f.Name) })
}

// addRunParams sets the run params the DAG declares in params.
func (s *server) addRunParams(ctx context.Context, c *call, fields []field, entityRef string, params map[string]any) {
	for _, f := range fields {
		switch f.Name {
		case paramStartedBy:
			params[f.Name] = subject(c.identity)
		case paramWorkflow:
			params[f.Name] = "workflow:" + namespace(c.entity) + "/" + c.entity.Metadata.Name
		case paramEntity:
			params[f.Name] = s.readableRef(ctx, c, entityRef)
		}
	}
}

// readableRef answers ref, lowercased, when it names an entity the user may
// read, else "": the run is told only of entities its starter could see.
func (s *server) readableRef(ctx context.Context, c *call, ref string) string {
	ref = strings.ToLower(ref)
	kind, rest, ok := strings.Cut(ref, ":")
	ns, name, ok2 := strings.Cut(rest, "/")
	if !ok || !ok2 || !nameRE.MatchString(kind) || !nameRE.MatchString(ns) || !nameRE.MatchString(name) {
		return ""
	}
	var e entity
	path := "/_kigumi/cap/catalog.v1/entities/" + url.PathEscape(kind) + "/" + url.PathEscape(ns) + "/" + url.PathEscape(name)
	if code, err := s.coreGet(ctx, c.identity, path, &e); err != nil || code != http.StatusOK {
		return ""
	}
	return ref
}
