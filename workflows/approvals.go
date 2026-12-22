package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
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
)

// A pull request from a fork runs code nobody in the team reviewed. A
// trigger with forks: approve starts nothing for one until someone who
// holds workflows.fork-pull-request.start on the Workflow has read the change and
// approves it; each approval or refusal is audited first. A newer commit
// to the pull request replaces its waiting approval, and one left a week
// expires.

const (
	keepApprovals = 7 * 24 * time.Hour
	maxApprovals  = 500
	maxReason     = 500
)

// approval is a fork's pull request waiting for someone to approve its runs.
type approval struct {
	ID          string    `json:"id"`
	Workflow    string    `json:"workflow"`
	Trigger     string    `json:"trigger"`
	Event       scmEvent  `json:"event"`
	Created     time.Time `json:"created"`
	Expires     time.Time `json:"expires"`
	PullRequest int       `json:"pullRequest"`
	Title       string    `json:"title,omitempty"`
	Href        string    `json:"href,omitempty"`
	Source      string    `json:"source,omitempty"`
	Ref         string    `json:"ref"`
	SHA         string    `json:"sha"`
	Actor       string    `json:"actor,omitempty"`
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

// awaitApproval keeps the change's approval for the trigger, replacing one
// for an older commit of the same pull request.
func (e *evaluator) awaitApproval(w triggerWorkflow, t string, ev scmEvent, c *change, d decision) {
	now := e.s.now().UTC()
	b := make([]byte, 8)
	rand.Read(b)
	a := approval{ID: hex.EncodeToString(b), Workflow: strings.ToLower(w.ref), Trigger: t, Event: ev, Created: now, Expires: now.Add(keepApprovals),
		PullRequest: c.PullRequest.Number, Title: c.PullRequest.Title, Href: c.PullRequest.Href, Source: c.PullRequest.Source,
		Ref: shortRef(c.Ref), SHA: c.After, Actor: c.Actor.Login}
	e.mu.Lock()
	var replaced []approval
	e.state.Approvals = slices.DeleteFunc(e.state.Approvals, func(x approval) bool {
		same := x.Workflow == a.Workflow && x.Trigger == t && x.PullRequest == a.PullRequest && x.Event.Subject == ev.Subject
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
		e.recordApproval(x, reasonSuperseded, "A newer commit to the pull request came while it waited")
	}
	d.Reason, d.Message = reasonForkApproval, "Waits for someone to approve the runs of pull request #"+strconv.Itoa(a.PullRequest)+" from a fork"
	e.s.triggerDecisions.WithLabelValues(d.Reason).Inc()
	e.recordRef(w.ref, t, d)
}

// recordApproval keeps a decision about a waiting approval.
func (e *evaluator) recordApproval(a approval, reason, msg string) {
	d := decision{Time: e.s.now().UTC(), Workflow: a.Workflow, Trigger: a.Trigger, Event: a.Event.ID, Type: eventKind(a.Event.Type),
		Ref: a.Ref, SHA: a.SHA, PullRequest: a.PullRequest, Actor: a.Actor, Reason: reason, Message: msg}
	e.s.triggerDecisions.WithLabelValues(reason).Inc()
	e.recordRef(a.Workflow, a.Trigger, d)
}

// expireApprovals drops the approvals left a week.
func (e *evaluator) expireApprovals() {
	now := e.s.now()
	e.mu.Lock()
	var gone []approval
	e.state.Approvals = slices.DeleteFunc(e.state.Approvals, func(a approval) bool {
		if now.After(a.Expires) {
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
		e.recordApproval(a, reasonApprovalExpired, "Nobody approved it within a week")
	}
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

// approve starts the runs of an approved pull request as its trigger
// would have, had it not come from a fork.
func (e *evaluator) approve(ctx context.Context, a approval, by string) {
	wfs, _ := e.workflows.Load(ctx)
	i := slices.IndexFunc(wfs, func(w triggerWorkflow) bool { return strings.ToLower(w.ref) == a.Workflow })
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
	var c change
	json.Unmarshal(a.Event.Data, &c)
	repos := make([]string, len(c.Repositories))
	for k, r := range c.Repositories {
		repos[k] = strings.ToLower(r)
	}
	// As the trigger would have matched it, from the repository itself.
	c.PullRequest.Fork = false
	reason, files, known := match(&t, a.Event.Type, &c)
	d := decision{Time: e.s.now().UTC(), Workflow: a.Workflow, Trigger: t.Name, Event: a.Event.ID, Type: eventKind(a.Event.Type),
		Ref: a.Ref, SHA: a.SHA, PullRequest: a.PullRequest, Actor: a.Actor, Message: "Approved by " + by}
	if reason != reasonStarted {
		d.Reason = reason
		e.s.triggerDecisions.WithLabelValues(reason).Inc()
		e.recordRef(w.ref, t.Name, d)
		return
	}
	e.start(ctx, a.Event, &c, repos, w, t, files, known, d)
}

// handleApprovals answers a Workflow's waiting approvals to whoever may
// read it.
func (s *server) handleApprovals(w http.ResponseWriter, r *http.Request, identity, ns, name string) {
	ref, ok := s.readableWorkflow(w, r, identity, ns, name)
	if !ok {
		return
	}
	items := []map[string]any{}
	for _, a := range s.evaluator.approvalsOf(ref) {
		// The change itself stays in: its files are the git host's to show.
		it := map[string]any{"id": a.ID, "workflow": a.Workflow, "trigger": a.Trigger, "created": a.Created, "expires": a.Expires,
			"pullRequest": a.PullRequest, "ref": a.Ref, "sha": a.SHA}
		for k, v := range map[string]string{"title": a.Title, "href": a.Href, "source": a.Source, "actor": a.Actor} {
			if v != "" {
				it[k] = v
			}
		}
		items = append(items, it)
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items, "canApprove": s.mayApprove(r.Context(), identity, ref) == nil})
}

// mayApprove is nil when identity may approve runs of the Workflow.
func (s *server) mayApprove(ctx context.Context, identity, ref string) error {
	may, err := s.authz.Allowed(ctx, identity, authz.Check{Permission: s.permForkStart(), Resource: &authz.Resource{Type: "catalog-entity", Ref: ref}})
	switch {
	case err != nil:
		return err
	case !may:
		return errForbidden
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
	switch err := s.mayApprove(r.Context(), identity, ref); {
	case errors.Is(err, errForbidden):
		writeError(w, http.StatusForbidden, "forbidden", "You don't have permission to approve runs of this workflow: it needs "+s.permForkStart())
		return
	case err != nil:
		slog.WarnContext(r.Context(), "permission check failed", "err", err)
		writeError(w, http.StatusServiceUnavailable, "permission_unavailable", "permissions cannot be checked")
		return
	}
	a, ok := s.evaluator.take(ref, id)
	if !ok {
		writeError(w, http.StatusNotFound, "not_found", "no such approval: it was decided, replaced by a newer commit or expired")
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
		s.evaluator.mu.Lock()
		s.evaluator.state.Approvals = append(s.evaluator.state.Approvals, a)
		s.evaluator.saveState()
		s.evaluator.mu.Unlock()
		writeError(w, http.StatusServiceUnavailable, "audit_unavailable", "the audit trail can't take the decision now; try again")
		return
	}
	by := subject(identity)
	if *in.Approve {
		// The runs start aside: the engine may take a while.
		go s.evaluator.approve(context.WithoutCancel(r.Context()), a, by)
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
		writeError(w, http.StatusBadGateway, "catalog_error", "the catalog cannot be read")
		return "", false
	case s.evaluator == nil:
		writeError(w, http.StatusServiceUnavailable, "triggers_off", "repository triggers are off: the plugin has no data directory")
		return "", false
	}
	return strings.ToLower(ref), true
}
