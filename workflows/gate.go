package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/authz"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/catalog"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/permissions"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/workflowfields"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/workflowsecrets"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/timezone"
)

// The run gate: the first thing a run does, before any of its steps, such
// as its engine workflow's first step, is ask whether it may go on (kigumi
// workflow gate). It may not while its Workflow's spec.suspend holds, for a
// run its schedule started, or while workflow.run.start is denied it, as a
// change freeze does: the same policy holds back people starting it and
// its schedule. kigumi never changes the engine for either, so it fights
// nobody who keeps the engine's settings; a run that asks no gate is not
// held back. A run started in kigumi was checked as the person then, and
// goes on.
//
// The gate is asked as an account the run holds a token of, a service
// account, which needs workflows.gate.use on the Workflow; the policy is
// asked about that account, with the run's trigger, labels and entities as
// context. Every answer is logged, and the last one is the Workflow's
// Admitted condition.

// permGateUse is the permission to ask a Workflow's run gate, named for
// the plugin.
func (s *server) permGateUse() string { return s.name + ".gate.use" }

const (
	permRunStart = permissions.WorkflowRunStart

	maxGateEntities = 20
	maxGateLabels   = 50
	maxGateLabel    = 1000

	admittedCondition = "Admitted"
	maxConditionText  = 500 // entity-status.v1's limit of a message
)

// gateTriggers are workflow.v1's triggers, what a gate may be asked about.
var gateTriggers = []string{"manual", "schedule", "retry", "rerun", "api", "repository", "other"}

// The reasons of a gate's answer, and of the Admitted condition.
const (
	gateStartedInKigumi = "StartedInKigumi"
	gateAllowed         = "Allowed"
	gateSuspended       = "Suspended"
	gateDenied          = "Denied"
	gateSecrets         = "SecretsUnusable"
)

// gateAnswer is the gate's answer.
type gateAnswer struct {
	Allowed bool   `json:"allowed"`
	Reason  string `json:"reason"`
	Message string `json:"message"`
	Trigger string `json:"trigger"`
	Rule    string `json:"rule,omitempty"`
	Until   string `json:"until,omitempty"`
	// Secrets is where the Workflow's spec.secrets are, when asked for and
	// the run may go on.
	Secrets *workflowsecrets.Locations `json:"secrets,omitempty"`
}

// suspend is a Workflow's spec.suspend.
type suspend struct {
	Enabled bool   `json:"enabled"`
	Reason  string `json:"reason,omitempty"`
	Until   string `json:"until,omitempty"`
}

// suspendedAt is whether e's scheduled runs are skipped at now, and the end
// of the suspend, zero for none. An until that cannot be read, which the
// schema does not let through, has no end.
func (e *entity) suspendedAt(now time.Time) (bool, time.Time) {
	s := e.Spec.Suspend
	if s == nil || !s.Enabled {
		return false, time.Time{}
	}
	until, err := time.Parse(time.RFC3339, s.Until)
	if s.Until == "" || err != nil {
		return true, time.Time{}
	}
	return now.Before(until), until
}

// gateRun is what the gate reads of a run from its engine.
type gateRun struct {
	Trigger   string            `json:"trigger"`
	StartedBy string            `json:"startedBy"`
	Labels    map[string]string `json:"labels"`
}

// handleGate answers whether a run of the Workflow ns/name may go on. It
// takes run, the run's workflow.v1 id, so its trigger and labels are read
// from its engine, or trigger, for an engine that cannot say; entity, any
// number of the entities it touches; label, key=value pairs, when run is
// not given; and secrets=true, to be told where the
// Workflow's secrets are: a run whose secrets can't be used may not go on.
func (s *server) handleGate(w http.ResponseWriter, r *http.Request, identity, ns, name string) {
	ctx := r.Context()
	q := r.URL.Query()
	runID, trigger := q.Get("run"), q.Get("trigger")
	switch {
	case (runID == "") == (trigger == ""):
		writeError(w, http.StatusBadRequest, "bad_request", "give run, the run's id in its engine, or trigger, not both")
		return
	case runID != "" && !runIDRE.MatchString(runID):
		writeError(w, http.StatusBadRequest, "bad_request", "run is not a run id")
		return
	case trigger != "" && !slices.Contains(gateTriggers, trigger):
		writeError(w, http.StatusBadRequest, "bad_request", "trigger must be one of "+strings.Join(gateTriggers, ", "))
		return
	case len(q["entity"]) > maxGateEntities:
		writeError(w, http.StatusBadRequest, "bad_request", "at most 20 entities")
		return
	case len(q["label"]) > maxGateLabels:
		writeError(w, http.StatusBadRequest, "bad_request", "at most 50 labels")
		return
	case runID != "" && len(q["label"]) > 0:
		writeError(w, http.StatusBadRequest, "bad_request", "a run's labels are its engine's: give label only with trigger")
		return
	}
	withSecrets := false
	switch q.Get("secrets") {
	case "true":
		withSecrets = true
	case "", "false":
	default:
		writeError(w, http.StatusBadRequest, "bad_request", "secrets is true or false")
		return
	}
	labels := map[string]string{}
	for _, l := range q["label"] {
		k, v, ok := strings.Cut(l, "=")
		if !ok || k == "" || len(l) > maxGateLabel {
			writeError(w, http.StatusBadRequest, "bad_request", "a label is key=value")
			return
		}
		labels[k] = v
	}

	ref := "workflow:" + ns + "/" + name
	cat := &catalog.Client{Core: s.core, Token: s.coreToken, HTTP: s.client}
	wf, err := cat.ReadAs(ctx, ref, identity)
	switch {
	case errors.Is(err, catalog.ErrNotFound):
		writeError(w, http.StatusNotFound, "not_found", "no such workflow")
		return
	case err != nil:
		slog.WarnContext(ctx, "cannot read the catalog", "err", err)
		s.gateErrors.WithLabelValues("catalog").Inc()
		writeError(w, http.StatusServiceUnavailable, "catalog_error", "the catalog cannot be read")
		return
	}
	var e entity
	if err := json.Unmarshal(wf, &e); err != nil || !nameRE.MatchString(e.Spec.Engine) {
		writeError(w, http.StatusUnprocessableEntity, "bad_workflow", "the workflow has no spec.engine")
		return
	}
	// The permission provider reads the entities by ref, in full.
	res := &authz.Resource{Type: "catalog-entity", Ref: ref}
	may, err := s.authz.Allowed(ctx, identity, authz.Check{Permission: s.permGateUse(), Resource: res})
	switch {
	case err != nil:
		slog.WarnContext(ctx, "permission check failed", "err", err)
		s.gateErrors.WithLabelValues("permission").Inc()
		writeError(w, http.StatusServiceUnavailable, "permission_unavailable", "permissions cannot be checked")
		return
	case !may:
		writeError(w, http.StatusForbidden, "forbidden", "you don't have permission to ask the gate of this workflow: it needs "+s.permGateUse())
		return
	}

	// answer writes ans, with the secrets' locations when they are asked for.
	answer := func(ans gateAnswer) {
		if ans.Allowed && withSecrets {
			var raw struct {
				Spec map[string]any `json:"spec"`
			}
			json.Unmarshal(wf, &raw) // it was read above
			l, err := workflowsecrets.Locate(ctx, s.calls(), ref, raw.Spec)
			var unusable *workflowsecrets.Unusable
			switch {
			case errors.As(err, &unusable):
				ans = gateAnswer{Reason: gateSecrets, Trigger: ans.Trigger, Message: err.Error()}
			case err != nil:
				slog.WarnContext(ctx, "cannot find where a workflow's secrets are", "workflow", ref, "err", err)
				s.gateErrors.WithLabelValues("secrets").Inc()
				writeError(w, http.StatusServiceUnavailable, "secrets_unavailable", workflowsecrets.Unavailable(err))
				return
			default:
				ans.Secrets = &l
			}
		}
		s.answerGate(ctx, w, ref, identity, runID, ans)
	}

	if runID != "" {
		run, code, err := s.readGateRun(ctx, identity, e.Spec.Engine, ref, runID)
		switch {
		case err != nil:
			slog.WarnContext(ctx, "workflow engine is unreachable", "engine", e.Spec.Engine, "err", err)
			s.gateErrors.WithLabelValues("engine").Inc()
			writeError(w, http.StatusServiceUnavailable, "engine_error", "the workflow engine is unreachable")
			return
		case code == http.StatusNotFound:
			writeError(w, http.StatusNotFound, "not_found", "the engine has no such run of this workflow")
			return
		case code != http.StatusOK:
			slog.WarnContext(ctx, "the workflow engine cannot tell of a run", "engine", e.Spec.Engine, "status", code)
			s.gateErrors.WithLabelValues("engine").Inc()
			writeError(w, http.StatusServiceUnavailable, "engine_error", "the workflow engine cannot tell of the run")
			return
		}
		if run.StartedBy != "" {
			answer(gateAnswer{Allowed: true, Reason: gateStartedInKigumi, Trigger: run.Trigger,
				Message: "Started in kigumi by " + run.StartedBy + ", who was checked then"})
			return
		}
		trigger = run.Trigger
		if !slices.Contains(gateTriggers, trigger) {
			trigger = "other"
		}
		labels = run.Labels
		if labels == nil {
			labels = map[string]string{}
		}
	}

	var entities []any
	for _, eref := range q["entity"] {
		got, err := cat.ReadAs(ctx, eref, identity)
		switch {
		case errors.Is(err, catalog.ErrNotFound):
			writeError(w, http.StatusUnprocessableEntity, "bad_entity", "no such entity, or you don't have permission to read it: "+eref)
			return
		case err != nil:
			slog.WarnContext(ctx, "cannot read the catalog", "err", err)
			s.gateErrors.WithLabelValues("catalog").Inc()
			writeError(w, http.StatusServiceUnavailable, "catalog_error", "the catalog cannot be read")
			return
		}
		// As the catalog names it, not as the caller spelled it.
		canonical, ok := workflowfields.EntityRef(got)
		if !ok {
			writeError(w, http.StatusServiceUnavailable, "catalog_error", "the catalog answered something that is not an entity for "+eref)
			return
		}
		entities = append(entities, authz.Entity(canonical))
	}

	now := s.now()
	suspended, until := e.suspendedAt(now)
	if trigger == "schedule" && suspended {
		ans := gateAnswer{Reason: gateSuspended, Trigger: trigger, Message: "Suspended in the Workflow"}
		if !until.IsZero() {
			ans.Until = until.Format(time.RFC3339)
			ans.Message += " until " + timezone.Format(until, timezone.Org())
		}
		if reason := e.Spec.Suspend.Reason; reason != "" {
			ans.Message += ": " + reason
		}
		answer(ans)
		return
	}
	cx := map[string]any{"trigger": trigger, "labels": labels}
	if len(entities) > 0 {
		cx["entities"] = entities
	}
	d, err := s.authz.Decide(ctx, identity, authz.Check{Permission: permRunStart, Resource: res, Context: cx})
	if err != nil {
		slog.WarnContext(ctx, "permission check failed", "err", err)
		s.gateErrors.WithLabelValues("permission").Inc()
		writeError(w, http.StatusServiceUnavailable, "permission_unavailable", "permissions cannot be checked")
		return
	}
	ans := gateAnswer{Allowed: d.Allow, Trigger: trigger, Rule: d.Reason}
	if d.Allow {
		ans.Reason, ans.Message = gateAllowed, "Allowed"
	} else {
		ans.Reason, ans.Message = gateDenied, permRunStart+" is denied"
	}
	if d.Reason != "" {
		ans.Message += " by " + d.Reason
	}
	if e.Spec.Suspend != nil && e.Spec.Suspend.Enabled && !until.IsZero() && !suspended {
		ans.Message += "; its suspend ended at " + timezone.Format(until, timezone.Org()) + ": remove spec.suspend"
	}
	answer(ans)
}

// readGateRun reads the run runID of the Workflow ref from its engine, as
// the caller, who needs workflow.run.read on it.
func (s *server) readGateRun(ctx context.Context, identity, engine, ref, runID string) (*gateRun, int, error) {
	path := "/_kigumi/cap/workflow.v1@" + engine + "/runs/" + url.PathEscape(runID) + "?" + url.Values{"entity": {ref}}.Encode()
	code, body, err := s.coreCall(ctx, http.MethodGet, identity, path, nil)
	if err != nil || code != http.StatusOK {
		return nil, code, err
	}
	var run gateRun
	if err := json.Unmarshal(body, &run); err != nil {
		return nil, code, err
	}
	return &run, code, nil
}

// answerGate logs the answer, makes it the Workflow's Admitted condition,
// and writes it.
func (s *server) answerGate(ctx context.Context, w http.ResponseWriter, ref, identity, runID string, ans gateAnswer) {
	ans.Message = clipText(ans.Message, maxConditionText)
	s.gateAnswers.WithLabelValues(ans.Reason).Inc()
	slog.InfoContext(ctx, "workflow run gate", "workflow", ref, "by", subject(identity), "run", runID, "trigger", ans.Trigger,
		"allowed", ans.Allowed, "reason", ans.Reason, "rule", ans.Rule)
	if s.status != nil {
		what := "A " + ans.Trigger + " run"
		switch {
		case runID != "" && ans.Trigger != "":
			what = "Run " + runID + ", by " + ans.Trigger + ","
		case runID != "":
			what = "Run " + runID
		}
		c := catalog.Condition{Type: admittedCondition, Status: "True", Reason: ans.Reason, Severity: catalog.SeverityInfo}
		verb := " went on"
		if !ans.Allowed {
			c.Status, verb = "False", " was skipped"
		}
		c.Message = clipText(what+verb+" at "+timezone.Format(s.now(), timezone.Org())+": "+ans.Message, maxConditionText)
		s.status.Report(ref, c)
	}
	writeJSON(w, http.StatusOK, ans)
}

// clipText cuts s to n characters, ending it with an ellipsis.
func clipText(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n-1]) + "…"
}

// subject is who the identity token is about, such as
// serviceaccount:default/deploy-bot, for logs; "" when it cannot be read.
func subject(identity string) string {
	parts := strings.Split(identity, ".")
	if len(parts) != 3 {
		return ""
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return ""
	}
	var claims struct {
		Sub string `json:"sub"`
	}
	if json.Unmarshal(raw, &claims) != nil {
		return ""
	}
	return claims.Sub
}
