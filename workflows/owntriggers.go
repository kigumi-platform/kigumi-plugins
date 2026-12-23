package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/audit"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/authz"
	catalogspec "kigumi.sadman.xyz/kigumi/spec/catalog"
)

// A Workflow's own triggers (spec.triggers) are listed on its page with
// the engine's, under ids of their own, and paused and resumed here, as in
// an incident: someone holding workflow.trigger.manage pauses one with a
// reason and, if they like, when it resumes by itself. A paused trigger
// starts nothing; its decisions say Paused.

// repoTriggerPrefix starts the id of a Workflow's own trigger on its page,
// apart from the engine's.
const repoTriggerPrefix = "kigumi:"

// maxPauseFor is the furthest a pause may resume by itself, as workflow.v1's.
const maxPauseFor = 90 * 24 * time.Hour

func pauseKey(workflow, trigger string) string { return strings.ToLower(workflow) + "#" + trigger }

// paused says whether someone paused the trigger, resuming it when its
// until has passed.
func (e *evaluator) paused(workflow, trigger string) bool {
	k := pauseKey(workflow, trigger)
	e.mu.Lock()
	defer e.mu.Unlock()
	p, ok := e.state.Paused[k]
	if !ok {
		return false
	}
	if p.Until != nil {
		if t, err := time.Parse(time.RFC3339, *p.Until); err == nil && !e.s.now().Before(t) {
			delete(e.state.Paused, k)
			e.saveState()
			return false
		}
	}
	return true
}

// ownTriggers are the Workflow's spec.triggers as its page lists them.
func (s *server) ownTriggers(ctx context.Context, e *entity, identity string) []trigger {
	if s.evaluator == nil || len(e.Spec.Triggers) == 0 {
		return nil
	}
	var raw []any
	if json.Unmarshal(e.Spec.Triggers, &raw) != nil {
		return nil
	}
	spec := map[string]any{"triggers": raw}
	if len(e.Spec.Targets) > 0 && string(e.Spec.Targets) != "null" {
		spec["targets"] = true
	}
	ts, _ := catalogspec.ParseTriggers(spec)
	ref := "workflow:" + namespace(e) + "/" + e.Metadata.Name
	may := s.mayManageTriggers(ctx, identity, ref) == nil
	var out []trigger
	for _, t := range ts {
		v := trigger{ID: repoTriggerPrefix + t.Name, Type: "repository", Title: t.Name, Description: describeTrigger(t), CanSuspend: may}
		if t.WorkflowRun != nil {
			v.Type = "workflowRun"
		}
		if s.evaluator.paused(ref, t.Name) {
			s.evaluator.mu.Lock()
			p := s.evaluator.state.Paused[pauseKey(ref, t.Name)]
			s.evaluator.mu.Unlock()
			v.Suspended, v.Pause = true, &p
		}
		out = append(out, v)
	}
	return out
}

// describeTrigger says in a line what starts a trigger's runs.
func describeTrigger(t catalogspec.Trigger) string {
	if t.WorkflowRun != nil {
		return "When a run of " + t.WorkflowRun.Workflow + " ends: " + strings.Join(t.RunStatuses(), ", ")
	}
	var parts []string
	r := t.Repository
	repo := r.Ref
	if r.FromTargets {
		repo = "the targets' repositories"
	}
	globs := func(g catalogspec.Globs) string {
		if len(g.Include) == 0 {
			return "any branch"
		}
		return strings.Join(g.Include, ", ")
	}
	if r.Push != nil {
		parts = append(parts, "pushes to "+globs(r.Push.Branches))
	}
	if r.PullRequest != nil {
		parts = append(parts, "pull requests into "+globs(r.PullRequest.Branches))
	}
	if r.Tag != nil {
		tags := "any tag"
		if len(r.Tag.Tags.Include) > 0 {
			tags = strings.Join(r.Tag.Tags.Include, ", ")
		}
		parts = append(parts, "tags "+tags)
	}
	s := "On " + strings.Join(parts, ", ") + " in " + repo
	if t.Approval.Required {
		s += ", after approval"
	}
	return s
}

func (s *server) mayManageTriggers(ctx context.Context, identity, ref string) error {
	may, err := s.authz.Allowed(ctx, identity, authz.Check{Permission: "workflow.trigger.manage", Resource: &authz.Resource{Type: "catalog-entity", Ref: ref}})
	switch {
	case err != nil:
		return err
	case !may:
		return errForbidden
	}
	return nil
}

func (s *server) typeTriggerSuspend() string { return s.name + ".trigger.suspend" }

// handleOwnSuspend pauses or resumes one of the Workflow's own triggers:
// the body is workflow.v1's, {suspended, reason, until}.
func (s *server) handleOwnSuspend(w http.ResponseWriter, r *http.Request, identity, ns, name, id string) {
	var in struct {
		Suspended *bool   `json:"suspended"`
		Reason    string  `json:"reason"`
		Until     *string `json:"until"`
	}
	dec := json.NewDecoder(io.LimitReader(r.Body, 4096))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil || in.Suspended == nil {
		writeError(w, http.StatusBadRequest, "bad_request", "the body must be {suspended, reason, until}")
		return
	}
	now := s.now().UTC()
	switch {
	case *in.Suspended && (strings.TrimSpace(in.Reason) == "" || len(in.Reason) > maxReason):
		writeError(w, http.StatusBadRequest, "bad_request", "a pause takes a reason of at most 500 characters")
		return
	case *in.Suspended && in.Until != nil:
		t, err := time.Parse(time.RFC3339, *in.Until)
		if err != nil || !t.After(now) || t.Sub(now) > maxPauseFor {
			writeError(w, http.StatusBadRequest, "bad_until", "until is a time in the next 90 days")
			return
		}
	}
	ref, ok := s.readableWorkflow(w, r, identity, ns, name)
	if !ok {
		return
	}
	switch err := s.mayManageTriggers(r.Context(), identity, ref); {
	case errors.Is(err, errForbidden):
		writeError(w, http.StatusForbidden, "forbidden", "You don't have permission to pause this workflow's triggers: it needs workflow.trigger.manage")
		return
	case err != nil:
		slog.WarnContext(r.Context(), "permission check failed", "err", err)
		writeError(w, http.StatusServiceUnavailable, "permission_unavailable", "permissions cannot be checked")
		return
	}
	tname := strings.TrimPrefix(id, repoTriggerPrefix)
	ev := s.evaluator
	wfs, _ := ev.workflows.Load(r.Context())
	known := false
	for _, wf := range wfs {
		if strings.ToLower(wf.ref) != ref {
			continue
		}
		for _, t := range wf.triggers {
			known = known || t.Name == tname
		}
	}
	if !known {
		writeError(w, http.StatusNotFound, "not_found", "the workflow has no such trigger")
		return
	}
	was := ev.paused(ref, tname)
	if was == *in.Suspended {
		writeError(w, http.StatusConflict, "unchanged", map[bool]string{true: "the trigger is paused already", false: "the trigger isn't paused"}[was])
		return
	}
	ns2, name2 := refParts(ref)
	if err := s.audit.Record(r.Context(), r, audit.Event{Type: s.typeTriggerSuspend(), Outcome: audit.Success,
		Resource: &audit.Resource{Type: "entity", Kind: "Workflow", Namespace: ns2, Name: name2},
		Data:     map[string]any{"trigger": tname, "suspended": *in.Suspended, "reason": in.Reason}}); err != nil {
		writeError(w, http.StatusServiceUnavailable, "audit_unavailable", "the audit trail can't take the change now; try again")
		return
	}
	k := pauseKey(ref, tname)
	ev.mu.Lock()
	if *in.Suspended {
		at := now.Format(time.RFC3339)
		ev.state.Paused[k] = pause{By: subject(identity), At: &at, Reason: in.Reason, Until: in.Until}
	} else {
		delete(ev.state.Paused, k)
	}
	ev.saveState()
	ev.mu.Unlock()
	v := trigger{ID: id, Type: "repository", Title: tname, Suspended: *in.Suspended, CanSuspend: true}
	if *in.Suspended {
		ev.mu.Lock()
		p := ev.state.Paused[k]
		ev.mu.Unlock()
		v.Pause = &p
	}
	writeJSON(w, http.StatusOK, v)
}
