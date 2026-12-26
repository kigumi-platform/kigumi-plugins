package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"strings"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/authz"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/workflowfields"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/workflowruns"
)

const maxActionBody = 4 << 10

// actions are what a user may do to a run: the Dagu call that does each; the
// permission each needs is workflowruns.Permission's. An action that has no
// call here is one this engine does not offer.
var actions = map[string]struct {
	method string
	path   string // after /api/v1/dag-runs/<dag>/<id>
	body   func(req actionRequest, id string) any
}{
	workflowruns.ActionStop:   {http.MethodPost, "/stop", nil},
	workflowruns.ActionCancel: {http.MethodGet, "/dequeue", nil}, // a queued run
	workflowruns.ActionRetry:  {http.MethodPost, "/retry", func(_ actionRequest, id string) any { return map[string]string{"dagRunId": id} }},
	// Dagu's reschedule: a new run with the same parameters, of the DAG as
	// it was for that run, or as its file is now.
	workflowruns.ActionRerun:  {http.MethodPost, "/reschedule", func(req actionRequest, _ string) any { return map[string]bool{"useCurrentDagFile": req.Current} }},
	workflowruns.ActionDelete: {http.MethodDelete, "", nil},
}

// actionRequest is the body of runAction.
type actionRequest struct {
	Entity  string `json:"entity"`
	Action  string `json:"action"`
	Current bool   `json:"current"`
}

// handleRunAction serves runAction: stop, cancel (a queued run), retry,
// rerun (a new run with the same parameters, of the current DAG file with
// current) or delete one of the entity's runs. It answers the run as it is
// now, the new run for a rerun, or 204 for delete.
func (s *server) handleRunAction(w http.ResponseWriter, r *http.Request) {
	c, identity, ok := s.caller(w, r)
	if !ok {
		return
	}
	dag, id, ok := runOf(w, r)
	if !ok {
		return
	}
	var req actionRequest
	dec := json.NewDecoder(io.LimitReader(r.Body, maxActionBody))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil || dec.More() {
		writeError(w, http.StatusBadRequest, "bad_request", "the body must be {entity, action, current}")
		return
	}
	perm, known := workflowruns.Permission(req.Action)
	if !known {
		writeError(w, http.StatusBadRequest, "bad_action", "action must be stop, cancel, retry, rerun or delete")
		return
	}
	act, offeredHere := actions[req.Action]
	if !offeredHere {
		writeError(w, http.StatusUnprocessableEntity, "not_offered", "this engine does not "+req.Action+" runs")
		return
	}
	sc, ok := s.openScope(w, r, c, identity, req.Entity)
	if !ok {
		return
	}
	// One check for what the answer says may be done next as well.
	perms, ok := s.permit(w, r, sc, perm, workflowruns.PermRunRead, workflowruns.PermRunStop, workflowruns.PermRunStart, workflowruns.PermRunDelete)
	if !ok {
		return
	}
	if !perms[perm] {
		writeError(w, http.StatusForbidden, "forbidden", "you don't have permission to "+req.Action+" this entity's workflow runs")
		return
	}
	run, ok := s.ownRun(w, r, sc, dag, id)
	if !ok {
		return
	}
	if !stateAllows(word(run.StatusLabel), req.Action) {
		writeError(w, http.StatusConflict, "state", "the run is "+run.StatusLabel+", which does not allow "+req.Action)
		return
	}
	// Again for this run, with its labels as context.labels, the entity it
	// is for as context.target, for a retry or rerun its entity fields as
	// context.fields, and every entity it touches as context.entities, so a
	// policy can tell a production run from others (a re-run of one
	// included). A Workflow is not what its runs are for, so it is neither.
	var (
		ents      workflowruns.Entities
		target    string
		targetRaw json.RawMessage // as the user reads it
	)
	if !sc.isWorkflow() {
		target, targetRaw = strings.ToLower(sc.ref), sc.raw
		ents.Add(target)
	}
	var fieldValues map[string]any
	// A retry or rerun starts the run again: its entity fields count as
	// they did when it started, read again as the user.
	if perm == workflowruns.PermRunStart {
		fields, err := s.recheckFields(r.Context(), c, identity, targetRaw, labelMap(run.Labels), dag, id)
		var ef *errFields
		switch {
		case errors.As(err, &ef):
			writeError(w, ef.code, "fields_unresolved", ef.msg)
			return
		case errors.Is(err, authz.ErrUnavailable):
			slog.WarnContext(r.Context(), "permission check failed", "err", err)
			writeError(w, http.StatusServiceUnavailable, "permission_unavailable", "permissions cannot be checked")
			return
		case err != nil:
			slog.WarnContext(r.Context(), "cannot check the run's fields", "dag", dag, "run", id, "err", err)
			writeError(w, http.StatusServiceUnavailable, "upstream_error", "the run's fields cannot be checked")
			return
		}
		for _, ref := range fields.Refs {
			ents.Add(ref)
		}
		fieldValues = fields.Context
	}
	cx := workflowruns.Context(run.Labels, target, &ents, fieldValues)
	if perm == workflowruns.PermRunStart {
		cx["trigger"] = req.Action // retry or rerun, as workflow.v1 says
	}
	may, err := s.authz.Allowed(r.Context(), identity, authzCheck(sc, perm, cx))
	switch {
	case err != nil:
		slog.WarnContext(r.Context(), "permission check failed", "err", err)
		writeError(w, http.StatusServiceUnavailable, "permission_unavailable", "permissions cannot be checked")
		return
	case !may:
		writeError(w, http.StatusForbidden, "forbidden", "a policy forbids this action on this run")
		return
	}

	if perm == workflowruns.PermRunStart && !s.secretsHold(w, r, c, identity, labelMap(run.Labels), dag, id) {
		return
	}

	var body io.Reader
	if act.body != nil {
		b, _ := json.Marshal(act.body(req, id)) // a map of strings or bools
		body = bytes.NewReader(b)
	}
	resp, err := s.daguCall(r.Context(), c, act.method, runPath(dag, id)+act.path, "application/json", body)
	if err != nil {
		slog.WarnContext(r.Context(), "Dagu action failed", "dag", dag, "action", req.Action, "err", err)
		writeError(w, http.StatusServiceUnavailable, "dagu_error", err.Error())
		return
	}
	defer resp.Body.Close()
	answer, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	switch status := resp.StatusCode; {
	case status >= 200 && status < 300:
	case status == http.StatusBadRequest || status == http.StatusConflict || status == http.StatusNotFound:
		// The run's state does not allow it (already finished, still running).
		var msg struct {
			Message string `json:"message"`
		}
		json.Unmarshal(answer, &msg)
		writeError(w, http.StatusConflict, "dagu_refused", "Dagu: "+clip(msg.Message, 300))
		return
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		slog.WarnContext(r.Context(), "Dagu refused the plugin's key", "status", status)
		writeError(w, http.StatusServiceUnavailable, "dagu_error", "Dagu refused the plugin's key")
		return
	default:
		slog.WarnContext(r.Context(), "Dagu action failed", "dag", dag, "action", req.Action, "status", status)
		writeError(w, http.StatusServiceUnavailable, "dagu_error", "Dagu answered "+http.StatusText(status))
		return
	}
	slog.InfoContext(r.Context(), "Dagu run action done", "entity", sc.ref, "dag", dag, "run", id, "action", req.Action)
	if req.Action == workflowruns.ActionDelete {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	// The run as it is now. A rerun is a new run when Dagu says so.
	now, newID := run, id
	if req.Action == workflowruns.ActionRerun {
		var made struct {
			DAGRunID string `json:"dagRunId"`
		}
		if json.Unmarshal(answer, &made) == nil && partRE.MatchString(made.DAGRunID) {
			newID = made.DAGRunID
		}
	}
	found := false
	if q, has, err := s.runQuery(r.Context(), sc); err == nil && has {
		var fresh *dagRun
		if fresh, found, err = s.daguHasRun(r.Context(), c, q, dag, newID); err == nil && found {
			now = fresh
		}
	}
	// Dagu queues a rerun before its lists have it: the answer is the new
	// run as queued, with the labels it takes from the one it reruns.
	if !found && newID != id {
		now = &dagRun{Name: dag, DAGRunID: newID, StatusLabel: "queued", TriggerType: "rerun", Labels: run.Labels}
	}
	info, ok := s.info(r.Context(), c, now, perms)
	if !ok {
		writeError(w, http.StatusServiceUnavailable, "dagu_error", "malformed answer from Dagu")
		return
	}
	s.kickRuns()
	writeJSON(w, http.StatusOK, info)
}

// errFields is a retry or rerun whose entity fields cannot be checked again;
// its message says why, for the user.
type errFields struct {
	code int
	msg  string
}

func (e *errFields) Error() string { return e.msg }

// recheckFields resolves again, as the user, the entity fields of a run this
// plugin started, from the Workflow its label names and the values the run
// kept, so retrying or rerunning it is checked against the same entities as
// starting it was, as they are now. A run without the label has none. It
// fails closed: a Workflow the user cannot read, values that cannot be read
// back, or entities that no longer resolve refuse the action, and so does a
// permission check that cannot be answered. A field with requires is checked
// again too, with the Workflow and target, the entity acted on, nil for a
// Workflow's own run.
func (s *server) recheckFields(ctx context.Context, c *config, identity string, target json.RawMessage, labels map[string]string, dag, id string) (*workflowfields.Resolved, error) {
	wf, ok := labels[workflowLabel]
	if !ok {
		return &workflowfields.Resolved{}, nil
	}
	ns, name, ok := strings.Cut(wf, "/")
	if !ok || !nameRE.MatchString(ns) || !nameRE.MatchString(name) {
		return nil, &errFields{http.StatusConflict, "the run's " + workflowLabel + " label is not namespace/name"}
	}
	e, wfRaw, code, err := s.entity(ctx, identity, ns, name)
	switch {
	case code == http.StatusNotFound:
		return nil, &errFields{http.StatusForbidden, "you cannot read workflow:" + wf + ", which this run was started from, so its fields cannot be checked"}
	case err != nil:
		return nil, err
	}
	fields, err := workflowfields.Parse(e.Spec)
	var pickerFields map[string]workflowfields.PickerField
	if err == nil {
		pickerFields, err = workflowfields.ParsePickers(e.Spec)
	}
	if err != nil {
		return nil, &errFields{http.StatusConflict, "workflow:" + wf + ": " + err.Error()}
	}
	if len(fields) == 0 && len(pickerFields) == 0 {
		return &workflowfields.Resolved{}, nil
	}
	var raw struct {
		Details struct {
			Params string `json:"params"`
		} `json:"dagRunDetails"`
	}
	if err := s.daguRun(ctx, c, dag, id, &raw); err != nil {
		return nil, err
	}
	// The entity fields, and the other fields their where takes the value of,
	// which decide what an entity field may take.
	values := map[string]any{}
	read := func(name string) error {
		v, ok := runParam(raw.Details.Params, name)
		if !ok {
			return &errFields{http.StatusConflict, "cannot tell what the run gave " + name + ", so its entities cannot be checked again"}
		}
		values[name] = v
		return nil
	}
	need := map[string][]string{}
	for name, f := range fields {
		need[name] = f.DependsOn()
	}
	for name, f := range pickerFields {
		need[name] = f.Depends
	}
	for name, deps := range need {
		for _, n := range append([]string{name}, deps...) {
			if _, done := values[n]; done {
				continue
			}
			if err := read(n); err != nil {
				return nil, err
			}
		}
	}
	resolved, problems, err := workflowfields.Resolve(ctx, fields, values, &s.catalog, &s.authz, identity, workflowfields.Context{Workflow: wfRaw, Target: target})
	if err != nil {
		return nil, err
	}
	// A picker field's values, checked again with its picker as the user.
	_, pickerProblems, err := s.checkPickers(ctx, pickerFields, values, identity, target)
	if err != nil {
		return nil, err
	}
	maps.Copy(problems, pickerProblems)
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
// once: this plugin sends every entity field, even empty, and refs have no
// spaces, so a second is another value pretending, and nothing is trusted.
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
