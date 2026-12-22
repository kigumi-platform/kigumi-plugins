package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/workflowfields"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/catalog"
)

const (
	maxAnswer = 4 << 20
	maxStart  = 64 << 10

	// Page titles for fields no step names.
	onlyPage  = "Details"
	otherPage = "Other"
)

var (
	nameRE    = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)
	triggerRE = regexp.MustCompile(`^[A-Za-z0-9_.:-]{1,128}$`) // workflow.v1's
	// approvalIDRE is a waiting approval's id.
	approvalIDRE = regexp.MustCompile(`^[0-9a-f]{16}$`)
)

// entity is the part of a Workflow entity used here.
type entity struct {
	Metadata struct {
		Name        string `json:"name"`
		Namespace   string `json:"namespace"`
		Title       string `json:"title"`
		Description string `json:"description"`
	} `json:"metadata"`
	Spec struct {
		Type     string          `json:"type"`
		Engine   string          `json:"engine"`
		Steps    []step          `json:"steps"`
		Targets  json.RawMessage `json:"targets"` // see target.go
		Prefill  json.RawMessage `json:"prefill"`
		Fields   any             `json:"fields"`   // entity fields, see fields.go
		Suspend  *suspend        `json:"suspend"`  // see gate.go
		Triggers json.RawMessage `json:"triggers"` // repository triggers, see triggers.go
	} `json:"spec"`
}

// trigger is a trigger as workflow.v1 gives it; only what it documents is
// passed on.
type trigger struct {
	ID          string   `json:"id"`
	Type        string   `json:"type"`
	Title       string   `json:"title,omitempty"`
	Description string   `json:"description,omitempty"`
	Crons       []string `json:"crons,omitempty"`
	Timezone    string   `json:"timezone,omitempty"`
	Suspended   bool     `json:"suspended"`
	Pause       *pause   `json:"pause,omitempty"`
	CanSuspend  bool     `json:"canSuspend"`
	Gated       *bool    `json:"gated,omitempty"`
	Upcoming    []string `json:"upcoming,omitempty"`
}

// suspendView is the Workflow's spec.suspend for the page, and whether it
// holds now.
type suspendView struct {
	suspend
	Active bool `json:"active"`
}

// pause is workflow.v1's Pause, a paused trigger's.
type pause struct {
	Outside bool    `json:"outside"`
	By      string  `json:"by,omitempty"`
	At      *string `json:"at,omitempty"`
	Reason  string  `json:"reason,omitempty"`
	Until   *string `json:"until,omitempty"`
}

// engine is the engine a workflow runs on, for the page: its plugin's
// title, as core names it, and where to see the workflow there.
type engine struct {
	Title string `json:"title"`
	Href  string `json:"href,omitempty"`
}

// maxTriggers is workflow.v1's bound, kept whatever an engine answers.
const maxTriggers = 50

type step struct {
	Title  string   `json:"title"`
	Fields []string `json:"fields"`
}

// field is a form field as workflow.v1 gives it; only its name matters here.
type field = map[string]any

// page is one page of a workflow's form.
type page struct {
	Title  string  `json:"title"`
	Fields []field `json:"fields"`
}

// listItem is a workflow in the list.
type listItem struct {
	Namespace   string `json:"namespace"`
	Name        string `json:"name"`
	Title       string `json:"title"`
	Description string `json:"description,omitempty"`
	Type        string `json:"type,omitempty"` // what the list groups by
	Href        string `json:"href,omitempty"` // for an entity: its form for it
}

func (e *entity) item() listItem {
	title := e.Metadata.Title
	if title == "" {
		title = e.Metadata.Name
	}
	return listItem{e.Metadata.Namespace, e.Metadata.Name, title, e.Metadata.Description, e.Spec.Type, ""}
}

// serveAPI answers the page's calls below /api<mount>/workflows, all as the
// signed-in user.
func (s *server) serveAPI(w http.ResponseWriter, r *http.Request, rest string) {
	identity, ok := s.signedIn(w, r)
	if !ok {
		return
	}
	segs := strings.Split(strings.Trim(rest, "/"), "/")
	switch {
	case rest == "" && r.Method == http.MethodGet:
		s.handleList(w, r, identity)
	case len(segs) == 2 && r.Method == http.MethodGet && validRef(segs):
		s.handleWorkflow(w, r, identity, segs[0], segs[1])
	case len(segs) == 3 && segs[2] == "runs" && r.Method == http.MethodPost && validRef(segs):
		s.handleStart(w, r, identity, segs[0], segs[1])
	case len(segs) == 4 && segs[2] == "triggers" && segs[3] == "activity" && r.Method == http.MethodGet && validRef(segs):
		s.handleTriggerActivity(w, r, identity, segs[0], segs[1])
	case len(segs) == 4 && segs[2] == "triggers" && segs[3] == "approvals" && r.Method == http.MethodGet && validRef(segs):
		s.handleApprovals(w, r, identity, segs[0], segs[1])
	case len(segs) == 5 && segs[2] == "triggers" && segs[3] == "approvals" && r.Method == http.MethodPost && validRef(segs) && approvalIDRE.MatchString(segs[4]):
		s.handleDecideApproval(w, r, identity, segs[0], segs[1], segs[4])
	case len(segs) == 3 && segs[2] == "gate" && r.Method == http.MethodGet && validRef(segs):
		s.handleGate(w, r, identity, segs[0], segs[1])
	case len(segs) == 5 && segs[2] == "triggers" && segs[4] == "suspended" && r.Method == http.MethodPut && validRef(segs) && triggerRE.MatchString(segs[3]):
		s.handleSuspend(w, r, identity, segs[0], segs[1], segs[3])
	default:
		writeError(w, http.StatusNotFound, "not_found", "no such endpoint")
	}
}

// signedIn gives the user's identity, or writes the error.
func (s *server) signedIn(w http.ResponseWriter, r *http.Request) (string, bool) {
	identity := r.Header.Get("X-Kigumi-Identity")
	if identity == "" {
		writeError(w, http.StatusUnauthorized, "unauthenticated", "sign in to use workflows")
		return "", false
	}
	if s.core == "" {
		writeError(w, http.StatusServiceUnavailable, "unavailable", "core's address is not known")
		return "", false
	}
	return identity, true
}

func validRef(segs []string) bool {
	return nameRE.MatchString(segs[0]) && nameRE.MatchString(segs[1])
}

// listWorkflows reads the Workflows the user may read, or writes the error.
func (s *server) listWorkflows(w http.ResponseWriter, r *http.Request, identity string) ([]entity, bool) {
	cat := &catalog.Client{Core: s.core, Token: s.coreToken, HTTP: s.client}
	out := []entity{}
	var bad error
	_, err := cat.List(r.Context(), catalog.Query{Kind: "Workflow"}, identity, func(b json.RawMessage) {
		var e entity
		if err := json.Unmarshal(b, &e); err != nil {
			bad = err
			return
		}
		out = append(out, e)
	})
	if err == nil {
		err = bad
	}
	if err != nil {
		slog.WarnContext(r.Context(), "cannot read the catalog", "err", err)
		writeError(w, http.StatusBadGateway, "catalog_error", "the catalog cannot be read")
		return nil, false
	}
	return out, true
}

// handlePresence answers catalog-entity-ui.v1's presence call: whether a
// Workflow the user may read is for the entity, and whether some engine has
// runs of it. What cannot be told is left out, so the catalog shows it.
func (s *server) handlePresence(w http.ResponseWriter, r *http.Request) {
	identity := r.Header.Get("X-Kigumi-Identity")
	st := s.settings.Load()
	if identity == "" || s.core == "" || st == nil {
		writeError(w, http.StatusServiceUnavailable, "unavailable", "asked without a user, or core's address is not known")
		return
	}
	ref := r.URL.Query().Get("entity")
	if ref == "" {
		writeError(w, http.StatusBadRequest, "bad_entity", "entity must be kind:namespace/name")
		return
	}
	t, ok := s.readTarget(w, r, identity, ref)
	if !ok {
		return
	}
	// The engines are asked while the catalog is read: the catalog waits.
	var runs, known bool
	var wg sync.WaitGroup
	if matches(st.runs, t) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			runs, known = s.runsPresent(r.Context(), identity, ref)
		}()
	}
	items := map[string]any{}
	if st.tab != nil && matches(st.tab, t) {
		all, ok := s.listWorkflows(w, r, identity)
		if !ok {
			wg.Wait()
			return
		}
		ask := s.askerFor(r.Context(), identity, t)
		present := slices.ContainsFunc(all, func(e entity) bool { return e.appliesTo(t, ask) })
		items["workflows"] = map[string]bool{"present": present}
	}
	wg.Wait()
	if known {
		items[runsCardID] = map[string]bool{"present": runs}
		items[runsTabID] = map[string]bool{"present": runs}
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (s *server) handleList(w http.ResponseWriter, r *http.Request, identity string) {
	t, ok := s.targetOf(w, r, identity)
	if !ok {
		return
	}
	all, ok := s.listWorkflows(w, r, identity)
	if !ok {
		return
	}
	items := make([]listItem, 0, len(all))
	ask := s.askerFor(r.Context(), identity, t)
	for i := range all {
		e := &all[i]
		if t != nil && !e.appliesTo(t, ask) {
			continue
		}
		item := e.item()
		if t != nil {
			item.Href = mountPrefix(r) + "/" + url.PathEscape(item.Namespace) + "/" + url.PathEscape(item.Name) + "?entity=" + url.QueryEscape(t.ref())
		}
		items = append(items, item)
	}
	slices.SortFunc(items, func(a, b listItem) int { return strings.Compare(strings.ToLower(a.Title), strings.ToLower(b.Title)) })
	categories := []category{}
	if st := s.settings.Load(); st != nil {
		categories = st.categories
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items, "categories": categories})
}

// loadWorkflow reads the Workflow as the user: core's status when it is not
// 200, and an error when core cannot be reached or answers what is not an
// entity.
func (s *server) loadWorkflow(ctx context.Context, identity, ns, name string) (*entity, int, error) {
	code, body, err := s.coreCall(ctx, http.MethodGet, identity, "/_kigumi/cap/catalog.v1/entities/workflow/"+url.PathEscape(ns)+"/"+url.PathEscape(name), nil)
	if err != nil || code != http.StatusOK {
		return nil, code, err
	}
	var e entity
	if err := json.Unmarshal(body, &e); err != nil {
		return nil, code, err
	}
	return &e, code, nil
}

// workflowEntity reads the Workflow, or writes the error.
func (s *server) workflowEntity(w http.ResponseWriter, r *http.Request, identity, ns, name string) *entity {
	e, code, err := s.loadWorkflow(r.Context(), identity, ns, name)
	switch {
	case code == http.StatusNotFound && err == nil:
		writeError(w, http.StatusNotFound, "not_found", "no such workflow")
	case err != nil || code != http.StatusOK:
		slog.WarnContext(r.Context(), "cannot read the catalog", "status", code, "err", err)
		writeError(w, http.StatusBadGateway, "catalog_error", "the catalog cannot be read")
	case !nameRE.MatchString(e.Spec.Engine):
		writeError(w, http.StatusUnprocessableEntity, "bad_workflow", "the workflow has no spec.engine")
	default:
		return e
	}
	return nil
}

func enginePath(e *entity, ns, name string) string {
	return "/_kigumi/cap/workflow.v1@" + e.Spec.Engine + "/workflows/" + url.PathEscape(ns) + "/" + url.PathEscape(name)
}

// handleWorkflow answers with the form: the engine's fields on the entity's
// pages.
func (s *server) handleWorkflow(w http.ResponseWriter, r *http.Request, identity, ns, name string) {
	e := s.workflowEntity(w, r, identity, ns, name)
	if e == nil {
		return
	}
	t, ok := s.targetOf(w, r, identity)
	if !ok {
		return
	}
	if t != nil && !e.appliesTo(t, s.askerFor(r.Context(), identity, t)) {
		writeError(w, http.StatusNotFound, "not_found", "this workflow is not for that entity")
		return
	}
	code, body, err := s.coreCall(r.Context(), http.MethodGet, identity, enginePath(e, ns, name), nil)
	if err != nil {
		slog.WarnContext(r.Context(), "workflow engine is unreachable", "err", err)
		writeError(w, http.StatusBadGateway, "engine_error", "the workflow engine is unreachable")
		return
	}
	if code != http.StatusOK {
		relay(w, code, body)
		return
	}
	var ans struct {
		Fields     []field   `json:"fields"`
		CanStart   bool      `json:"canStart"`
		Triggers   []trigger `json:"triggers"`
		EngineHref string    `json:"engineHref"`
	}
	if err := json.Unmarshal(body, &ans); err != nil {
		slog.WarnContext(r.Context(), "malformed answer from the workflow engine", "err", err)
		writeError(w, http.StatusBadGateway, "engine_error", "malformed answer from the workflow engine")
		return
	}
	entityFields, err := e.entityFields()
	if err != nil {
		writeError(w, http.StatusUnprocessableEntity, "bad_workflow", err.Error())
		return
	}
	pickerFields, err := workflowfields.ParsePickers(map[string]any{"fields": e.Spec.Fields})
	if err != nil {
		writeError(w, http.StatusUnprocessableEntity, "bad_workflow", err.Error())
		return
	}
	s.markEntityFields(ans.Fields, entityFields)
	markPickerFields(ans.Fields, pickerFields, t)
	form := map[string]any{"workflow": e.item(), "pages": pages(e.Spec.Steps, ans.Fields), "canStart": ans.CanStart, "prefill": e.prefill(t)}
	if t != nil {
		form["entity"] = t.title()
	}
	en := engine{Title: s.engineTitle(r.Context(), identity, e.Spec.Engine)}
	// Only a web address is a link: never javascript: or the like.
	if u, err := url.Parse(ans.EngineHref); err == nil && (u.Scheme == "https" || u.Scheme == "http") && u.Host != "" {
		en.Href = ans.EngineHref
	}
	form["engine"] = en
	triggers := append(ans.Triggers[:min(len(ans.Triggers), maxTriggers)], s.ownTriggers(r.Context(), e, identity)...)
	if len(triggers) > 0 {
		form["triggers"] = triggers
	}
	if sp := e.Spec.Suspend; sp != nil {
		active, _ := e.suspendedAt(s.now())
		form["suspend"] = suspendView{suspend: *sp, Active: active}
	}
	writeJSON(w, http.StatusOK, form)
}

// engineTitle names the engine plugin as core does, by the title the
// operator gives it, else its own; its name when core does not say.
func (s *server) engineTitle(ctx context.Context, identity, name string) string {
	code, body, err := s.coreCall(ctx, http.MethodGet, identity, "/_kigumi/providers/workflow.v1", nil)
	var ans struct {
		Items []struct {
			Name  string `json:"name"`
			Title string `json:"title"`
		} `json:"items"`
	}
	if err != nil || code != http.StatusOK || json.Unmarshal(body, &ans) != nil {
		slog.WarnContext(ctx, "cannot list the workflow engines", "status", code, "err", err)
		return name
	}
	for _, p := range ans.Items {
		if p.Name == name && p.Title != "" {
			return p.Title
		}
	}
	return name
}

// pages arranges fields as steps say. A step's unknown field is left out; a
// field in no step goes on a last page, so none is out of reach.
func pages(steps []step, fields []field) []page {
	placed := map[string]bool{}
	byName := map[string]field{}
	for _, f := range fields {
		if n, _ := f["name"].(string); n != "" {
			byName[n] = f
		}
	}
	out := []page{}
	for _, st := range steps {
		p := page{st.Title, []field{}}
		for _, n := range st.Fields {
			if f, ok := byName[n]; ok && !placed[n] {
				placed[n] = true
				p.Fields = append(p.Fields, f)
			}
		}
		if len(p.Fields) > 0 {
			out = append(out, p)
		}
	}
	var rest []field
	for _, f := range fields {
		if n, _ := f["name"].(string); !placed[n] {
			rest = append(rest, f)
		}
	}
	if len(rest) > 0 {
		title := otherPage
		if len(out) == 0 {
			title = onlyPage
		}
		out = append(out, page{title, rest})
	}
	return out
}

// handleStart hands the run to the engine, which checks the user and the
// values itself. An engine that has the run's page here, which it says with
// runId, gets the run shown there, on the entity's runs tab, rather than in
// the engine.
func (s *server) handleStart(w http.ResponseWriter, r *http.Request, identity, ns, name string) {
	body, ok := requireJSON(w, r)
	if !ok {
		return
	}
	e := s.workflowEntity(w, r, identity, ns, name)
	if e == nil {
		return
	}
	code, ans, err := s.coreCall(r.Context(), http.MethodPost, identity, enginePath(e, ns, name)+"/runs", body)
	if err != nil {
		slog.WarnContext(r.Context(), "workflow engine is unreachable", "err", err)
		writeError(w, http.StatusBadGateway, "engine_error", "the workflow engine is unreachable")
		return
	}
	if code == http.StatusCreated {
		ans = s.linkRun(r.Context(), identity, e.Spec.Engine, ns, name, body, ans)
	}
	relay(w, code, ans)
}

// linkRun points a started run's answer at its page here, when it has one: on
// the entity the run was started for, else on the Workflow, whichever the
// engine shows the run through. The answer is the engine's otherwise.
func (s *server) linkRun(ctx context.Context, identity, engine, ns, name string, started, ans []byte) []byte {
	var out map[string]any
	if json.Unmarshal(ans, &out) != nil {
		return ans
	}
	runID, _ := out["runId"].(string)
	if _, has := out["runId"]; has && !runIDRE.MatchString(runID) {
		// Not an id of workflow.v1: not passed on.
		delete(out, "runId")
		if b, err := json.Marshal(out); err == nil {
			return b
		}
		return ans
	}
	if runID == "" {
		return ans
	}
	var req struct {
		Entity string `json:"entity"`
	}
	json.Unmarshal(started, &req)
	for _, ref := range []string{req.Entity, "workflow:" + ns + "/" + name} {
		if ref == "" {
			continue
		}
		if href := s.runPage(ctx, identity, engine, runID, ref); href != "" {
			out["href"], out["external"] = href, false
			if b, err := json.Marshal(out); err == nil {
				return b
			}
			return ans
		}
	}
	return ans
}

// handleSuspend hands a trigger's pause or resume to the engine, which
// checks the user itself.
func (s *server) handleSuspend(w http.ResponseWriter, r *http.Request, identity, ns, name, id string) {
	if strings.HasPrefix(id, repoTriggerPrefix) {
		s.handleOwnSuspend(w, r, identity, ns, name, id)
		return
	}
	s.forward(w, r, identity, ns, name, http.MethodPut, "/triggers/"+url.PathEscape(id)+"/suspended")
}

// forward passes a change to the Workflow's engine, at sub below its path.
// Only a JSON body is taken, which a form on another site cannot send.
func (s *server) forward(w http.ResponseWriter, r *http.Request, identity, ns, name, method, sub string) {
	body, ok := requireJSON(w, r)
	if !ok {
		return
	}
	e := s.workflowEntity(w, r, identity, ns, name)
	if e == nil {
		return
	}
	code, ans, err := s.coreCall(r.Context(), method, identity, enginePath(e, ns, name)+sub, body)
	if err != nil {
		slog.WarnContext(r.Context(), "workflow engine is unreachable", "err", err)
		writeError(w, http.StatusBadGateway, "engine_error", "the workflow engine is unreachable")
		return
	}
	relay(w, code, ans)
}

// relay passes on an answer of the engine, which is JSON.
func relay(w http.ResponseWriter, code int, body []byte) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	w.Write(body)
}

// core_ calls core for the user and returns the status and the body.
func (s *server) coreCall(ctx context.Context, method, identity, path string, body []byte) (int, []byte, error) {
	req, err := http.NewRequestWithContext(ctx, method, s.core+path, bytes.NewReader(body))
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Authorization", "Bearer "+s.coreToken)
	req.Header.Set("X-Kigumi-Identity", identity)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := s.client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	ans, err := io.ReadAll(io.LimitReader(resp.Body, maxAnswer))
	return resp.StatusCode, ans, err
}
