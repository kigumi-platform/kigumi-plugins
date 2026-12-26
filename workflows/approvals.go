package main

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/audit"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/authz"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/catalog"
	catalogspec "kigumi.sadman.xyz/kigumi/spec/catalog"
)

// A pull request from a fork runs code nobody in the team reviewed: a
// trigger with forks: approve waits for someone who holds
// workflows.fork-pull-request.start on the Workflow to read the change,
// before anything reaches the engine. Each approval or refusal is audited
// first. It waits until decided: a newer commit to the pull request
// replaces it, and the pull request closed or merged, or its Workflow or
// trigger gone, withdraws it. Every other approval is a step of the
// engine's workflow, which the engine keeps (workflow.v1 waits).

const (
	maxApprovals = 500
	maxReason    = 500
)

// approval is a fork's pull request waiting for someone to approve its runs.
type approval struct {
	ID string `json:"id"`
	// Type is the change's: pullRequest.
	Type string `json:"type,omitempty"`
	// Entities are those its runs are for, with matchedEntities.
	Entities    []string  `json:"entities,omitempty"`
	Workflow    string    `json:"workflow"`
	Trigger     string    `json:"trigger"`
	Event       scmEvent  `json:"event"`
	Created     time.Time `json:"created"`
	PullRequest int       `json:"pullRequest,omitempty"`
	Title       string    `json:"title,omitempty"`
	Href        string    `json:"href,omitempty"`
	Source      string    `json:"source,omitempty"`
	Ref         string    `json:"ref"`
	SHA         string    `json:"sha"`
	// Owners are the Workflow's owners when it began to wait: told it
	// waits.
	Owners []string `json:"owners,omitempty"`
	Actor  string   `json:"actor,omitempty"`
}

// auditTypes are the plugin's own audit types (manifest audit.types).
func (s *server) auditTypes() []map[string]any {
	str := func(d string) map[string]any { return map[string]any{"type": "string", "description": d} }
	schema := map[string]any{"type": "object", "additionalProperties": false, "properties": map[string]any{
		"trigger":     str("The Workflow's trigger."),
		"pullRequest": map[string]any{"type": "integer", "description": "The pull request's number."},
		"sha":         str("The commit approved or refused."),
		"author":      str("The git host's login of who pushed it, not a kigumi identity."),
		"event":       str("The scm.v1 event's id."),
		"reason":      str("Why, as the approver wrote it."),
	}}
	return []map[string]any{
		{"type": s.typeForkApprove(), "class": "api_activity", "severity": "medium", "activity": "execute", "resource": "entity", "schema": schema,
			"description": "Someone approved the runs of a Workflow's repository trigger for a pull request from a fork, whose code the team had not reviewed."},
		{"type": s.typeForkDeny(), "class": "api_activity", "severity": "low", "activity": "other", "resource": "entity", "schema": schema,
			"description": "Someone refused the runs of a Workflow's repository trigger for a pull request from a fork."},
	}
}

func (s *server) permForkStart() string   { return s.name + ".fork-pull-request.start" }
func (s *server) typeForkApprove() string { return s.name + ".fork_pull_request.approve" }
func (s *server) typeForkDeny() string    { return s.name + ".fork_pull_request.deny" }

// awaitApproval keeps an approval for the trigger's runs of a fork's pull
// request, replacing one for an older commit of it.
func (e *evaluator) awaitApproval(w triggerWorkflow, t catalogspec.Trigger, a approval, d decision) {
	now := e.s.now().UTC()
	b := make([]byte, 8)
	rand.Read(b)
	a.ID, a.Workflow, a.Trigger, a.Created, a.Owners = hex.EncodeToString(b), strings.ToLower(w.ref), t.Name, now, w.owners
	e.mu.Lock()
	var replaced []approval
	e.state.Approvals = slices.DeleteFunc(e.state.Approvals, func(x approval) bool {
		same := x.Workflow == a.Workflow && x.Trigger == a.Trigger && x.subjectKey() == a.subjectKey()
		if same {
			replaced = append(replaced, x)
		}
		return same
	})
	e.state.Approvals = append(e.state.Approvals, a)
	if len(e.state.Approvals) > maxApprovals {
		e.state.Approvals = e.state.Approvals[1:]
	}
	e.saveState()
	e.mu.Unlock()
	for _, x := range replaced {
		e.recordApproval(x, reasonSuperseded, "A newer change came while it waited for approval")
	}
	d.Reason, d.Message = reasonForkApproval, "Waits for someone to approve the runs of pull request #"+strconv.Itoa(a.PullRequest)+" from a fork"
	e.s.triggerDecisions.WithLabelValues(d.Reason).Inc()
	e.recordRef(w.ref, t.Name, d)
	e.bg.Go(func() { e.s.notifyApproval(context.Background(), a, w.e.Metadata.Title) })
}

// subjectKey is what a newer commit replaces an approval by: its pull
// request.
func (a approval) subjectKey() string {
	return "pr:" + a.Event.Subject + "#" + strconv.Itoa(a.PullRequest)
}

// forkApproval is the approval of a fork's pull request's runs.
func forkApproval(ev scmEvent, c *change) approval {
	a := approval{Type: eventKind(ev.Type), Event: ev, Ref: shortRef(c.Ref), SHA: c.After, Actor: c.Actor.Login}
	if pr := c.PullRequest; pr != nil {
		a.PullRequest, a.Title, a.Href, a.Source = pr.Number, pr.Title, pr.Href, pr.Source
	}
	return a
}

// closePullRequest withdraws the approvals waiting for a pull request the
// git host says was closed or merged: there is nothing left to run.
func (e *evaluator) closePullRequest(ev scmEvent, c *change) {
	if c.PullRequest == nil {
		return
	}
	key := approval{Event: ev, PullRequest: c.PullRequest.Number}.subjectKey()
	e.mu.Lock()
	var gone []approval
	e.state.Approvals = slices.DeleteFunc(e.state.Approvals, func(a approval) bool {
		if a.subjectKey() == key {
			gone = append(gone, a)
			return true
		}
		return false
	})
	if len(gone) > 0 {
		e.saveState()
	}
	e.mu.Unlock()
	for _, a := range gone {
		e.recordApproval(a, reasonWithdrawn, "The pull request was "+c.PullRequest.Action+" while it waited for approval")
	}
}

// recordApproval keeps a decision about a waiting approval.
func (e *evaluator) recordApproval(a approval, reason, msg string) {
	d := a.decision()
	d.Time, d.Reason, d.Message = e.s.now().UTC(), reason, msg
	e.s.triggerDecisions.WithLabelValues(reason).Inc()
	e.recordRef(a.Workflow, a.Trigger, d)
}

// decision is a decision about the approval's change.
func (a approval) decision() decision {
	return decision{Time: time.Now().UTC(), Workflow: a.Workflow, Trigger: a.Trigger, Event: a.Event.ID, Type: cmp.Or(a.Type, eventKind(a.Event.Type)),
		Ref: a.Ref, SHA: a.SHA, PullRequest: a.PullRequest, Actor: a.Actor}
}

// approvalsOf answers a Workflow's waiting approvals, oldest first.
func (e *evaluator) approvalsOf(workflow string) []approval {
	e.mu.Lock()
	defer e.mu.Unlock()
	out := []approval{}
	for _, a := range e.state.Approvals {
		if a.Workflow == workflow {
			out = append(out, a)
		}
	}
	return out
}

// peek answers the approval id of workflow.
func (e *evaluator) peek(workflow, id string) (approval, bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	i := slices.IndexFunc(e.state.Approvals, func(a approval) bool { return a.ID == id && a.Workflow == workflow })
	if i < 0 {
		return approval{}, false
	}
	return e.state.Approvals[i], true
}

// take removes and answers the approval id of workflow.
func (e *evaluator) take(workflow, id string) (approval, bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	i := slices.IndexFunc(e.state.Approvals, func(a approval) bool { return a.ID == id && a.Workflow == workflow })
	if i < 0 {
		return approval{}, false
	}
	a := e.state.Approvals[i]
	e.state.Approvals = slices.Delete(e.state.Approvals, i, i+1)
	e.saveState()
	return a, true
}

// putBack has a wait for approval again.
func (e *evaluator) putBack(a approval) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.state.Approvals = append(e.state.Approvals, a)
	e.saveState()
}

// approve starts the runs of an approved change as its trigger would
// have, had it not waited.
func (e *evaluator) approve(ctx context.Context, a approval, by string) {
	wfs, complete := e.workflows.Load(ctx)
	i := slices.IndexFunc(wfs, func(w triggerWorkflow) bool { return strings.ToLower(w.ref) == a.Workflow })
	if i < 0 && !complete {
		// Not read yet isn't gone: the approval waits to be given again.
		slog.WarnContext(ctx, "cannot start an approved change: the catalog isn't all read; it waits for approval again", "workflow", a.Workflow, "approval", a.ID)
		e.putBack(a)
		return
	}
	if i < 0 {
		e.recordApproval(a, reasonWorkflowNotReady, "The Workflow is gone")
		return
	}
	w := wfs[i]
	j := slices.IndexFunc(w.triggers, func(t triggerSpec) bool { return t.Name == a.Trigger })
	if j < 0 {
		e.recordApproval(a, reasonWorkflowNotReady, "The Workflow no longer has the trigger "+a.Trigger)
		return
	}
	t := w.triggers[j]
	d := a.decision()
	d.Time, d.Message = e.s.now().UTC(), "Approved by "+by
	c, err := readChange(a.Event)
	if err != nil {
		d.Reason, d.Message = reasonStartFailed, "The approved change can't be read: "+err.Error()
		e.s.triggerDecisions.WithLabelValues(d.Reason).Inc()
		e.recordRef(a.Workflow, a.Trigger, d)
		return
	}
	repos := make([]string, len(c.Repositories))
	for k, r := range c.Repositories {
		repos[k] = strings.ToLower(r)
	}
	// As the trigger would have matched it, from the repository itself.
	if c.PullRequest != nil {
		c.PullRequest.Fork = false
	}
	reason, files, known := match(&t, a.Event.Type, &c)
	if reason != reasonStarted {
		d.Reason = reason
		e.s.triggerDecisions.WithLabelValues(reason).Inc()
		e.recordRef(w.ref, t.Name, d)
		return
	}
	e.start(ctx, a.Event, &c, repos, w, t, files, known, d, true)
}

// handleApprovals answers a Workflow's waiting approvals to whoever may
// read it.
func (s *server) handleApprovals(w http.ResponseWriter, r *http.Request, identity, ns, name string) {
	ref, ok := s.readableWorkflow(w, r, identity, ns, name)
	if !ok {
		return
	}
	items := []map[string]any{}
	may := s.mayApprove(r.Context(), identity, ref) == nil
	for _, a := range s.evaluator.approvalsOf(ref) {
		// The change itself stays in: its files are the git host's to show.
		it := map[string]any{"id": a.ID, "kind": "fork", "type": a.decision().Type, "workflow": a.Workflow, "trigger": a.Trigger,
			"created": a.Created, "canApprove": may}
		for k, v := range map[string]string{"title": a.Title, "href": a.Href, "source": a.Source, "actor": a.Actor, "ref": a.Ref, "sha": a.SHA} {
			if v != "" {
				it[k] = v
			}
		}
		if a.PullRequest > 0 {
			it["pullRequest"] = a.PullRequest
		}
		if len(a.Entities) > 0 {
			readable := s.readableRefs(r.Context(), identity, a.Entities)
			shown := slices.DeleteFunc(slices.Clone(a.Entities), func(e string) bool { return !readable[e] })
			if len(shown) > 0 {
				it["entities"] = shown
			}
			if n := len(a.Entities) - len(shown); n > 0 {
				it["hiddenEntities"] = n
			}
		}
		items = append(items, it)
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items, "canApprove": may})
}

// mayApprove is nil when identity may approve the runs of forks' pull
// requests on the Workflow.
func (s *server) mayApprove(ctx context.Context, identity, ref string) error {
	may, err := s.authz.Allowed(ctx, identity, authz.Check{Permission: s.permForkStart(), Resource: &authz.Resource{Type: "catalog-entity", Ref: ref}})
	switch {
	case err != nil:
		return err
	case !may:
		return fmt.Errorf("%w: it needs %s", errForbidden, s.permForkStart())
	}
	return nil
}

var errForbidden = errors.New("forbidden")

// handleDecideApproval approves or refuses a waiting approval: recorded in
// the audit trail first, then done.
func (s *server) handleDecideApproval(w http.ResponseWriter, r *http.Request, identity, ns, name, id string) {
	var in struct {
		Approve *bool  `json:"approve"`
		Reason  string `json:"reason"`
	}
	dec := json.NewDecoder(io.LimitReader(r.Body, 4096))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil || in.Approve == nil || len(in.Reason) > maxReason {
		writeError(w, http.StatusBadRequest, "bad_request", "the body must be {approve: true or false, reason?}, a reason of at most 500 characters")
		return
	}
	ref, ok := s.readableWorkflow(w, r, identity, ns, name)
	if !ok {
		return
	}
	a, ok := s.evaluator.peek(ref, id)
	if !ok {
		writeError(w, http.StatusNotFound, "not_found", "no such approval: it was decided, replaced by a newer commit or withdrawn")
		return
	}
	if reason, why := s.evaluator.stale(r.Context(), a); why != "" {
		if a, ok := s.evaluator.take(ref, id); ok {
			s.evaluator.recordApproval(a, reason, why)
		}
		writeError(w, http.StatusConflict, "stale", why)
		return
	}
	switch err := s.mayApprove(r.Context(), identity, ref); {
	case errors.Is(err, errForbidden):
		writeError(w, http.StatusForbidden, "forbidden", "You don't have permission to approve these runs: "+strings.TrimPrefix(err.Error(), errForbidden.Error()+": "))
		return
	case err != nil:
		slog.WarnContext(r.Context(), "permission check failed", "err", err)
		writeError(w, http.StatusServiceUnavailable, "permission_unavailable", "permissions cannot be checked")
		return
	}
	if *in.Approve {
		if _, complete := s.evaluator.workflows.Load(r.Context()); !complete {
			writeError(w, http.StatusServiceUnavailable, "catalog_unavailable", "Couldn't read the workflow from the catalog. Try again in a moment.")
			return
		}
	}
	if a, ok = s.evaluator.take(ref, id); !ok {
		writeError(w, http.StatusNotFound, "not_found", "no such approval: it was decided, replaced by a newer commit or withdrawn")
		return
	}
	typ, verb := s.typeForkDeny(), "Refused"
	if *in.Approve {
		typ, verb = s.typeForkApprove(), "Approved"
	}
	data := map[string]any{"trigger": a.Trigger, "pullRequest": a.PullRequest, "sha": a.SHA, "author": a.Actor, "event": a.Event.ID}
	if in.Reason != "" {
		data["reason"] = in.Reason
	}
	ns2, name2 := refParts(ref)
	if err := s.audit.Record(r.Context(), r, audit.Event{Type: typ, Outcome: audit.Success,
		Resource: &audit.Resource{Type: "entity", Kind: "Workflow", Namespace: ns2, Name: name2}, Data: data}); err != nil {
		// Unrecorded, it does not happen: the approval waits again.
		s.evaluator.putBack(a)
		writeError(w, http.StatusServiceUnavailable, "audit_unavailable", "the audit trail can't take the decision now; try again")
		return
	}
	by := subject(identity)
	if *in.Approve {
		// The runs start aside: the engine may take a while.
		s.evaluator.bg.Go(func() { s.evaluator.approve(context.WithoutCancel(r.Context()), a, by) })
	} else {
		msg := "Refused by " + by
		if in.Reason != "" {
			msg += ": " + in.Reason
		}
		s.evaluator.recordApproval(a, reasonApprovalRefused, msg)
	}
	writeJSON(w, http.StatusOK, map[string]any{"id": a.ID, "decision": strings.ToLower(verb)})
}

// readableWorkflow answers the Workflow's ref, lowercase, when the user may
// read it and triggers are on; else it writes the error.
func (s *server) readableWorkflow(w http.ResponseWriter, r *http.Request, identity, ns, name string) (string, bool) {
	ref := "workflow:" + ns + "/" + name
	cat := &catalog.Client{Core: s.core, Token: s.coreToken, HTTP: s.client}
	_, err := cat.ReadAs(r.Context(), ref, identity)
	switch {
	case errors.Is(err, catalog.ErrNotFound):
		writeError(w, http.StatusNotFound, "not_found", "no such workflow")
		return "", false
	case err != nil:
		slog.WarnContext(r.Context(), "cannot read the catalog", "err", err)
		writeError(w, http.StatusServiceUnavailable, "catalog_error", "the catalog cannot be read")
		return "", false
	case s.evaluator == nil:
		writeError(w, http.StatusServiceUnavailable, "triggers_off", "repository triggers are off: the plugin has no data directory")
		return "", false
	}
	return strings.ToLower(ref), true
}

// stale says why an approval can no longer be approved, as a decision's
// reason and message: it isn't a fork's pull request, or its Workflow or
// trigger is gone. "" when it still
// stands.
func (e *evaluator) stale(ctx context.Context, a approval) (string, string) {
	if a.PullRequest == 0 {
		// Only forks' pull requests wait in kigumi: any other approval is a
		// step of the engine's workflow.
		return reasonWithdrawn, "Only pull requests from forks wait for approval here; approve a run at its engine's approval step"
	}
	wfs, complete := e.workflows.Load(ctx)
	if !complete {
		return "", "" // the catalog isn't all read: gone may be not yet read
	}
	i := slices.IndexFunc(wfs, func(w triggerWorkflow) bool { return strings.ToLower(w.ref) == a.Workflow })
	if i < 0 {
		return reasonWorkflowNotReady, "The Workflow is gone"
	}
	if !slices.ContainsFunc(wfs[i].triggers, func(t catalogspec.Trigger) bool { return t.Name == a.Trigger }) {
		return reasonWorkflowNotReady, "The Workflow no longer has the trigger " + a.Trigger
	}
	return "", ""
}

// withdrawStale withdraws the approvals stale says can't stand, so none
// waits, is counted or is told of for a Workflow that changed.
func (e *evaluator) withdrawStale(ctx context.Context) {
	e.mu.Lock()
	all := slices.Clone(e.state.Approvals)
	e.mu.Unlock()
	for _, a := range all {
		if reason, why := e.stale(ctx, a); why != "" {
			if got, ok := e.take(a.Workflow, a.ID); ok {
				e.recordApproval(got, reason, why)
			}
		}
	}
}
