package main

import (
	"errors"
	"log/slog"
	"net/http"
	"strings"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/workflowsecrets"
)

// A Workflow names the secrets its runs need in spec.secrets. A DAG that
// declares KIGUMI_SECRETS is told where they are kept, never what they are:
// its steps read them with their own access. A run that needs them and
// can't be told doesn't start.

// locateSecrets answers KIGUMI_SECRETS of a run of e. On failure it has
// answered.
func (s *server) locateSecrets(w http.ResponseWriter, r *http.Request, e *entity) (string, bool) {
	ref := "workflow:" + namespace(e) + "/" + e.Metadata.Name
	l, err := workflowsecrets.Locate(r.Context(), s.calls(), ref, e.Spec)
	var unusable *workflowsecrets.Unusable
	switch {
	case errors.As(err, &unusable):
		writeError(w, http.StatusUnprocessableEntity, "secrets_unusable", err.Error())
		return "", false
	case err != nil:
		slog.WarnContext(r.Context(), "cannot find where a workflow's secrets are", "workflow", ref, "err", err)
		writeError(w, http.StatusServiceUnavailable, "secrets_unavailable", workflowsecrets.Unavailable(err))
		return "", false
	}
	return l.Param(), true
}

// secretsHold is whether a run being retried or run again, which Dagu gives
// the params it had, was told what it would be told now: its Workflow's
// secrets can have moved, or be another team's by now. On failure it has
// answered.
func (s *server) secretsHold(w http.ResponseWriter, r *http.Request, c *config, identity string, labels map[string]string, dag, id string) bool {
	var raw struct {
		Details struct {
			Params string `json:"params"`
		} `json:"dagRunDetails"`
	}
	if err := s.daguRun(r.Context(), c, dag, id, &raw); err != nil {
		daguFailed(w, r, err)
		return false
	}
	if !strings.Contains(raw.Details.Params, paramSecrets+"=") {
		return true
	}
	had, one := runParam(raw.Details.Params, paramSecrets)
	if one && (had == "" || had == "{}") {
		return true // it reads none
	}
	ns, name, ok := strings.Cut(labels[workflowLabel], "/")
	if !ok || !nameRE.MatchString(ns) || !nameRE.MatchString(name) {
		// Dagu gives a run that ran again no labels.
		writeError(w, http.StatusConflict, "secrets_unchecked", "this run doesn't name the workflow it is from, so its secrets can't be checked. Start a new run")
		return false
	}
	e, _, code, err := s.entity(r.Context(), identity, ns, name)
	switch {
	case code == http.StatusNotFound:
		writeError(w, http.StatusForbidden, "fields_unresolved", "you cannot read workflow:"+ns+"/"+name+", which this run was started from, so its secrets cannot be checked")
		return false
	case err != nil:
		slog.WarnContext(r.Context(), "cannot read a run's workflow", "err", err)
		writeError(w, http.StatusServiceUnavailable, "upstream_error", "the run's workflow cannot be read")
		return false
	}
	now, ok := s.locateSecrets(w, r, e)
	if !ok {
		return false
	}
	if !one || had != now {
		writeError(w, http.StatusConflict, "secrets_changed", "this workflow's secrets have changed since this run. Start a new run")
		return false
	}
	return true
}
