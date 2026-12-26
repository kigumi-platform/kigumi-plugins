package main

import (
	"cmp"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/workflowruns"
)

// The limits of a wait as workflow.v1 has them.
const (
	maxWaits      = 20
	maxWaitInputs = 50
	maxPrompt     = 2000
	maxReview     = 64 << 10
	maxReason     = 500
	maxInput      = 4096
	maxDecideBody = 64 << 10
	// waitingDetails is how many waiting runs of one page of runs are read
	// again for their waits: a page with more shows the rest without.
	waitingDetails = 20
)

// daguApproval is a step's approval gate as Dagu has it: the step ran, and
// its run waits until someone approves or rejects it.
type daguApproval struct {
	Prompt   string   `json:"prompt"`
	Input    []string `json:"input"`
	Required []string `json:"required"`
}

// wait is workflow.v1's Wait.
type wait struct {
	Step      string      `json:"step"`
	Title     string      `json:"title,omitempty"`
	Prompt    string      `json:"prompt,omitempty"`
	Since     string      `json:"since,omitempty"`
	Inputs    []waitInput `json:"inputs,omitempty"`
	Decisions []string    `json:"decisions"`
	CanDecide bool        `json:"canDecide"`
	Review    *review     `json:"review,omitempty"`
}

type waitInput struct {
	Name     string `json:"name"`
	Required bool   `json:"required,omitempty"`
}

type review struct {
	Name      string `json:"name,omitempty"`
	Value     string `json:"value"`
	Truncated bool   `json:"truncated,omitempty"`
}

// paramRefRE is a ${NAME} in a prompt, which Dagu leaves as it is.
var paramRefRE = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)\}`)

// fillPrompt fills the run's params into a prompt: ${NAME} becomes the
// value, and a name the run has no param of stays as it is.
func fillPrompt(prompt string, params map[string]string) string {
	return paramRefRE.ReplaceAllStringFunc(prompt, func(m string) string {
		if v, ok := params[m[2:len(m)-1]]; ok {
			return v
		}
		return m
	})
}

// waitsOf are the waits of a run's nodes: each step whose approval gate
// waits now. The engine keeps them; a run stopped or decided has none.
func waitsOf(nodes []daguNode, params map[string]string, canDecide bool) []wait {
	var out []wait
	for i := range nodes {
		n := &nodes[i]
		if n.Step.Approval == nil || word(n.StatusLabel) != "waiting" || len(out) == maxWaits {
			continue
		}
		required := map[string]bool{}
		for _, name := range n.Step.Approval.Required {
			required[name] = true
		}
		var inputs []waitInput
		for _, name := range n.Step.Approval.Input {
			if len(inputs) < maxWaitInputs && name != "" {
				inputs = append(inputs, waitInput{Name: clip(name, 128), Required: required[name]})
			}
		}
		out = append(out, wait{
			Step: n.Step.Name, Title: clip(n.Step.Name, 500),
			Prompt: clip(fillPrompt(n.Step.Approval.Prompt, params), maxPrompt),
			Since:  dagTime(n.FinishedAt), Inputs: inputs,
			Decisions: []string{"approve", "reject"}, CanDecide: canDecide,
		})
	}
	return out
}

// approval is workflow.v1's Approval: a wait already decided.
type approval struct {
	Step     string            `json:"step"`
	Title    string            `json:"title,omitempty"`
	Decision string            `json:"decision"`
	At       string            `json:"at,omitempty"`
	Inputs   map[string]string `json:"inputs,omitempty"`
	Reason   string            `json:"reason,omitempty"`
}

// approvalsOf are the decided approval gates of a run's nodes, in the
// order decided. Dagu records who decided as the plugin's own account, so
// who it was is left to kigumi's audit trail.
func approvalsOf(nodes []daguNode) []approval {
	var out []approval
	for i := range nodes {
		n := &nodes[i]
		if n.Step.Approval == nil || len(out) == maxWaits {
			continue
		}
		a := approval{Step: n.Step.Name, Title: clip(n.Step.Name, 500)}
		switch {
		case n.RejectedAt != "":
			a.Decision, a.At, a.Reason = "rejected", dagTime(n.RejectedAt), clip(n.RejectionReason, maxReason)
		case n.ApprovedAt != "":
			a.Decision, a.At = "approved", dagTime(n.ApprovedAt)
			for k, v := range n.ApprovalInputs {
				if len(a.Inputs) == maxWaitInputs || k == "" {
					break
				}
				if a.Inputs == nil {
					a.Inputs = map[string]string{}
				}
				a.Inputs[clip(k, 128)] = clip(v, 1000)
			}
		default:
			continue
		}
		out = append(out, a)
	}
	slices.SortStableFunc(out, func(x, y approval) int { return strings.Compare(x.At, y.At) })
	return out
}

// reviewOf is what a waiting step made, its output variable, for the
// person deciding; nil when it made none or Dagu can't say.
func (s *server) reviewOf(ctx context.Context, c *config, dag, id, step string) *review {
	var ans struct {
		OutputVariable *struct {
			Name      string `json:"name"`
			Value     string `json:"value"`
			Truncated bool   `json:"truncated"`
		} `json:"outputVariable"`
	}
	if s.daguGet(ctx, c, runPath(dag, id)+"/steps/"+url.PathEscape(step)+"/outputs", &ans) != nil || ans.OutputVariable == nil {
		return nil
	}
	v := ans.OutputVariable
	r := &review{Name: clip(v.Name, 256), Value: v.Value, Truncated: v.Truncated}
	if len(r.Value) > maxReview {
		r.Value, r.Truncated = clip(r.Value, maxReview), true
	}
	return r
}

// runNodes are a run's nodes and params, as its details have them.
func (s *server) runNodes(ctx context.Context, c *config, dag, id string) ([]daguNode, map[string]string, error) {
	var raw struct {
		Details struct {
			Params string     `json:"params"`
			Nodes  []daguNode `json:"nodes"`
		} `json:"dagRunDetails"`
	}
	if err := s.daguRun(ctx, c, dag, id, &raw); err != nil {
		return nil, nil, err
	}
	return raw.Details.Nodes, parseParams(raw.Details.Params), nil
}

// decideRequest is the body of decideWait.
type decideRequest struct {
	Entity   string            `json:"entity"`
	Decision string            `json:"decision"`
	Inputs   map[string]string `json:"inputs"`
	Reason   string            `json:"reason"`
}

// handleDecide serves decideWait: approves or rejects a step of one of the
// entity's runs that waits on a person, in Dagu, which keeps the wait.
func (s *server) handleDecide(w http.ResponseWriter, r *http.Request) {
	c, identity, ok := s.caller(w, r)
	if !ok {
		return
	}
	dag, id, ok := runOf(w, r)
	if !ok {
		return
	}
	stepName := r.PathValue("step")
	var req decideRequest
	dec := json.NewDecoder(io.LimitReader(r.Body, maxDecideBody))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil || dec.More() || (req.Decision != "approve" && req.Decision != "reject") ||
		len(req.Reason) > maxReason || len(req.Inputs) > maxWaitInputs || slices.ContainsFunc(slices.Collect(maps.Values(req.Inputs)), func(v string) bool { return len(v) > maxInput }) {
		writeError(w, http.StatusBadRequest, "bad_request", "the body must be {entity, decision: approve or reject, inputs?, reason?}, a reason of at most 500 characters")
		return
	}
	if req.Decision == "reject" && len(req.Inputs) > 0 {
		writeError(w, http.StatusBadRequest, "bad_request", "inputs are only for approving")
		return
	}
	sc, ok := s.openScope(w, r, c, identity, req.Entity)
	if !ok {
		return
	}
	perms, ok := s.permit(w, r, sc, permWaitUse, workflowruns.PermRunRead, workflowruns.PermRunStop, workflowruns.PermRunStart, workflowruns.PermRunDelete)
	if !ok {
		return
	}
	if !perms[permWaitUse] {
		writeError(w, http.StatusForbidden, "forbidden", "You don't have permission to approve or reject this entity's workflow runs.")
		return
	}
	run, ok := s.ownRun(w, r, sc, dag, id)
	if !ok {
		return
	}
	nodes, params, err := s.runNodes(r.Context(), c, dag, id)
	if err != nil {
		daguFailed(w, r, err)
		return
	}
	i := slices.IndexFunc(waitsOf(nodes, params, true), func(wt wait) bool { return wt.Step == stepName })
	if i < 0 {
		writeError(w, http.StatusConflict, "not_waiting", "The run isn't waiting at "+clip(stepName, 100)+" any more.")
		return
	}
	startedBy := ""
	if info, ok := s.info(r.Context(), c, run, nil); ok {
		startedBy = info.StartedBy
	}
	may, err := s.mayDecide(r.Context(), identity, sc, run, startedBy, req.Decision)
	switch {
	case err != nil:
		slog.WarnContext(r.Context(), "permission check failed", "err", err)
		writeError(w, http.StatusServiceUnavailable, "permission_unavailable", "permissions cannot be checked")
		return
	case !may:
		writeError(w, http.StatusForbidden, "forbidden", "A policy forbids deciding this run's approval.")
		return
	}
	body := map[string]any{"reason": req.Reason}
	if req.Decision == "approve" {
		inputs := req.Inputs
		if inputs == nil {
			inputs = map[string]string{}
		}
		body = map[string]any{"inputs": inputs}
	}
	status, msg, err := s.dagu(r.Context(), c, http.MethodPost, runPath(dag, id)+"/steps/"+url.PathEscape(stepName)+"/"+req.Decision, body, nil)
	switch {
	case err != nil:
		slog.WarnContext(r.Context(), "Dagu decision failed", "dag", dag, "run", id, "err", err)
		writeError(w, http.StatusServiceUnavailable, "dagu_error", "Dagu is unreachable")
		return
	case status == http.StatusBadRequest && strings.Contains(msg, "not waiting"), status == http.StatusConflict, status == http.StatusNotFound:
		writeError(w, http.StatusConflict, "not_waiting", "The run isn't waiting at "+clip(stepName, 100)+" any more.")
		return
	case status == http.StatusBadRequest:
		writeError(w, http.StatusBadRequest, "invalid_inputs", "Dagu: "+clip(msg, 300))
		return
	case status == http.StatusServiceUnavailable:
		// Dagu kept the approval but couldn't resume the run yet: it
		// resumes it once it can.
		slog.WarnContext(r.Context(), "Dagu kept the approval but couldn't resume the run", "dag", dag, "run", id)
	case status < 200 || status >= 300:
		writeError(w, http.StatusServiceUnavailable, "dagu_error", "Dagu answered "+http.StatusText(status))
		return
	}
	slog.InfoContext(r.Context(), "run wait decided", "entity", sc.ref, "dag", dag, "run", id, "step", stepName, "decision", req.Decision)
	s.kickRuns()
	now := run
	if q, has, err := s.runQuery(r.Context(), sc); err == nil && has {
		if fresh, found, err := s.daguHasRun(r.Context(), c, q, dag, id); err == nil && found {
			now = fresh
		}
	}
	info, ok := s.info(r.Context(), c, now, perms)
	if !ok {
		writeError(w, http.StatusServiceUnavailable, "dagu_error", "malformed answer from Dagu")
		return
	}
	writeJSON(w, http.StatusOK, info)
}

// tellWaits tells the teams of the Workflows running each waiting run's
// DAG, once per wait, that it waits on a person, linked to the run. The
// watcher's lock is held.
func (s *server) tellWaits(ctx context.Context, c *config, now time.Time, w *watcher) {
	runs, err := s.listRuns(ctx, c, now.Add(-c.Notify.lookback), []string{"7"})
	if err != nil {
		slog.Warn("cannot list waiting workflow runs", "err", err)
		return
	}
	waiting := map[string]bool{}
	for i := range runs {
		r := &runs[i]
		if word(r.Status) != "waiting" {
			continue // the filter is Dagu's: not trusted
		}
		nodes, params, err := s.runNodes(ctx, c, r.Name, r.ID)
		if err != nil {
			slog.Warn("cannot read a waiting workflow run", "dag", r.Name, "run", r.ID, "err", err)
			// Not known now: what it told stays told.
			for k := range w.state.Waits {
				if strings.HasPrefix(k, r.Name+"/"+r.ID+"/") {
					waiting[k] = true
				}
			}
			continue
		}
		for _, wt := range waitsOf(nodes, params, false) {
			key := r.Name + "/" + r.ID + "/" + wt.Step + "@" + wt.Since
			waiting[key] = true
			if w.state.Waits[key] {
				continue
			}
			if err := s.tellWait(ctx, r, wt); err != nil {
				slog.Warn("cannot tell of a waiting workflow run", "dag", r.Name, "run", r.ID, "err", err)
				continue // told at the next check
			}
			if w.state.Waits == nil {
				w.state.Waits = map[string]bool{}
			}
			w.state.Waits[key] = true
		}
	}
	for k := range w.state.Waits {
		if !waiting[k] {
			delete(w.state.Waits, k)
		}
	}
}

// tellWait tells the teams of r's Workflows that it waits at wt: they are
// who approve it.
func (s *server) tellWait(ctx context.Context, r *daguRun, wt wait) error {
	workflows := s.workflowsOf(ctx, r.Name)
	var to []string
	for _, e := range workflows {
		to = append(to, teams(&e)...)
	}
	slices.Sort(to)
	to = slices.Compact(to)
	if len(to) == 0 {
		return nil
	}
	what, link := r.Name, ""
	labels := map[string]string{"dag": r.Name, "step": wt.Step}
	if len(workflows) > 0 {
		e := &workflows[0]
		what = cmp.Or(e.Metadata.Title, e.Metadata.Name)
		labels["workflow"] = workflowRef(e)
		link = s.runPage(ctx, e, r)
	}
	body := "Run " + r.ID + " waits at " + wt.Step + "."
	if wt.Prompt != "" {
		body = wt.Prompt + "\n" + body
	}
	return s.notify(ctx, map[string]any{"to": to, "topic": topicWaiting, "title": what + " waits for approval", "body": body + " Approve or reject it on the run's page.",
		"link": link, "severity": "warning", "dedupeKey": r.Name + "/" + r.ID + "/" + wt.Step + "/" + wt.Since, "labels": labels})
}

// mayDecide checks workflow.wait.use again for this run, with its labels,
// its entity and who started it as context, as runAction checks: a policy
// can tell a production run's approval, and keep people from approving
// their own. canDecide is this same check, so a page offers only what a
// decision would be allowed.
func (s *server) mayDecide(ctx context.Context, identity string, sc *runScope, run *dagRun, startedBy, decision string) (bool, error) {
	var ents workflowruns.Entities
	target := ""
	if !sc.isWorkflow() {
		target = strings.ToLower(sc.ref)
		ents.Add(target)
	}
	cx := workflowruns.Context(run.Labels, target, &ents, nil)
	cx["decision"] = decision
	// "" when Dagu didn't record who started it, as for a scheduled run.
	cx["startedBy"] = startedBy
	return s.authz.Allowed(ctx, identity, authzCheck(sc, permWaitUse, cx))
}

// canDecide says whether identity may approve run's waits, as deciding
// would check; false without the permission at all.
func (s *server) canDecide(ctx context.Context, identity string, sc *runScope, run *dagRun, startedBy string, held bool) bool {
	if !held {
		return false
	}
	may, err := s.mayDecide(ctx, identity, sc, run, startedBy, "approve")
	return err == nil && may
}
