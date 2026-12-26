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
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/store"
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
	// claimFor is how long deciding an approval keeps others from deciding
	// it: one whose decision was cut short waits again after it.
	claimFor = time.Minute
	// approvedEvery is how often the approved are looked for, for an
	// approval another replica took.
	approvedEvery = 2 * time.Second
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
func (e *evaluator) awaitApproval(ctx context.Context, w triggerWorkflow, t catalogspec.Trigger, a approval, d decision) {
	b := make([]byte, 8)
	rand.Read(b)
	a.ID, a.Workflow, a.Trigger, a.Created, a.Owners = hex.EncodeToString(b), strings.ToLower(w.ref), t.Name, e.s.now().UTC(), w.owners
	var (
		replaced []approval
		known    bool
	)
	e.must(ctx, "keep a pull request that waits for approval", func() (err error) {
		replaced, known, err = e.addApproval(ctx, a)
		return err
	})
	if ctx.Err() != nil || known {
		return // the change is read again at the next start, or was already
	}
	for _, x := range replaced {
		e.recordApproval(x, reasonSuperseded, "A newer change came while it waited for approval")
	}
	d.Reason, d.Message = reasonForkApproval, "Waits for someone to approve the runs of pull request #"+strconv.Itoa(a.PullRequest)+" from a fork"
	e.s.triggerDecisions.WithLabelValues(d.Reason).Inc()
	e.recordRef(w.ref, t.Name, d)
	e.bg.Go(func() { e.s.notifyApproval(context.Background(), a, w.e.Metadata.Title) })
}

// addApproval keeps a and answers those it replaced; known when a's change
// waits already.
func (e *evaluator) addApproval(ctx context.Context, a approval) (replaced []approval, known bool, err error) {
	b, err := json.Marshal(a)
	if err != nil {
		return nil, false, err
	}
	subject, event := store.Text(a.subjectKey()), store.Text(a.Event.ID)
	err = e.s.db.Tx(ctx, func(tx *store.Tx) error {
		replaced, known = nil, false
		err := tx.Each(`SELECT approval FROM approvals WHERE workflow = ? AND trigger_name = ? AND subject = ? AND approved = 0`,
			[]any{a.Workflow, a.Trigger, subject}, scanApprovals(&replaced))
		if err != nil {
			return err
		}
		if known = slices.ContainsFunc(replaced, func(x approval) bool { return store.Text(x.Event.ID) == event }); known {
			return nil
		}
		for _, x := range replaced {
			if _, err := tx.Exec(`DELETE FROM approvals WHERE id = ?`, x.ID); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(`INSERT INTO approvals (id, workflow, trigger_name, subject, event, created, claimed, approved, approved_by, approval) VALUES (?, ?, ?, ?, ?, ?, 0, 0, '', ?)`,
			a.ID, a.Workflow, a.Trigger, subject, event, store.Nanos(a.Created), string(b)); err != nil {
			return err
		}
		// The oldest go when more wait than are kept.
		_, err = tx.Exec(`DELETE FROM approvals WHERE approved = 0 AND id NOT IN (
			SELECT id FROM approvals WHERE approved = 0 ORDER BY created DESC, id LIMIT ?)`, maxApprovals)
		return err
	})
	return replaced, known, err
}

// scanApprovals appends each row's approval to out.
func scanApprovals(out *[]approval) func(func(...any) error) error {
	return func(scan func(...any) error) error {
		var (
			b string
			a approval
		)
		if err := scan(&b); err != nil {
			return err
		}
		if err := json.Unmarshal([]byte(b), &a); err != nil {
			return err
		}
		*out = append(*out, a)
		return nil
	}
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
func (e *evaluator) closePullRequest(ctx context.Context, ev scmEvent, c *change) {
	if c.PullRequest == nil {
		return
	}
	key := store.Text(approval{Event: ev, PullRequest: c.PullRequest.Number}.subjectKey())
	var gone []approval
	e.must(ctx, "withdraw the approvals of a closed pull request", func() error {
		return e.s.db.Tx(ctx, func(tx *store.Tx) error {
			gone = nil
			if err := tx.Each(`SELECT approval FROM approvals WHERE subject = ? AND approved = 0 ORDER BY created, id`, []any{key}, scanApprovals(&gone)); err != nil {
				return err
			}
			for _, a := range gone {
				if _, err := tx.Exec(`DELETE FROM approvals WHERE id = ?`, a.ID); err != nil {
					return err
				}
			}
			return nil
		})
	})
	if ctx.Err() != nil {
		return
	}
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
func (e *evaluator) approvalsOf(ctx context.Context, workflow string) ([]approval, error) {
	out := []approval{}
	err := e.s.db.Each(ctx, `SELECT approval FROM approvals WHERE workflow = ? AND approved = 0 ORDER BY created, id`, []any{workflow}, scanApprovals(&out))
	return out, err
}

// peek answers the waiting approval id of workflow.
func (e *evaluator) peek(ctx context.Context, workflow, id string) (approval, bool, error) {
	var got []approval
	err := e.s.db.Each(ctx, `SELECT approval FROM approvals WHERE id = ? AND workflow = ? AND approved = 0`, []any{id, workflow}, scanApprovals(&got))
	if err != nil || len(got) == 0 {
		return approval{}, false, err
	}
	return got[0], true, nil
}

// claim keeps others from deciding the approval id while its decision is
// recorded; false when it no longer waits or someone else decides it.
func (e *evaluator) claim(ctx context.Context, id string) (bool, error) {
	now := e.s.now()
	n, err := e.s.db.Exec(ctx, `UPDATE approvals SET claimed = ? WHERE id = ? AND approved = 0 AND claimed < ?`, store.Nanos(now), id, store.Nanos(now.Add(-claimFor)))
	return n == 1, err
}

// unclaim has the approval id wait again.
func (e *evaluator) unclaim(ctx context.Context, id string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), storeTimeout)
	defer cancel()
	if _, err := e.s.db.Exec(ctx, `UPDATE approvals SET claimed = 0 WHERE id = ?`, id); err != nil {
		slog.WarnContext(ctx, "cannot give an approval back; it can be decided again in a minute", "approval", id, "err", err)
	}
}

// accept has the replica that runs the triggers start the approval's runs.
func (e *evaluator) accept(ctx context.Context, id, by string) (bool, error) {
	n, err := e.s.db.Exec(ctx, `UPDATE approvals SET approved = ?, approved_by = ? WHERE id = ? AND approved = 0`, store.Nanos(e.s.now()), store.Text(by), id)
	return n == 1, err
}

// remove takes the approval id away, reporting whether it was there.
func (e *evaluator) remove(ctx context.Context, id string) (bool, error) {
	n, err := e.s.db.Exec(ctx, `DELETE FROM approvals WHERE id = ?`, id)
	return n == 1, err
}

// startApproved starts the runs of what was approved. Each goes from the
// table once that is decided, so one cut short is started again, as the
// same run.
func (e *evaluator) startApproved(ctx context.Context) {
	type given struct{ by, approval string }
	var all []given
	err := e.s.db.Each(ctx, `SELECT approved_by, approval FROM approvals WHERE approved <> 0 ORDER BY created, id`, nil, func(scan func(...any) error) error {
		var g given
		if err := scan(&g.by, &g.approval); err != nil {
			return err
		}
		all = append(all, g)
		return nil
	})
	if err != nil {
		if ctx.Err() == nil {
			slog.WarnContext(ctx, "cannot read which pull requests were approved", "err", err)
		}
		return
	}
	for _, g := range all {
		var a approval
		if err := json.Unmarshal([]byte(g.approval), &a); err != nil {
			slog.WarnContext(ctx, "cannot read an approved pull request", "err", err)
			continue
		}
		if !e.approve(ctx, a, g.by) || ctx.Err() != nil {
			continue // it stays, for the next look or the next start
		}
		if _, err := e.remove(ctx, a.ID); err != nil {
			slog.WarnContext(ctx, "cannot take an approved pull request away", "approval", a.ID, "err", err)
		}
	}
}

// approve starts the runs of an approved change as its trigger would
// have, had it not waited; false when that can't be told yet.
func (e *evaluator) approve(ctx context.Context, a approval, by string) bool {
	wfs, complete := e.workflows.Load(ctx)
	i := slices.IndexFunc(wfs, func(w triggerWorkflow) bool { return strings.ToLower(w.ref) == a.Workflow })
	if i < 0 && !complete {
		return false // not read yet isn't gone
	}
	if i < 0 {
		e.recordApproval(a, reasonWorkflowNotReady, "The Workflow is gone")
		return true
	}
	w := wfs[i]
	j := slices.IndexFunc(w.triggers, func(t triggerSpec) bool { return t.Name == a.Trigger })
	if j < 0 {
		e.recordApproval(a, reasonWorkflowNotReady, "The Workflow no longer has the trigger "+a.Trigger)
		return true
	}
	t := w.triggers[j]
	d := a.decision()
	d.Time, d.Message = e.s.now().UTC(), "Approved by "+by
	c, err := readChange(a.Event)
	if err != nil {
		d.Reason, d.Message = reasonStartFailed, "The approved change can't be read: "+err.Error()
		e.s.triggerDecisions.WithLabelValues(d.Reason).Inc()
		e.recordRef(a.Workflow, a.Trigger, d)
		return true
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
		return true
	}
	e.start(ctx, a.Event, &c, repos, w, t, files, known, d, true)
	return true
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
	waiting, err := s.evaluator.approvalsOf(r.Context(), ref)
	if err != nil {
		writeStoreError(w, r, err)
		return
	}
	for _, a := range waiting {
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
	gone := func() {
		writeError(w, http.StatusNotFound, "not_found", "no such approval: it was decided, replaced by a newer commit or withdrawn")
	}
	a, ok, err := s.evaluator.peek(r.Context(), ref, id)
	switch {
	case err != nil:
		writeStoreError(w, r, err)
		return
	case !ok:
		gone()
		return
	}
	if reason, why := s.evaluator.stale(r.Context(), a); why != "" {
		ok, err := s.evaluator.remove(r.Context(), id)
		if err != nil {
			writeStoreError(w, r, err)
			return
		}
		if ok {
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
	switch ok, err := s.evaluator.claim(r.Context(), id); {
	case err != nil:
		writeStoreError(w, r, err)
		return
	case !ok:
		gone()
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
		s.evaluator.unclaim(r.Context(), id)
		writeError(w, http.StatusServiceUnavailable, "audit_unavailable", "the audit trail can't take the decision now; try again")
		return
	}
	by := subject(identity)
	decide := s.evaluator.remove
	if *in.Approve {
		// The replica that runs the triggers starts them: here, or another.
		decide = func(ctx context.Context, id string) (bool, error) { return s.evaluator.accept(ctx, id, by) }
	}
	switch ok, err := decide(r.Context(), id); {
	case err != nil:
		s.evaluator.unclaim(r.Context(), id)
		writeStoreError(w, r, err)
		return
	case !ok:
		gone()
		return
	}
	if *in.Approve {
		poke(s.evaluator.approvedPoke)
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
		writeError(w, http.StatusServiceUnavailable, "triggers_off", triggersOff)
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
	var all []approval
	if err := e.s.db.Each(ctx, `SELECT approval FROM approvals WHERE approved = 0 ORDER BY created, id`, nil, scanApprovals(&all)); err != nil {
		if ctx.Err() == nil {
			slog.WarnContext(ctx, "cannot read the waiting approvals", "err", err)
		}
		return
	}
	for _, a := range all {
		reason, why := e.stale(ctx, a)
		if why == "" {
			continue
		}
		if ok, err := e.remove(ctx, a.ID); err == nil && ok {
			e.recordApproval(a, reason, why)
		}
	}
}
