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

// Some changes wait for a person before their runs start:
//   - a pull request from a fork runs code nobody in the team reviewed: a
//     trigger with forks: approve waits for someone who holds
//     workflows.fork-pull-request.start on the Workflow to read the change;
//   - a trigger with approval: required waits for someone who holds
//     workflows.approval.use, as for a release.
// Each approval or refusal is audited first. A newer change of the same
// pull request, branch or followed Workflow replaces a waiting approval,
// and one left a week expires.

// The kinds of approval.
const (
	kindFork     = "fork"
	kindRequired = "required"
)

const (
	keepApprovals = 7 * 24 * time.Hour
	maxApprovals  = 500
	maxReason     = 500
)

// approval is a fork's pull request waiting for someone to approve its runs.
type approval struct {
	ID string `json:"id"`
	// Kind is fork or required; "" is a fork's, kept before there were
	// others.
	Kind string `json:"kind,omitempty"`
	// Needs are the permissions approving it takes.
	Needs []string `json:"needs,omitempty"`
	// Type is the change's: push, pullRequest, tag or workflowRun.
	Type string `json:"type,omitempty"`
	// Entities are those its runs are for, with matchedEntities.
	Entities []string `json:"entities,omitempty"`
	// Chain is the followed run, for a workflowRun trigger.
	Chain       *chainCause `json:"chain,omitempty"`
	Workflow    string      `json:"workflow"`
	Trigger     string      `json:"trigger"`
	Event       scmEvent    `json:"event"`
	Created     time.Time   `json:"created"`
	Expires     time.Time   `json:"expires"`
	PullRequest int         `json:"pullRequest,omitempty"`
	Title       string      `json:"title,omitempty"`
	Href        string      `json:"href,omitempty"`
	Source      string      `json:"source,omitempty"`
	Ref         string      `json:"ref"`
	SHA         string      `json:"sha"`
	Image       string      `json:"image,omitempty"`
	Digest      string      `json:"digest,omitempty"`
	Actor       string      `json:"actor,omitempty"`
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
	general := map[string]any{"type": "object", "additionalProperties": false, "properties": map[string]any{
		"trigger":  str("The Workflow's trigger."),
		"change":   str("What the runs are for: push, pullRequest, tag, image or workflowRun."),
		"ref":      str("The branch or tag."),
		"sha":      str("The commit approved or refused."),
		"image":    str("For an image push, the image's oci:// URL."),
		"digest":   str("And the digest approved or refused, where the registry sent one."),
		"run":      str("For workflowRun, the run it follows."),
		"entities": map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "The entities the runs are for."},
		"event":    str("The event's id."),
		"reason":   str("Why, as the approver wrote it."),
	}}
	return []map[string]any{
		{"type": s.typeApprove(), "class": "api_activity", "severity": "medium", "activity": "execute", "resource": "entity", "schema": general,
			"description": "Someone approved the runs a Workflow's trigger with approval: required waited to start."},
		{"type": s.typeDeny(), "class": "api_activity", "severity": "low", "activity": "other", "resource": "entity", "schema": general,
			"description": "Someone refused the runs a Workflow's trigger with approval: required waited to start."},
		{"type": s.typeTriggerSuspend(), "class": "entity_management", "severity": "medium", "activity": "update", "resource": "entity",
			"description": "Someone paused or resumed one of a Workflow's own triggers (spec.triggers).",
			"schema": map[string]any{"type": "object", "additionalProperties": false, "properties": map[string]any{
				"trigger":   str("The trigger's name."),
				"suspended": map[string]any{"type": "boolean", "description": "True when paused, false when resumed."},
				"reason":    str("Why, as they wrote it."),
			}}},
		{"type": s.typeForkApprove(), "class": "api_activity", "severity": "medium", "activity": "execute", "resource": "entity", "schema": schema,
			"description": "Someone approved the runs of a Workflow's repository trigger for a pull request from a fork, whose code the team had not reviewed."},
		{"type": s.typeForkDeny(), "class": "api_activity", "severity": "low", "activity": "other", "resource": "entity", "schema": schema,
			"description": "Someone refused the runs of a Workflow's repository trigger for a pull request from a fork."},
	}
}

func (s *server) permForkStart() string   { return s.name + ".fork-pull-request.start" }
func (s *server) permApproval() string    { return s.name + ".approval.use" }
func (s *server) typeApprove() string     { return s.name + ".approval.approve" }
func (s *server) typeDeny() string        { return s.name + ".approval.deny" }
func (s *server) typeForkApprove() string { return s.name + ".fork_pull_request.approve" }
func (s *server) typeForkDeny() string    { return s.name + ".fork_pull_request.deny" }

// awaitApproval keeps an approval for the trigger's runs of a change,
// replacing one for an older change of the same pull request, branch or
// followed Workflow.
func (e *evaluator) awaitApproval(w triggerWorkflow, t catalogspec.Trigger, a approval, d decision) {
	now := e.s.now().UTC()
	b := make([]byte, 8)
	rand.Read(b)
	a.ID, a.Workflow, a.Trigger, a.Created, a.Expires = hex.EncodeToString(b), strings.ToLower(w.ref), t.Name, now, now.Add(keepApprovals)
	switch {
	case a.Kind == kindFork:
		a.Needs = []string{e.s.permForkStart()}
		if t.Approval.Required {
			a.Needs = append(a.Needs, e.s.permApproval())
		}
	default:
		a.Needs = []string{e.s.permApproval()}
	}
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
	if a.Kind == kindFork {
		d.Reason, d.Message = reasonForkApproval, "Waits for someone to approve the runs of pull request #"+strconv.Itoa(a.PullRequest)+" from a fork"
	} else {
		d.Reason, d.Message = reasonNeedsApproval, "Waits for someone to approve its runs"
	}
	e.s.triggerDecisions.WithLabelValues(d.Reason).Inc()
	e.recordRef(w.ref, t.Name, d)
}

// subjectKey is what a newer change replaces an approval by: the pull
// request, the branch or tag, or the followed Workflow.
func (a approval) subjectKey() string {
	switch {
	case a.Chain != nil:
		return "run:" + a.Chain.Workflow
	case a.PullRequest > 0:
		return "pr:" + a.Event.Subject + "#" + strconv.Itoa(a.PullRequest)
	}
	return a.Type + ":" + a.Event.Subject + "#" + a.Ref
}

// changeApproval is the approval of a repository change's runs.
func changeApproval(kind string, ev scmEvent, c *change, entities []string) approval {
	a := approval{Kind: kind, Type: eventKind(ev.Type), Event: ev, Ref: shortRef(c.Ref), SHA: c.After, Actor: c.Actor.Login, Entities: entities}
	if pr := c.PullRequest; pr != nil {
		a.PullRequest, a.Title, a.Href, a.Source = pr.Number, pr.Title, pr.Href, pr.Source
	}
	if c.Image != nil {
		a.Image, a.Digest = c.URL, c.Image.Digest
	}
	return a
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
	d := decision{Time: time.Now().UTC(), Workflow: a.Workflow, Trigger: a.Trigger, Event: a.Event.ID, Type: cmp.Or(a.Type, eventKind(a.Event.Type)),
		Ref: a.Ref, SHA: a.SHA, Image: a.Image, Digest: a.Digest, PullRequest: a.PullRequest, Actor: a.Actor}
	if a.Chain != nil {
		d.Event = a.Chain.Run
	}
	return d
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

// approve starts the runs of an approved change as its trigger would
// have, had it not waited.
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
	d := a.decision()
	d.Time, d.Message = e.s.now().UTC(), "Approved by "+by
	if a.Chain != nil {
		e.chain(ctx, w, t, *a.Chain, d, true)
		return
	}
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
	allowed := map[string]bool{}
	for _, p := range []string{s.permForkStart(), s.permApproval()} {
		allowed[p] = s.mayApprove(r.Context(), identity, ref, []string{p}) == nil
	}
	for _, a := range s.evaluator.approvalsOf(ref) {
		may := true
		for _, p := range a.needs(s) {
			may = may && allowed[p]
		}
		// The change itself stays in: its files are the git host's to show.
		it := map[string]any{"id": a.ID, "kind": a.kind(), "type": a.decision().Type, "workflow": a.Workflow, "trigger": a.Trigger,
			"created": a.Created, "expires": a.Expires, "canApprove": may}
		for k, v := range map[string]string{"title": a.Title, "href": a.Href, "source": a.Source, "actor": a.Actor, "ref": a.Ref, "sha": a.SHA, "image": a.Image, "digest": a.Digest} {
			if v != "" {
				it[k] = v
			}
		}
		if a.PullRequest > 0 {
			it["pullRequest"] = a.PullRequest
		}
		if len(a.Entities) > 0 {
			it["entities"] = a.Entities
		}
		if a.Chain != nil {
			it["run"] = map[string]string{"workflow": a.Chain.Workflow, "id": a.Chain.Run, "status": a.Chain.Status}
		}
		items = append(items, it)
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items, "canApprove": allowed[s.permForkStart()] || allowed[s.permApproval()]})
}

// kind is the approval's kind.
func (a approval) kind() string { return cmp.Or(a.Kind, kindFork) }

// needs are the permissions approving it takes.
func (a approval) needs(s *server) []string {
	if len(a.Needs) > 0 {
		return a.Needs
	}
	return []string{s.permForkStart()}
}

// mayApprove is nil when identity holds every one of perms on the Workflow.
func (s *server) mayApprove(ctx context.Context, identity, ref string, perms []string) error {
	for _, p := range perms {
		may, err := s.authz.Allowed(ctx, identity, authz.Check{Permission: p, Resource: &authz.Resource{Type: "catalog-entity", Ref: ref}})
		switch {
		case err != nil:
			return err
		case !may:
			return fmt.Errorf("%w: it needs %s", errForbidden, p)
		}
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
		writeError(w, http.StatusNotFound, "not_found", "no such approval: it was decided, replaced by a newer change or expired")
		return
	}
	switch err := s.mayApprove(r.Context(), identity, ref, a.needs(s)); {
	case errors.Is(err, errForbidden):
		writeError(w, http.StatusForbidden, "forbidden", "You don't have permission to approve these runs: "+strings.TrimPrefix(err.Error(), errForbidden.Error()+": "))
		return
	case err != nil:
		slog.WarnContext(r.Context(), "permission check failed", "err", err)
		writeError(w, http.StatusServiceUnavailable, "permission_unavailable", "permissions cannot be checked")
		return
	}
	if a, ok = s.evaluator.take(ref, id); !ok {
		writeError(w, http.StatusNotFound, "not_found", "no such approval: it was decided, replaced by a newer change or expired")
		return
	}
	typ, verb := s.typeDeny(), "Refused"
	if *in.Approve {
		typ, verb = s.typeApprove(), "Approved"
	}
	d := a.decision()
	data := map[string]any{"trigger": a.Trigger, "change": d.Type, "ref": a.Ref, "event": d.Event}
	for k, v := range map[string]string{"sha": a.SHA, "image": a.Image, "digest": a.Digest} {
		if v != "" {
			data[k] = v
		}
	}
	if len(a.Entities) > 0 {
		data["entities"] = a.Entities
	}
	if a.Chain != nil {
		data["run"] = a.Chain.Run
	}
	if a.kind() == kindFork {
		typ = map[bool]string{true: s.typeForkApprove(), false: s.typeForkDeny()}[*in.Approve]
		data = map[string]any{"trigger": a.Trigger, "pullRequest": a.PullRequest, "sha": a.SHA, "author": a.Actor, "event": a.Event.ID}
	}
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
