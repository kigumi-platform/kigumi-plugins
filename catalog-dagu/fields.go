package main

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/workflowfields"
)

// workflowLabel is the label workflow-dagu gives a run it starts: the
// Workflow it was started from, as namespace/name.
const workflowLabel = "kigumi-workflow"

// errFields is a retry or rerun whose entity fields cannot be checked again;
// its message says why, for the user.
type errFields struct {
	code int
	msg  string
}

func (e *errFields) Error() string { return e.msg }

// runFields resolves again, as the user, the entity fields of a run
// workflow-dagu started, from the Workflow its label names and the values
// the run kept, so retrying or rerunning it is checked against the same
// entities as starting it was, as they are now. A run without the label
// has none. It fails closed: a Workflow the user cannot read, values that
// cannot be read back, or entities that no longer resolve refuse the
// action.
func (s *server) runFields(ctx context.Context, c *config, identity string, labels map[string]string, dag, id string) (*workflowfields.Resolved, error) {
	wf, ok := labels[workflowLabel]
	if !ok {
		return &workflowfields.Resolved{}, nil
	}
	m := refRE.FindStringSubmatch("workflow:" + wf)
	if m == nil {
		return nil, &errFields{http.StatusConflict, "the run's " + workflowLabel + " label is not namespace/name"}
	}
	e, _, code, err := s.entity(ctx, identity, "workflow", m[2], m[3])
	switch {
	case code == http.StatusNotFound:
		return nil, &errFields{http.StatusForbidden, "you cannot read workflow:" + wf + ", which this run was started from, so its fields cannot be checked"}
	case err != nil:
		return nil, err
	}
	fields, err := workflowfields.Parse(e.Spec)
	if err != nil {
		return nil, &errFields{http.StatusConflict, "workflow:" + wf + ": " + err.Error()}
	}
	if len(fields) == 0 {
		return &workflowfields.Resolved{}, nil
	}
	var raw struct {
		Details struct {
			Params string `json:"params"`
		} `json:"dagRunDetails"`
	}
	if err := s.daguGet(ctx, c, "/api/v1/dag-runs/"+url.PathEscape(dag)+"/"+url.PathEscape(id), &raw); err != nil {
		return nil, err
	}
	values := map[string]any{}
	for name := range fields {
		v, ok := runParam(raw.Details.Params, name)
		if !ok {
			return nil, &errFields{http.StatusConflict, "cannot tell what the run gave " + name + ", so its entities cannot be checked again"}
		}
		values[name] = v
	}
	resolved, problems, err := workflowfields.Resolve(ctx, fields, values, s.catalog(), identity)
	if err != nil {
		return nil, err
	}
	if len(problems) > 0 {
		names := make([]string, 0, len(problems))
		for n := range problems {
			names = append(names, n)
		}
		slices.Sort(names)
		var b strings.Builder
		for _, n := range names {
			fmt.Fprintf(&b, "; %s: %s", n, problems[n])
		}
		return nil, &errFields{http.StatusConflict, "the run's fields no longer resolve" + b.String()}
	}
	return resolved, nil
}

// runParam reads a param from Dagu's params of a run, NAME=value pairs
// joined by spaces, values unquoted. A value with a space could hold
// " NAME=..." itself, so it is read only when NAME= starts a pair exactly
// once: workflow-dagu sends every entity field, even empty, and refs have
// no spaces, so a second is another value pretending, and nothing is
// trusted.
func runParam(params, name string) (string, bool) {
	key := name + "="
	at, n := -1, 0
	for i := 0; i+len(key) <= len(params); i++ {
		if (i == 0 || params[i-1] == ' ') && strings.HasPrefix(params[i:], key) {
			at, n = i+len(key), n+1
		}
	}
	if n != 1 {
		return "", false
	}
	v, _, _ := strings.Cut(params[at:], " ")
	return v, true
}
