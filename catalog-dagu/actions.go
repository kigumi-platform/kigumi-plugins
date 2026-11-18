package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/authz"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/workflowruns"
)

const (
	permRunStart  = workflowruns.PermRunStart
	permRunStop   = workflowruns.PermRunStop
	permRunDelete = workflowruns.PermRunDelete

	maxActionBody = 4 << 10
)

var (
	// dagRE and runIDRE bound what is put in Dagu's paths; both are
	// path-escaped as well.
	dagRE   = regexp.MustCompile(`^[^/\x00-\x1f\x7f]{1,255}$`)
	runIDRE = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,128}$`)
)

// actions are what a user may do to a run: the Dagu call that does each;
// the permission each needs is workflowruns.Permission's.
var actions = map[string]struct {
	method string
	path   string // after /api/v1/dag-runs/<dag>/<id>
	body   func(req actionRequest) any
}{
	workflowruns.ActionStop:   {http.MethodPost, "/stop", nil},
	workflowruns.ActionCancel: {http.MethodGet, "/dequeue", nil}, // a queued run
	workflowruns.ActionRetry:  {http.MethodPost, "/retry", func(req actionRequest) any { return map[string]string{"dagRunId": req.ID} }},
	// Dagu's reschedule: a new run with the same parameters, of the DAG as
	// it was for that run, or as its file is now.
	workflowruns.ActionRerun: {http.MethodPost, "/reschedule", func(req actionRequest) any {
		return map[string]bool{"useCurrentDagFile": req.Current}
	}},
	workflowruns.ActionDelete: {http.MethodDelete, "", nil},
}

// allowed is what the signed-in user may do to an entity's runs, for the
// elements to show only the actions that work.
type allowed struct {
	Start  bool `json:"start"`
	Stop   bool `json:"stop"`
	Delete bool `json:"delete"`
}

// handlePermissions serves GET /api<mount>/permissions?ref=: what the user
// may do to the entity's runs. Nothing without an actions token.
func (s *server) handlePermissions(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", "GET")
		writeError(w, http.StatusMethodNotAllowed, "method_not_allowed", "use GET")
		return
	}
	st, identity, ok := s.begin(w, r)
	if !ok {
		return
	}
	m := refRE.FindStringSubmatch(r.URL.Query().Get("ref"))
	if m == nil {
		writeError(w, http.StatusBadRequest, "bad_ref", "ref must be kind:namespace/name")
		return
	}
	_, raw, code, err := s.entity(r.Context(), identity, m[1], m[2], m[3])
	if err != nil {
		writeError(w, code, errorCode(code), err.Error())
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	if st.cfg.ActionsTokenFile == "" {
		writeJSON(w, http.StatusOK, allowed{})
		return
	}
	res := &authz.Resource{Type: "catalog-entity", Ref: m[0], Attributes: raw}
	perms := []string{permRunStart, permRunStop, permRunDelete}
	checks := make([]authz.Check, len(perms))
	for i, p := range perms {
		checks[i] = authz.Check{Permission: p, Resource: res}
	}
	allow, enforced, err := s.authz.Authorize(r.Context(), identity, checks)
	switch {
	case err != nil:
		slog.WarnContext(r.Context(), "permission check failed", "err", err)
		writeError(w, http.StatusServiceUnavailable, "permission_unavailable", "permissions cannot be checked")
	case !enforced:
		writeJSON(w, http.StatusOK, allowed{true, true, true})
	default:
		writeJSON(w, http.StatusOK, allowed{allow[0], allow[1], allow[2]})
	}
}

// handleAction serves POST /api<mount>/actions with
// {"ref", "dag", "id", "action", "current"}: stop, cancel (a queued run),
// retry, rerun (a new run with the same parameters, of the current DAG file
// with current) or delete one of the entity's runs.
// The run must be one the entity's labels select, so a permission on one
// entity never reaches another's runs.
func (s *server) handleAction(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		writeError(w, http.StatusMethodNotAllowed, "method_not_allowed", "use POST")
		return
	}
	st, identity, ok := s.begin(w, r)
	if !ok {
		return
	}
	var req actionRequest
	dec := json.NewDecoder(io.LimitReader(r.Body, maxActionBody))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "the body must be {ref, dag, id, action, current}")
		return
	}
	act, known := actions[req.Action]
	perm, permitted := workflowruns.Permission(req.Action)
	known = known && permitted
	m := refRE.FindStringSubmatch(req.Ref)
	switch {
	case !known:
		writeError(w, http.StatusBadRequest, "bad_action", "action must be stop, cancel, retry, rerun or delete")
		return
	case m == nil:
		writeError(w, http.StatusBadRequest, "bad_ref", "ref must be kind:namespace/name")
		return
	case req.Current && req.Action != "rerun":
		writeError(w, http.StatusBadRequest, "bad_request", "current is for rerun only")
		return
	case !dagRE.MatchString(req.DAG) || !runIDRE.MatchString(req.ID):
		writeError(w, http.StatusBadRequest, "bad_run", "malformed workflow name or run id")
		return
	case st.cfg.ActionsTokenFile == "":
		writeError(w, http.StatusForbidden, "actions_off", "run actions are not configured (actionsTokenFile)")
		return
	}
	e, raw, code, err := s.entity(r.Context(), identity, m[1], m[2], m[3])
	if err != nil {
		writeError(w, code, errorCode(code), err.Error())
		return
	}
	res := &authz.Resource{Type: "catalog-entity", Ref: m[0], Attributes: raw}
	may, err := s.authz.Allowed(r.Context(), identity, authz.Check{Permission: perm, Resource: res})
	switch {
	case err != nil:
		slog.WarnContext(r.Context(), "permission check failed", "err", err)
		writeError(w, http.StatusServiceUnavailable, "permission_unavailable", "permissions cannot be checked")
		return
	case !may:
		writeError(w, http.StatusForbidden, "forbidden", "you may not "+req.Action+" this entity's workflow runs")
		return
	}
	sel, ok, err := selector(st.cfg.labelsOf(e), e)
	if err != nil {
		writeError(w, http.StatusUnprocessableEntity, "bad_label", err.Error())
		return
	}
	var labels []string
	if ok {
		labels, ok, err = s.daguHasRun(r.Context(), st.cfg, sel, req.DAG, req.ID)
		if err != nil {
			slog.WarnContext(r.Context(), "cannot look up the Dagu run", "dag", req.DAG, "err", err)
			writeError(w, http.StatusBadGateway, "dagu_error", err.Error())
			return
		}
	}
	if !ok {
		writeError(w, http.StatusNotFound, "not_found", "no such run of this entity")
		return
	}
	// Again for this run, with its labels as context.labels, the entity it
	// is for as context.target, for a retry or rerun its entity fields as
	// context.fields, and every entity it touches as context.entities, so
	// a policy can tell a production run from others (a re-run of one
	// included). A Workflow is not what its runs are for, so it is neither.
	var (
		ents   workflowruns.Entities
		target json.RawMessage
	)
	if !strings.EqualFold(e.Kind, "workflow") {
		target = raw
		ents.Add(strings.ToLower(m[0]), raw)
	}
	var runFields map[string]any
	// A retry or rerun starts the run again: its entity fields count as
	// they did when it started, read again as the user.
	if perm == permRunStart {
		fields, err := s.runFields(r.Context(), st.cfg, identity, labelMap(labels), req.DAG, req.ID)
		var ef *errFields
		switch {
		case errors.As(err, &ef):
			writeError(w, ef.code, "fields_unresolved", ef.msg)
			return
		case err != nil:
			slog.WarnContext(r.Context(), "cannot check the run's fields", "dag", req.DAG, "run", req.ID, "err", err)
			writeError(w, http.StatusBadGateway, "upstream_error", "the run's fields cannot be checked")
			return
		}
		for i, ref := range fields.Refs {
			if ref != strings.ToLower(m[0]) {
				ents.Add(ref, fields.Entities[i])
			}
		}
		runFields = fields.Context
	}
	cx := workflowruns.Context(labels, target, &ents, runFields)
	may, err = s.authz.Allowed(r.Context(), identity, authz.Check{Permission: perm, Resource: res, Context: cx})
	switch {
	case err != nil:
		slog.WarnContext(r.Context(), "permission check failed", "err", err)
		writeError(w, http.StatusServiceUnavailable, "permission_unavailable", "permissions cannot be checked")
		return
	case !may:
		writeError(w, http.StatusForbidden, "forbidden", "a policy forbids this action on this run")
		return
	}
	var body any
	if act.body != nil {
		body = act.body(req)
	}
	path := "/api/v1/dag-runs/" + url.PathEscape(req.DAG) + "/" + url.PathEscape(req.ID) + act.path
	status, msg, err := s.dagu(r.Context(), st.cfg, act.method, path, st.cfg.ActionsTokenFile, body)
	switch {
	case err != nil:
		slog.WarnContext(r.Context(), "Dagu action failed", "dag", req.DAG, "action", act.path, "err", err)
		writeError(w, http.StatusBadGateway, "dagu_error", err.Error())
	case status >= 200 && status < 300:
		slog.InfoContext(r.Context(), "Dagu run action done", "entity", m[0], "dag", req.DAG, "run", req.ID, "action", act.path)
		w.WriteHeader(http.StatusNoContent)
	case status == http.StatusBadRequest || status == http.StatusConflict || status == http.StatusNotFound:
		// The run's state does not allow it (already finished, still running).
		writeError(w, http.StatusConflict, "dagu_refused", "Dagu: "+msg)
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		slog.WarnContext(r.Context(), "Dagu refused the actions token", "status", status)
		writeError(w, http.StatusBadGateway, "dagu_error", "Dagu refused the plugin's actions token")
	default:
		slog.WarnContext(r.Context(), "Dagu action failed", "dag", req.DAG, "action", act.path, "status", status, "msg", msg)
		writeError(w, http.StatusBadGateway, "dagu_error", "Dagu answered "+http.StatusText(status))
	}
}

// actionRequest is the body of POST /api<mount>/actions. Current, for
// rerun, runs the DAG as its file is now rather than as it was.
type actionRequest struct {
	Ref     string `json:"ref"`
	DAG     string `json:"dag"`
	ID      string `json:"id"`
	Action  string `json:"action"`
	Current bool   `json:"current"`
}

// begin checks what every run endpoint needs: a config and a user.
func (s *server) begin(w http.ResponseWriter, r *http.Request) (*state, string, bool) {
	st := s.state.Load()
	if st == nil {
		writeError(w, http.StatusServiceUnavailable, "not_configured", "the plugin is not configured")
		return nil, "", false
	}
	identity := r.Header.Get("X-Kigumi-Identity")
	if identity == "" {
		writeError(w, http.StatusUnauthorized, "unauthenticated", "sign in first")
		return nil, "", false
	}
	return st, identity, true
}

// daguHasRun reports whether run id of dag is one the selector sel finds,
// asked as the list is, with the read token, and the run's labels.
func (s *server) daguHasRun(ctx context.Context, c *config, sel, dag, id string) ([]string, bool, error) {
	q := url.Values{"labels": {sel}, "name": {dag}, "dagRunId": {id}, "limit": {"50"}}
	ans, err := s.daguList(ctx, c, q)
	if err != nil {
		return nil, false, err
	}
	for _, r := range ans.Runs {
		if r.DAG == dag && r.ID == id {
			return r.Labels, true, nil
		}
	}
	return nil, false, nil
}

// labelMap turns Dagu's key=value labels into key to value; a label
// without = has the value "".
func labelMap(labels []string) map[string]string {
	m := make(map[string]string, len(labels))
	for _, l := range labels {
		k, v, _ := strings.Cut(l, "=")
		m[k] = v
	}
	return m
}

// dagu calls Dagu with the key in tokenFile, read on each call so it can be
// rotated in place. It returns the status and, for a refusal, Dagu's
// message.
func (s *server) dagu(ctx context.Context, c *config, method, path, tokenFile string, body any) (int, string, error) {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return 0, "", err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.URL+path, rd)
	if err != nil {
		return 0, "", err
	}
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if tokenFile != "" {
		tok, err := os.ReadFile(tokenFile)
		if err != nil {
			return 0, "", errors.New("cannot read the Dagu token file")
		}
		req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(string(tok)))
	}
	resp, err := s.client.Do(req)
	if err != nil {
		return 0, "", errors.New("Dagu cannot be reached")
	}
	defer resp.Body.Close()
	var e struct {
		Message string `json:"message"`
	}
	json.NewDecoder(io.LimitReader(resp.Body, maxDaguAnswer)).Decode(&e)
	msg := e.Message
	if msg == "" {
		msg = http.StatusText(resp.StatusCode)
	}
	if len(msg) > 300 {
		msg = msg[:300]
	}
	return resp.StatusCode, msg, nil
}
