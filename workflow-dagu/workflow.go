package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/authz"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/catalog"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/entitymatch"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/permissions"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/workflowruns"
)

const (
	permRunStart = workflowruns.PermRunStart
	permWaitUse  = permissions.WorkflowWaitUse

	extensionCapability = "catalog-entity-ui.v1"
	// runsPlugin shows a run on the catalog page, when it is installed, in
	// the tab runsTabID.
	runsPlugin = "workflows"
	runsTabID  = "runs"

	maxAnswer = 4 << 20
	maxStart  = 64 << 10
)

var (
	nameRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)
	// dagRE and runIDRE bound what is put in Dagu's paths; both are
	// path-escaped as well.
	dagRE   = regexp.MustCompile(`^[^/\x00-\x1f\x7f]{1,255}$`)
	runIDRE = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,64}$`)
)

// field is a DAG param, as Dagu's paramDefs and workflow.v1 both have it.
type field struct {
	Name        string   `json:"name"`
	Title       string   `json:"title,omitempty"`
	Description string   `json:"description,omitempty"`
	Type        string   `json:"type"`
	Enum        []any    `json:"enum,omitempty"`
	Default     any      `json:"default,omitempty"`
	Required    bool     `json:"required,omitempty"`
	Minimum     *float64 `json:"minimum,omitempty"`
	Maximum     *float64 `json:"maximum,omitempty"`
	MinLength   *int     `json:"minLength,omitempty"`
	MaxLength   *int     `json:"maxLength,omitempty"`
	Pattern     string   `json:"pattern,omitempty"`
}

// call is what both operations start from: the Workflow, read as the user
// (entity) and in full for permission checks only (raw; see
// catalog.Client's Read).
type call struct {
	cfg      *config
	identity string
	entity   *entity
	raw      json.RawMessage
	dag      string
}

// begin reads the Workflow the request names and writes the error when it
// cannot.
func (s *server) begin(w http.ResponseWriter, r *http.Request) (*call, bool) {
	c := s.cfg.Load()
	if c == nil {
		writeError(w, http.StatusServiceUnavailable, "not_configured", "the plugin has no config yet")
		return nil, false
	}
	identity := r.Header.Get("X-Kigumi-Identity")
	if identity == "" {
		writeError(w, http.StatusUnauthorized, "unauthenticated", "the call must be made for a user")
		return nil, false
	}
	ns, name := r.PathValue("namespace"), r.PathValue("name")
	if !nameRE.MatchString(ns) || !nameRE.MatchString(name) {
		writeError(w, http.StatusBadRequest, "bad_ref", "malformed namespace or name")
		return nil, false
	}
	e, raw, code, err := s.entity(r.Context(), identity, ns, name)
	if err != nil {
		writeError(w, code, errorCode(code), err.Error())
		return nil, false
	}
	engine, _ := e.Spec["engine"].(string)
	dag, _ := e.Spec["workflow"].(string)
	if engine != s.name {
		writeError(w, http.StatusBadRequest, "wrong_engine", "the workflow's spec.engine is not "+s.name)
		return nil, false
	}
	if !dagRE.MatchString(dag) {
		writeError(w, http.StatusBadRequest, "bad_workflow", "the workflow's spec.workflow is not a DAG name")
		return nil, false
	}
	return &call{c, identity, e, raw, dag}, true
}

func errorCode(code int) string {
	switch code {
	case http.StatusNotFound:
		return "not_found"
	case http.StatusServiceUnavailable:
		return "unavailable"
	}
	return "upstream_error"
}

// entity reads a Workflow for the user: one they may not read is not
// found. It answers it as they read it, parsed and raw.
func (s *server) entity(ctx context.Context, identity, ns, name string) (*entity, json.RawMessage, int, error) {
	e, raw, code, err := s.entityOf(ctx, identity, "workflow:"+ns+"/"+name)
	if code == http.StatusNotFound {
		err = errors.New("no such workflow")
	}
	return e, raw, code, err
}

// entityOf reads the entity ref names (kind:namespace/name) for the user: one
// they may not read is not found. It answers it as they read it, parsed and
// raw; a permission check names it by ref, and the permission provider reads
// it in full. On failure code is the status to answer with.
func (s *server) entityOf(ctx context.Context, identity, ref string) (*entity, json.RawMessage, int, error) {
	if s.core == "" {
		return nil, nil, http.StatusServiceUnavailable, errors.New("core's address is not known")
	}
	raw, err := s.catalog.ReadAs(ctx, ref, identity)
	switch {
	case errors.Is(err, catalog.ErrNotFound):
		return nil, nil, http.StatusNotFound, errors.New("no such entity")
	case err != nil:
		slog.WarnContext(ctx, "cannot read an entity", "err", err)
		return nil, nil, http.StatusBadGateway, errors.New("the catalog cannot be read")
	}
	var e entity
	if err := json.Unmarshal(raw, &e); err != nil {
		return nil, nil, http.StatusBadGateway, errors.New("malformed answer from the catalog")
	}
	return &e, raw, 0, nil
}

// coreGet calls core with our token, for the user when identity is set, and
// reads a 200 answer into out. hdr are more header names and values.
func (s *server) coreGet(ctx context.Context, identity, path string, out any, hdr ...string) (int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.core+path, nil)
	if err != nil {
		return 0, err
	}
	for i := 0; i+1 < len(hdr); i += 2 {
		req.Header.Set(hdr[i], hdr[i+1])
	}
	req.Header.Set("Authorization", "Bearer "+s.coreToken)
	if identity != "" {
		req.Header.Set("X-Kigumi-Identity", identity)
	}
	resp, err := s.client.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return resp.StatusCode, nil
	}
	return resp.StatusCode, json.NewDecoder(io.LimitReader(resp.Body, maxAnswer)).Decode(out)
}

func (s *server) mayStart(ctx context.Context, c *call) (bool, error) {
	return s.may(ctx, c, permRunStart)
}

// mayStartRun checks workflow.run.start again for the run about to start,
// with its labels (key=value pairs) as context.labels, the entity it is
// started for as context.target, its entity fields as context.fields and
// every entity it touches, the target and the fields' among them, as
// context.entities, each by ref (the permission provider reads them in
// full), so a policy can tell a production run from others.
func (s *server) mayStartRun(ctx context.Context, c *call, labels []string, t *target, ents *workflowruns.Entities, fields map[string]any, repository bool) (bool, error) {
	var ref string
	if t != nil {
		ref = t.ref
	}
	cx := workflowruns.Context(labels, ref, ents, fields)
	cx["trigger"] = "manual"
	if repository {
		cx["trigger"] = string(workflowruns.TriggerRepository)
	}
	return s.authz.Allowed(ctx, c.identity, s.check(c, permRunStart, cx))
}

// may checks perm on the Workflow for the user.
func (s *server) may(ctx context.Context, c *call, perm string) (bool, error) {
	return s.authz.Allowed(ctx, c.identity, s.check(c, perm, nil))
}

// check is perm on the Workflow, with the action's context if any.
func (s *server) check(c *call, perm string, cx map[string]any) authz.Check {
	return authz.Check{
		Permission: perm,
		Resource:   &authz.Resource{Type: "catalog-entity", Ref: "workflow:" + namespace(c.entity) + "/" + c.entity.Metadata.Name},
		Context:    cx,
	}
}

func namespace(e *entity) string {
	if e.Metadata.Namespace == "" {
		return "default"
	}
	return e.Metadata.Namespace
}

// handleDescribe answers with the fields of the Workflow's DAG.
func (s *server) handleDescribe(w http.ResponseWriter, r *http.Request) {
	c, ok := s.begin(w, r)
	if !ok {
		return
	}
	d, code, err := s.describe(r.Context(), c)
	if err != nil {
		writeError(w, code, errorCode(code), err.Error())
		return
	}
	may, err := s.mayStart(r.Context(), c)
	ans := map[string]any{"fields": formFields(d.fields), "canStart": may && err == nil,
		"engineHref": c.cfg.ExternalURL + "/dags/" + url.PathEscape(c.dag)}
	if d.dag.Suspended {
		ans["suspended"] = true
	}
	// Paused or resumed in Dagu since the status last looked: reported at
	// once, rather than at the next minute's look.
	s.mu.Lock()
	was, known := s.suspended[c.dag]
	s.mu.Unlock()
	if known && was != d.dag.Suspended {
		s.kickStatus(r.Context())
	}
	if t := s.triggerOf(d, c.entity); t != nil {
		ans["triggers"] = []*trigger{t}
	}
	writeJSON(w, http.StatusOK, ans)
}

// dagAnswer is what Dagu says of a DAG, the part used here.
type dagAnswer struct {
	DAG struct {
		ParamDefs []field  `json:"paramDefs"`
		Labels    []string `json:"labels"` // key=value, or a key alone
		Schedule  []struct {
			Expression string `json:"expression"`
			At         string `json:"at"`
			Calendar   string `json:"calendar"`
		} `json:"schedule"`
		UpcomingRuns []struct {
			Time     string `json:"time"`
			Timezone string `json:"timezone"`
		} `json:"upcomingRuns"`
		UpcomingRunsHold string `json:"upcomingRunsHold"`
		Preconditions    []struct {
			Condition string `json:"condition"`
		} `json:"preconditions"`
	} `json:"dag"`
	Suspended bool `json:"suspended"`
}

// described is a DAG as describeWorkflow answers it.
type described struct {
	fields []field
	dag    *dagAnswer
}

// trigger is workflow.v1's.
type trigger struct {
	ID          string   `json:"id"`
	Type        string   `json:"type"`
	Title       string   `json:"title,omitempty"`
	Description string   `json:"description,omitempty"`
	Crons       []string `json:"crons,omitempty"`
	Timezone    string   `json:"timezone,omitempty"`
	Suspended   bool     `json:"suspended"`
	Gated       *bool    `json:"gated,omitempty"`
	Upcoming    []string `json:"upcoming,omitempty"`
}

// triggerOf is d's trigger with whether its runs ask the gate of the
// Workflow e, nil without a schedule.
func (s *server) triggerOf(d *described, e *entity) *trigger {
	t := d.trigger()
	if t != nil && e != nil {
		gated := d.gatedFor(e)
		t.Gated = &gated
	}
	return t
}

const (
	// scheduleTrigger is the id of the one trigger a DAG has.
	scheduleTrigger = "schedule"

	maxCrons    = 10
	maxCronLen  = 200
	maxUpcoming = 5
	maxDescLen  = 1000
)

// trigger is the DAG's schedule as one trigger, nil without one: Dagu
// suspends a DAG's schedule as a whole. Its cron entries are the crons;
// one-off and calendar entries are told in words. Upcoming runs are left
// out while none of them will start.
func (d *described) trigger() *trigger {
	a := d.dag
	if len(a.DAG.Schedule) == 0 {
		return nil
	}
	t := &trigger{ID: scheduleTrigger, Type: "cron", Title: "Schedule", Suspended: a.Suspended || a.DAG.UpcomingRunsHold == "suspended"}
	var notes []string
	for _, e := range a.DAG.Schedule {
		switch {
		case e.At != "":
			notes = append(notes, "Once at "+e.At+".")
		case e.Expression != "" && len(e.Expression) <= maxCronLen && len(t.Crons) < maxCrons:
			t.Crons = append(t.Crons, e.Expression)
			if e.Calendar != "" {
				notes = append(notes, e.Expression+" fires on the business days of calendar "+e.Calendar+".")
			}
		}
	}
	if a.DAG.UpcomingRunsHold == "schedulerPaused" {
		notes = append(notes, "Dagu's scheduler is paused, so it starts no runs.")
	}
	if desc := strings.Join(notes, " "); utf8.RuneCountInString(desc) <= maxDescLen {
		t.Description = desc
	} else {
		t.Description = string([]rune(desc)[:maxDescLen-1]) + "…"
	}
	if len(a.DAG.UpcomingRuns) > 0 {
		t.Timezone = a.DAG.UpcomingRuns[0].Timezone
	}
	if !t.Suspended && a.DAG.UpcomingRunsHold == "" {
		for _, u := range a.DAG.UpcomingRuns[:min(len(a.DAG.UpcomingRuns), maxUpcoming)] {
			t.Upcoming = append(t.Upcoming, u.Time)
		}
	}
	return t
}

// fields reads the named params of the DAG; positional ones have no name to
// show or to send.
func (s *server) fields(ctx context.Context, c *call) ([]field, int, error) {
	d, code, err := s.describe(ctx, c)
	if err != nil {
		return nil, code, err
	}
	return d.fields, 0, nil
}

// describe reads the DAG from Dagu.
func (s *server) describe(ctx context.Context, c *call) (*described, int, error) {
	var ans dagAnswer
	status, _, err := s.dagu(ctx, c.cfg, http.MethodGet, "/api/v1/dags/"+url.PathEscape(c.dag), nil, &ans)
	switch {
	case err != nil:
		return nil, http.StatusBadGateway, errors.New("Dagu is unreachable")
	case status == http.StatusNotFound:
		return nil, http.StatusNotFound, fmt.Errorf("Dagu has no workflow %s", c.dag)
	case status != http.StatusOK:
		return nil, http.StatusBadGateway, fmt.Errorf("Dagu answered %s", http.StatusText(status))
	}
	out := slices.DeleteFunc(ans.DAG.ParamDefs, func(f field) bool { return f.Name == "" })
	if out == nil {
		out = []field{}
	}
	return &described{out, &ans}, 0, nil
}

// handleStart checks the user and the values, then starts the run. Dagu
// refuses an id it already has, which is a repeated submit: the same answer.
func (s *server) handleStart(w http.ResponseWriter, r *http.Request) {
	c, ok := s.begin(w, r)
	if !ok {
		return
	}
	var req struct {
		ID     string         `json:"id"`
		Values map[string]any `json:"values"`
		Entity string         `json:"entity"`
		startTrigger
	}
	dec := json.NewDecoder(io.LimitReader(r.Body, maxStart))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "the body must be {id, values, entity}, with trigger, cause and triggerData for a trigger's run")
		return
	}
	if !runIDRE.MatchString(req.ID) {
		writeError(w, http.StatusBadRequest, "bad_run", "malformed run id")
		return
	}
	if req.Trigger == "" && (req.Cause != "" || req.TriggerData != nil) {
		writeError(w, http.StatusBadRequest, "bad_request", "cause and triggerData go with trigger")
		return
	}
	if req.Trigger != "" {
		if why := triggerProblem(c.entity, req.Trigger, subject(c.identity)); why != "" {
			writeError(w, http.StatusUnprocessableEntity, "bad_trigger", why)
			return
		}
	}
	// The entity the run is for, read as the user: one they cannot read is
	// refused, not dropped.
	var t *target
	if req.Entity != "" {
		var code int
		var err error
		if t, code, err = s.readTarget(r.Context(), c, req.Entity); err != nil {
			ecode := "upstream_error"
			if code == http.StatusUnprocessableEntity {
				ecode = "bad_entity"
			}
			writeError(w, code, ecode, err.Error())
			return
		}
	}
	may, err := s.mayStart(r.Context(), c)
	switch {
	case err != nil:
		slog.WarnContext(r.Context(), "permission check failed", "err", err)
		writeError(w, http.StatusServiceUnavailable, "permission_unavailable", "permissions cannot be checked")
		return
	case !may:
		writeError(w, http.StatusForbidden, "forbidden", "you don't have permission to start this workflow")
		return
	}
	fields, code, err := s.fields(r.Context(), c)
	if err != nil {
		writeError(w, code, errorCode(code), err.Error())
		return
	}
	if req.Values == nil {
		req.Values = map[string]any{}
	}
	if t != nil {
		if problems := enforcePrefill(c.entity, t, formFields(fields), req.Values); len(problems) > 0 {
			writeInvalid(w, "some values differ from what "+t.ref+" sets", problems)
			return
		}
	}
	resolved, ok := s.resolveFields(w, r.Context(), c, t, formFields(fields), req.Values)
	if !ok {
		return
	}
	params, problems := validate(formFields(fields), req.Values)
	if len(problems) > 0 {
		writeInvalid(w, "some values do not fit the workflow", problems)
		return
	}
	resolved.send(params)
	s.addRunParams(r.Context(), c, fields, t, params)
	if slices.ContainsFunc(fields, func(f field) bool { return f.Name == paramTrigger }) {
		params[paramTrigger] = triggerParam(req.TriggerData)
	}
	c.entity.values = labelValues(fields, params)
	c.entity.entities = resolved.AsUser
	stamped, err := s.stampLabels(r.Context(), c, t)
	if err != nil {
		writeError(w, http.StatusUnprocessableEntity, "bad_label", err.Error())
		return
	}
	labels, tied, err := runLabels(stamped, c.cfg.labels, c.entity)
	if err != nil {
		writeError(w, http.StatusUnprocessableEntity, "bad_label", err.Error())
		return
	}
	if by := startedBy(c.identity); by != "" {
		labels = append(labels, startedByLabel+"="+by)
	}
	labels = append(labels, workflowLabel+"="+namespace(c.entity)+"/"+c.entity.Metadata.Name)
	if req.Trigger != "" {
		labels = append(labels, triggerLabel+"="+req.Trigger)
	}
	var ents workflowruns.Entities
	if t != nil {
		ents.Add(t.ref)
	}
	for _, ref := range resolved.Refs {
		ents.Add(ref)
	}
	may, err = s.mayStartRun(r.Context(), c, labels, t, &ents, resolved.Context, req.Trigger != "")
	switch {
	case err != nil:
		slog.WarnContext(r.Context(), "permission check failed", "err", err)
		writeError(w, http.StatusServiceUnavailable, "permission_unavailable", "permissions cannot be checked")
		return
	case !may:
		writeError(w, http.StatusForbidden, "forbidden", "a policy forbids this run")
		return
	}
	b, err := json.Marshal(params)
	if err != nil {
		slog.ErrorContext(r.Context(), "cannot encode workflow params", "err", err)
		writeError(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	if t != nil {
		// What the run's events are about, besides its Workflow (live.go).
		if v := entityLabelValue(t.ref); v != "" {
			labels = append(labels, entityLabel+"="+v)
		}
	}
	body := map[string]any{"params": string(b), "dagRunId": req.ID, "labels": labels}
	status, msg, err := s.dagu(r.Context(), c.cfg, http.MethodPost, "/api/v1/dags/"+url.PathEscape(c.dag)+"/start", body, nil)
	switch {
	case err != nil:
		slog.WarnContext(r.Context(), "Dagu is unreachable", "dag", c.dag, "err", err)
		writeError(w, http.StatusBadGateway, "dagu_error", "Dagu is unreachable")
	case status >= 200 && status < 300, status == http.StatusConflict && strings.Contains(msg, "already exists"):
		attrs := []any{"dag", c.dag, "run", req.ID, "by", startedBy(c.identity)}
		if len(resolved.Limited) > 0 {
			// Values the user may only find: the record says which.
			attrs = append(attrs, "discovered", resolved.Limited)
		}
		slog.InfoContext(r.Context(), "workflow run started", attrs...)
		s.kickRuns()
		href, external := s.runLink(r.Context(), c, s.runsEntity(c, t, labels), tied, req.ID)
		// runId is the id the run operations take, which names the DAG too.
		writeJSON(w, http.StatusCreated, map[string]any{"id": req.ID, "href": href, "external": external, "runId": runID(c.dag, req.ID)})
	case status == http.StatusBadRequest:
		writeInvalid(w, "Dagu: "+msg, map[string]string{})
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		slog.WarnContext(r.Context(), "Dagu refused the plugin's key", "status", status)
		writeError(w, http.StatusBadGateway, "dagu_error", "Dagu refused the plugin's key")
	default:
		slog.WarnContext(r.Context(), "Dagu refused the run", "dag", c.dag, "status", status, "msg", msg)
		writeError(w, http.StatusBadGateway, "dagu_error", "Dagu answered "+http.StatusText(status))
	}
}

func writeInvalid(w http.ResponseWriter, msg string, fields map[string]string) {
	writeJSON(w, http.StatusUnprocessableEntity, map[string]any{"error": map[string]any{"code": "invalid_values", "message": msg, "fields": fields}})
}

// validate checks values against fields and returns the params to send, or
// what is wrong by field. A field left out, or empty, takes its default.
func validate(fields []field, values map[string]any) (map[string]any, map[string]string) {
	params, problems := map[string]any{}, map[string]string{}
	for name := range values {
		if !slices.ContainsFunc(fields, func(f field) bool { return f.Name == name }) {
			problems[name] = "not a field of this workflow"
		}
	}
	for _, f := range fields {
		v, given := values[f.Name]
		if v == nil || v == "" {
			given = false
		}
		if !given {
			if f.Required && f.Default == nil {
				problems[f.Name] = "required"
			}
			continue
		}
		if msg := check(f, v); msg != "" {
			problems[f.Name] = msg
			continue
		}
		params[f.Name] = v
	}
	return params, problems
}

// labelValues is what labels read of a run's values: params, and the default
// of a field left out, which Dagu fills in.
func labelValues(fields []field, params map[string]any) map[string]string {
	out := map[string]string{}
	for _, f := range fields {
		v, given := params[f.Name]
		if !given {
			v = f.Default
		}
		if t, ok := v.(string); ok {
			out[f.Name] = t
		} else if b, err := json.Marshal(v); v != nil && err == nil {
			out[f.Name] = string(b)
		}
	}
	return out
}

// check returns what is wrong with v for f, or "".
func check(f field, v any) string {
	switch f.Type {
	case "boolean":
		if _, ok := v.(bool); !ok {
			return "must be true or false"
		}
	case "integer", "number":
		n, ok := v.(float64)
		if !ok || f.Type == "integer" && n != math.Trunc(n) {
			return "must be a " + map[string]string{"integer": "whole number", "number": "number"}[f.Type]
		}
		if f.Minimum != nil && n < *f.Minimum {
			return fmt.Sprintf("must be at least %v", *f.Minimum)
		}
		if f.Maximum != nil && n > *f.Maximum {
			return fmt.Sprintf("must be at most %v", *f.Maximum)
		}
	default:
		t, ok := v.(string)
		if !ok {
			return "must be text"
		}
		n := utf8.RuneCountInString(t)
		if f.MinLength != nil && n < *f.MinLength {
			return fmt.Sprintf("must be at least %d characters", *f.MinLength)
		}
		if f.MaxLength != nil && n > *f.MaxLength {
			return fmt.Sprintf("must be at most %d characters", *f.MaxLength)
		}
		// Dagu checks the pattern as well, should Go not read it.
		if re, err := regexp.Compile(f.Pattern); f.Pattern != "" && err == nil && !re.MatchString(t) {
			return "does not have the right form"
		}
	}
	if len(f.Enum) > 0 && !slices.ContainsFunc(f.Enum, func(o any) bool { return fmt.Sprint(o) == fmt.Sprint(v) }) {
		return "not one of the choices"
	}
	return ""
}

// subject is who the identity token is about, as a user ref, or "". Core
// checked the token and sent it to us, so it is only read here.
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

// startedBy is the label value for who the identity token is about, or ""
// when it cannot be one.
func startedBy(identity string) string {
	v := strings.ToLower(strings.TrimPrefix(subject(identity), "user:"))
	if len(v) > maxLabelValue || !labelValueRE.MatchString(v) {
		return ""
	}
	return v
}

// runsEntity is t's entity if a run with labels shows on its page, and
// otherwise nil.
func (s *server) runsEntity(c *call, t *target, labels []string) *entity {
	if t == nil {
		return nil
	}
	pairs, ok, err := c.cfg.findPairs(t.e)
	if err != nil || !ok {
		return nil
	}
	for _, pair := range pairs {
		if !slices.Contains(labels, pair) {
			return nil
		}
	}
	return t.e
}

// runLink is where to see the run: on the page of the entity it was started
// for, or else of the Workflow, when the workflows plugin shows that entity's
// runs to this user, else in Dagu, which is external.
func (s *server) runLink(ctx context.Context, c *call, on *entity, tied bool, id string) (string, bool) {
	dag := url.PathEscape(c.dag)
	if on != nil {
		if tab := s.runsTab(ctx, c, on); tab != "" {
			return tab + s.runFragment(c.dag, id), false
		}
	}
	if tied {
		if tab := s.runsTab(ctx, c, c.entity); tab != "" {
			return tab + s.runFragment(c.dag, id), false
		}
	}
	return c.cfg.ExternalURL + "/dag-runs/" + dag + "/" + id, true
}

type provider struct {
	Name   string `json:"name"`
	Status string `json:"status"`
	Mount  string `json:"mount"`
}

// runFragment is what opens a run in the Runs tab: this engine and the run's
// id, as the tab takes them.
func (s *server) runFragment(dag, id string) string {
	return "#run=" + url.PathEscape(s.name) + "/" + url.PathEscape(runID(dag, id))
}

// runsTab is the path of e's Runs tab of the workflows plugin, or "" when there is none, for
// any reason: another link does instead.
func (s *server) runsTab(ctx context.Context, c *call, e *entity) string {
	providers := func(capability string) []provider {
		var ans struct {
			Items []provider `json:"items"`
		}
		if code, err := s.coreGet(ctx, c.identity, "/_kigumi/providers/"+capability, &ans); err != nil || code != http.StatusOK {
			return nil
		}
		return slices.DeleteFunc(ans.Items, func(p provider) bool { return p.Status != "ready" && p.Status != "degraded" })
	}
	if !slices.ContainsFunc(providers(extensionCapability), func(p provider) bool { return p.Name == runsPlugin }) {
		return ""
	}
	catalog := providers("catalog.v1")
	if len(catalog) == 0 || catalog[0].Mount == "" {
		return ""
	}
	var ans struct {
		Items []extension `json:"items"`
	}
	path := "/_kigumi/cap/" + extensionCapability + "@" + runsPlugin + "/extensions"
	// Asked as the catalog asks, applying not as it does.
	if code, err := s.coreGet(ctx, "", path, &ans, entitymatch.Header, "not"); err != nil || code != http.StatusOK {
		return ""
	}
	for _, x := range ans.Items {
		if x.Placement == "tab" && x.ID == runsTabID && x.Match.Check() == nil && s.selects(ctx, &x.Match, e) {
			return strings.TrimRight(catalog[0].Mount, "/") + "/" + strings.ToLower(e.Kind) + "/" + namespace(e) + "/" + e.Metadata.Name + "/-/" + runsPlugin + "/" + x.ID
		}
	}
	return ""
}

// extension is the part of a catalog-entity-ui.v1 extension used here.
type extension struct {
	ID        string            `json:"id"`
	Placement string            `json:"placement"`
	Match     entitymatch.Match `json:"match"`
}

// dagu calls Dagu with the configured key, read on each call so it can be
// rotated in place. It returns the status and, for a refusal, Dagu's
// message; a 200 answer is read into out when out is set.
func (s *server) dagu(ctx context.Context, c *config, method, path string, body, out any) (int, string, error) {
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
	if c.TokenFile != "" {
		tok, err := os.ReadFile(c.TokenFile)
		if err != nil {
			return 0, "", err
		}
		req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(string(tok)))
	}
	resp, err := s.client.Do(req)
	if err != nil {
		s.observeDagu(ctx, 0, err)
		return 0, "", err
	}
	defer resp.Body.Close()
	s.observeDagu(ctx, resp.StatusCode, nil)
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxAnswer))
	if err != nil {
		return 0, "", err
	}
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		if out != nil {
			if err := json.Unmarshal(raw, out); err != nil {
				return 0, "", err
			}
		}
		return resp.StatusCode, "", nil
	}
	var refusal struct {
		Message string `json:"message"`
	}
	json.Unmarshal(raw, &refusal)
	return resp.StatusCode, refusal.Message, nil
}
