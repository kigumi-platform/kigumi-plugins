package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/authz"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/catalog"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/permissions"
	catalogspec "kigumi.sadman.xyz/kigumi/spec/catalog"
)

// An event trigger starts runs on the delivery events tools send into
// kigumi (cdevents.v1): a service deployed, an incident detected. The
// plugin reads every such event as itself, so each trigger is asked as its
// service account: the account must read the entity the event is about and
// hold cdevents.event.read on it, or the event is as if it never came. An
// event a trigger doesn't take is only counted: the log of one team's
// Workflow is no place for another team's deployments.

const (
	deliveryEventsPath = "/_kigumi/cap/cdevents.v1/events"
	deliveryCursorFile = "cdevents-cursor"
	condDeliveries     = "DeliveryEvents"
)

// deliveryEvents are cdevents.v1's event types, which a trigger names
// without their cdevents. and version.
var deliveryEvents = func() []string {
	out := make([]string, len(catalogspec.TriggerEventTypes))
	for i, t := range catalogspec.TriggerEventTypes {
		out[i] = "cdevents." + t + ".v1"
	}
	return out
}()

// deliveryKind is what a trigger calls a delivery event's type, "" for
// another event.
func deliveryKind(typ string) string {
	if !slices.Contains(deliveryEvents, typ) {
		return ""
	}
	return strings.TrimSuffix(strings.TrimPrefix(typ, "cdevents."), ".v1")
}

// deliveryText says a type to people, after When.
var deliveryText = map[string]string{
	"pipelinerun.finished":  "a pipeline run finishes",
	"taskrun.finished":      "a task run finishes",
	"change.merged":         "a change is merged",
	"artifact.published":    "an artifact is published",
	"service.deployed":      "a service is deployed",
	"testsuiterun.finished": "a test suite run finishes",
	"incident.detected":     "an incident is detected",
	"incident.resolved":     "an incident is resolved",
}

// delivery is the part of a delivery event's data read here.
type delivery struct {
	Outcome     string `json:"outcome"`
	Name        string `json:"name"`
	URL         string `json:"url"`
	Repository  string `json:"repository"`
	ArtifactID  string `json:"artifactId"`
	Environment string `json:"environment"`
	Description string `json:"description"`
}

// deliveryData is what a run is told of a delivery event: the fields
// templates take, those the event has, and its data in full.
func deliveryData(ev scmEvent, dl delivery, t catalogspec.Trigger) map[string]any {
	d := map[string]any{"trigger": t.Name, "event": deliveryKind(ev.Type), "eventId": ev.ID, "entity": strings.ToLower(ev.Subject), "data": ev.Data}
	for k, v := range map[string]string{"outcome": dl.Outcome, "name": dl.Name, "url": dl.URL, "repositoryUrl": dl.Repository,
		"artifactId": dl.ArtifactID, "environment": dl.Environment, "description": dl.Description} {
		if v != "" {
			d[k] = v
		}
	}
	return d
}

// readDelivery reads a delivery event's data; false for one it can't.
func readDelivery(ctx context.Context, ev scmEvent) (dl delivery, ok bool) {
	if json.Unmarshal(ev.Data, &dl) != nil || ev.Subject == "" {
		slog.WarnContext(ctx, "ignoring a delivery event that cannot be read", "event", ev.ID, "type", ev.Type)
		return dl, false
	}
	return dl, true
}

// evaluateDelivery asks every event trigger about a delivery event.
func (e *evaluator) evaluateDelivery(ctx context.Context, ev scmEvent, wfs []triggerWorkflow) {
	dl, ok := readDelivery(ctx, ev)
	if !ok {
		return
	}
	for _, w := range wfs {
		for _, t := range w.triggers {
			switch {
			case t.Event == nil:
			case !slices.Contains(t.Event.Types, deliveryKind(ev.Type)):
				e.s.triggerDecisions.WithLabelValues(reasonNotListening).Inc()
			case !mayTake(w, t, strings.ToLower(ev.Subject)):
				e.s.triggerDecisions.WithLabelValues(reasonEntities).Inc()
			default:
				e.decide(ctx, ev, w, t, func(ctx context.Context) { e.considerDelivery(ctx, ev, dl, w, t) })
			}
		}
	}
}

// considerDelivery decides about one event the trigger may take (mayTake).
func (e *evaluator) considerDelivery(ctx context.Context, ev scmEvent, dl delivery, w triggerWorkflow, t catalogspec.Trigger) {
	subject := strings.ToLower(ev.Subject)
	count := func(reason string) { e.s.triggerDecisions.WithLabelValues(reason).Inc() }
	d := decision{Time: e.s.now().UTC(), Workflow: strings.ToLower(w.ref), Trigger: t.Name, Event: ev.ID, Type: deliveryKind(ev.Type),
		Subject: subject, Outcome: dl.Outcome, Environment: dl.Environment}
	fail := func(reason, msg string) {
		if undecided(ctx, reason) {
			return
		}
		count(reason)
		d.Reason, d.Message = reason, msg
		e.record(w, t, d)
	}
	// Whether the event is the trigger's isn't known without its account:
	// what is wrong with the account is kept once, not for every event
	// that might have been the trigger's.
	failAccount := func(reason, msg string) {
		if reason == reasonAccount && e.hasProblem(w.ref, t.Name, msg) {
			count(reason)
			return
		}
		fail(reason, msg)
	}
	if msg := unreadable(t); msg != "" {
		failAccount(reasonAccount, msg)
		return
	}
	account := accountRef(t.ServiceAccount)
	token, reason, msg := e.takeOn(ctx, w, account)
	if reason != "" {
		failAccount(reason, msg)
		return
	}

	cat := &catalog.Client{Core: e.s.core, Token: e.s.coreToken, HTTP: e.s.client}
	var raw json.RawMessage
	err := e.retry(ctx, func() error {
		var err error
		raw, err = cat.ReadAs(ctx, subject, token)
		if err != nil && !errors.Is(err, catalog.ErrNotFound) {
			return fmt.Errorf("%w: %v", errRetry, err)
		}
		return err
	})
	var tg target
	switch {
	case errors.Is(err, catalog.ErrNotFound), err == nil && catalog.Limited(raw):
		count(reasonEntityNotReadable)
		return
	case err != nil:
		fail(reasonStartFailed, unreachable(ctx, "Couldn't read the entity the event is about", err))
		return
	case json.Unmarshal(raw, &tg) != nil || tg.Metadata.Name == "":
		count(reasonEntityNotReadable)
		return
	}
	tg.Metadata.Namespace = cmp.Or(tg.Metadata.Namespace, "default")
	ask := &catalogAsker{ctx: ctx, cat: cat, identity: token, t: &tg}
	if len(t.Event.Entities) > 0 && !selects(t.Event.Entities, &tg, ask) || t.Target == "matchedEntities" && !w.e.appliesTo(&tg, ask) {
		count(reasonEntities)
		return
	}
	allowed, err := e.maySeeEvents(ctx, token, subject)
	switch {
	case err != nil:
		fail(reasonStartFailed, unreachable(ctx, "Couldn't check whether "+account+" may see the event", err))
		return
	case !allowed:
		// Nothing of the event is kept: the team may not see it.
		count(reasonEventNotReadable)
		e.problem(d.Workflow, t.Name, account+" can't see delivery events about every entity the trigger selects: grant it "+permissions.CDEventsEventRead+" on them, or select fewer")
		return
	}
	if suspended, _ := w.e.suspendedAt(e.s.now()); suspended {
		fail(reasonSuspended, "The Workflow is suspended")
		return
	}
	s := triggerStart{account: account, token: token, data: deliveryData(ev, dl, t), about: &tg, cause: ev.ID, id: ev.ID,
		key: deliveryKey(w, t, subject, d.Type, dl)}
	if t.Target == "matchedEntities" {
		s.forEntity = true
		d.Entity = subject
	}
	e.begin(ctx, w, t, s, d)
}

// maySeeEvents is whether an account may see delivery events about the
// entity ref names.
func (e *evaluator) maySeeEvents(ctx context.Context, token, ref string) (allowed bool, err error) {
	err = e.retry(ctx, func() error {
		var err error
		allowed, err = e.s.authz.Allowed(ctx, token, authz.Check{Permission: permissions.CDEventsEventRead, Resource: &authz.Resource{Type: "catalog-entity", Ref: ref}})
		if err != nil {
			return fmt.Errorf("%w: %v", errRetry, err)
		}
		return nil
	})
	return allowed, err
}

// mayTake is whether the trigger may take events about the entity ref
// names, from its selectors and the ref alone: a cheap first cut, before
// anything is read.
func mayTake(w triggerWorkflow, t catalogspec.Trigger, ref string) bool {
	may := func(raw json.RawMessage) bool {
		m, err := readTarget(raw)
		return err == nil && m.MayMatchRef(ref)
	}
	if len(t.Event.Entities) > 0 && !may(t.Event.Entities) {
		return false
	}
	if t.Target != "matchedEntities" {
		return true
	}
	var targets []json.RawMessage
	return json.Unmarshal(w.e.Spec.Targets, &targets) == nil && slices.ContainsFunc(targets, may)
}

// deliveryKey is the key an event trigger's run waits by. Its ref is what
// the event is of: the entity, the type, the environment and the name, so
// a deploy to staging never replaces a waiting one to production.
func deliveryKey(w triggerWorkflow, t catalogspec.Trigger, subject, kind string, dl delivery) string {
	base := triggerKey(w.ref, t.Name) + "#"
	if t.Concurrency.Key == keyEntity {
		return base + subject
	}
	return base + strings.Join([]string{subject, kind, dl.Environment, dl.Name}, "#")
}

// hasProblem says whether msg is the trigger's problem already.
func (e *evaluator) hasProblem(workflow, trigger, msg string) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.problems[strings.ToLower(workflow)][trigger] == trigger+": "+msg
}

// triggerStart is a run a trigger that isn't a repository's is about to
// start.
type triggerStart struct {
	account, token string
	data           map[string]any // what the run is told
	about          *target        // the entity templates and when read; nil for none
	forEntity      bool           // the run is for about
	cause          string         // what caused it, for the engine
	id             string         // what its id is made from, with the trigger
	key            string         // its concurrency key
}

// begin asks the trigger's when and the engine's form, then launches the
// run.
func (e *evaluator) begin(ctx context.Context, w triggerWorkflow, t catalogspec.Trigger, s triggerStart, d decision) {
	fail := func(reason, msg string) {
		if undecided(ctx, reason) {
			return
		}
		d.Reason, d.Message = reason, msg
		e.s.triggerDecisions.WithLabelValues(reason).Inc()
		e.record(w, t, d)
	}
	if t.When != "" {
		ok, err := evalWhen(t.When, whenData(s.data, nil), s.about)
		switch {
		case err != nil:
			fail(reasonConditionFailed, "Its when couldn't be worked out: "+err.Error())
			return
		case !ok:
			fail(reasonCondition, "Its when is false")
			return
		}
	}
	types, paused, err := e.fieldTypes(ctx, w, s.token)
	switch {
	case err != nil && errors.Is(err, errRetry):
		fail(reasonStartFailed, unreachable(ctx, "Couldn't read the workflow from its engine, "+w.e.Spec.Engine, err))
		return
	case err != nil:
		fail(reasonWorkflowNotReady, err.Error())
		return
	case paused:
		// Pausing is the engine's: kigumi reads it and starts nothing.
		fail(reasonPaused, "The workflow is paused in its engine, "+w.e.Spec.Engine+": nothing starts until it's resumed there")
		return
	}
	var run *target
	if s.forEntity {
		run = s.about
	}
	body := map[string]any{"id": runID(s.id, w.ref, t.Name, run), "values": withValues(t.With, s.about, s.data, types),
		"trigger": t.Name, "cause": s.cause, "triggerData": s.data}
	if run != nil {
		body["entity"] = run.ref()
	}
	d.Run, d.Engine = body["id"].(string), w.e.Spec.Engine
	e.launch(ctx, w, t, s.account, s.token, s.key, body, nil, d)
}

// ownReasons are the reasons whose messages are about the Workflow and its
// account, whatever the event.
var ownReasons = []string{reasonAccount, reasonSuspended, reasonPaused, reasonRateLimited, reasonWorkflowNotReady}

// hideDeliveries leaves out of decisions what their reader may not see of
// a delivery event: all but its type, unless they can read the entity
// (readable) and hold cdevents.event.read on it.
func (s *server) hideDeliveries(r *http.Request, identity string, items []decision, readable map[string]bool) {
	var (
		checks []authz.Check
		refs   = map[string]int{}
	)
	for _, d := range items {
		if _, seen := refs[d.Subject]; d.Subject != "" && readable[d.Subject] && !seen {
			refs[d.Subject] = len(checks)
			checks = append(checks, authz.Check{Permission: permissions.CDEventsEventRead, Resource: &authz.Resource{Type: "catalog-entity", Ref: d.Subject}})
		}
	}
	var allowed []bool
	if len(checks) > 0 {
		var err error
		if allowed, err = s.authz.AllowedBatch(r.Context(), identity, checks); err != nil {
			slog.WarnContext(r.Context(), "cannot check who may see delivery events; leaving them out", "err", err)
		}
	}
	for i := range items {
		d := &items[i]
		if d.Subject == "" {
			continue
		}
		if n, ok := refs[d.Subject]; !ok || n >= len(allowed) || !allowed[n] {
			d.Subject, d.Outcome, d.Environment, d.SubjectHidden = "", "", "", true
			if !slices.Contains(ownReasons, d.Reason) {
				d.Message = "" // it may tell of the event
			}
		}
	}
}

// eventSelectorProblem is what is wrong with an event trigger's entities,
// "" when nothing is.
func eventSelectorProblem(raw json.RawMessage) string {
	m, err := readTarget(raw)
	switch {
	case err != nil:
		return err.Error() + "; the trigger takes no event"
	case m.UsesIdentity():
		return "me and my-groups select nothing here: the events are read as the service account"
	}
	return ""
}
