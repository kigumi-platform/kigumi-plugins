package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"strings"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/authz"
)

// runDetail is one run with its steps, as the run page shows it. Only what
// the page needs is passed on: paths on Dagu's host (logs, working
// directories) and executor settings are left out.
type runDetail struct {
	DAG          string            `json:"dag"`
	ID           string            `json:"id"`
	Status       string            `json:"status"`
	QueuedAt     string            `json:"queuedAt,omitempty"`
	StartedAt    string            `json:"startedAt,omitempty"`
	FinishedAt   string            `json:"finishedAt,omitempty"`
	Trigger      string            `json:"trigger,omitempty"`
	TriggerActor string            `json:"triggerActor,omitempty"`
	Params       string            `json:"params,omitempty"`
	Labels       []string          `json:"labels"`
	Error        string            `json:"error,omitempty"`
	URL          string            `json:"url"`
	Steps        []step            `json:"steps"`
	Handlers     map[string]step   `json:"handlers"`
	Outputs      map[string]string `json:"outputs"`
	Refresh      refresh           `json:"refresh"`
	// Logs says whether the user may read the run's logs.
	Logs bool `json:"logs"`
}

// step is a node of the run: what the DAG says the step does, and how it
// went in this run.
type step struct {
	Name        string    `json:"name"`
	ID          string    `json:"id,omitempty"`
	Description string    `json:"description,omitempty"`
	Status      string    `json:"status"`
	StartedAt   string    `json:"startedAt,omitempty"`
	FinishedAt  string    `json:"finishedAt,omitempty"`
	RetryCount  int       `json:"retryCount,omitempty"`
	Error       string    `json:"error,omitempty"`
	Depends     []string  `json:"depends"`
	Commands    []command `json:"commands,omitempty"`
	Script      string    `json:"script,omitempty"`
	Output      string    `json:"output,omitempty"`
	Outputs     []string  `json:"outputs,omitempty"`
	Call        string    `json:"call,omitempty"`
	CallParams  string    `json:"callParams,omitempty"`
	SubRuns     []subRun  `json:"subRuns,omitempty"`
	Conditions  []string  `json:"preconditions,omitempty"`
	TimeoutSec  int       `json:"timeoutSec,omitempty"`
}

type command struct {
	Command string   `json:"command"`
	Args    []string `json:"args,omitempty"`
}

type subRun struct {
	ID     string `json:"id"`
	DAG    string `json:"dag,omitempty"`
	Params string `json:"params,omitempty"`
}

// daguNode is a node as Dagu answers it, the part read here.
type daguNode struct {
	Step struct {
		Name            string                  `json:"name"`
		ID              string                  `json:"id"`
		Description     string                  `json:"description"`
		Commands        []command               `json:"commands"`
		Script          string                  `json:"script"`
		Output          string                  `json:"output"`
		Outputs         []struct{ Name string } `json:"outputs"`
		Call            string                  `json:"call"`
		Params          string                  `json:"params"`
		Depends         []string                `json:"depends"`
		InferredDepends []string                `json:"inferredDepends"`
		Preconditions   []struct {
			Condition string `json:"condition"`
			Eval      string `json:"eval"`
			Expected  string `json:"expected"`
		} `json:"preconditions"`
		TimeoutSec int `json:"timeoutSec"`
	} `json:"step"`
	StatusLabel string `json:"statusLabel"`
	StartedAt   string `json:"startedAt"`
	FinishedAt  string `json:"finishedAt"`
	RetryCount  int    `json:"retryCount"`
	Error       string `json:"error"`
	SubRuns     []struct {
		DAGRunID string `json:"dagRunId"`
		DAGName  string `json:"dagName"`
		Params   string `json:"params"`
	} `json:"subRuns"`
}

func (n *daguNode) step() step {
	s := step{
		Name: n.Step.Name, ID: n.Step.ID, Description: n.Step.Description,
		Status: n.StatusLabel, StartedAt: dagTime(n.StartedAt), FinishedAt: dagTime(n.FinishedAt),
		RetryCount: n.RetryCount, Error: n.Error, Depends: []string{},
		Commands: n.Step.Commands, Script: n.Step.Script, Output: n.Step.Output,
		Call: n.Step.Call, CallParams: n.Step.Params, TimeoutSec: n.Step.TimeoutSec,
	}
	seen := map[string]bool{}
	for _, d := range append(n.Step.Depends, n.Step.InferredDepends...) {
		if !seen[d] {
			seen[d] = true
			s.Depends = append(s.Depends, d)
		}
	}
	for _, o := range n.Step.Outputs {
		s.Outputs = append(s.Outputs, o.Name)
	}
	for _, c := range n.Step.Preconditions {
		switch {
		case c.Expected != "" && c.Eval != "":
			s.Conditions = append(s.Conditions, c.Eval+" == "+c.Expected)
		case c.Expected != "":
			s.Conditions = append(s.Conditions, c.Condition+" == "+c.Expected)
		default:
			s.Conditions = append(s.Conditions, c.Condition)
		}
	}
	for _, r := range n.SubRuns {
		s.SubRuns = append(s.SubRuns, subRun{ID: r.DAGRunID, DAG: r.DAGName, Params: r.Params})
	}
	return s
}

// dagTime drops what Dagu sends for a time that has not come: "" or "-".
func dagTime(s string) string {
	if s == "-" {
		return ""
	}
	return s
}

// runTarget is what the run endpoints check first: the user may read the
// entity and its runs, and the run is one of the entity's.
type runTarget struct {
	st       *state
	identity string
	ref      string
	raw      json.RawMessage // the entity, for permission checks
	dag, id  string
}

// target reads and checks ref, dag and id of r's query. On failure it has
// answered.
func (s *server) target(w http.ResponseWriter, r *http.Request) (*runTarget, bool) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", "GET")
		writeError(w, http.StatusMethodNotAllowed, "method_not_allowed", "use GET")
		return nil, false
	}
	st, identity, ok := s.begin(w, r)
	if !ok {
		return nil, false
	}
	q := r.URL.Query()
	m := refRE.FindStringSubmatch(q.Get("ref"))
	dag, id := q.Get("dag"), q.Get("id")
	switch {
	case m == nil:
		writeError(w, http.StatusBadRequest, "bad_ref", "ref must be kind:namespace/name")
		return nil, false
	case !dagRE.MatchString(dag) || !runIDRE.MatchString(id):
		writeError(w, http.StatusBadRequest, "bad_run", "malformed workflow name or run id")
		return nil, false
	}
	e, raw, code, err := s.entity(r.Context(), identity, m[1], m[2], m[3])
	if err != nil {
		writeError(w, code, errorCode(code), err.Error())
		return nil, false
	}
	allowed, err := s.authz.Allowed(r.Context(), identity, authz.Check{
		Permission: permRunRead,
		Resource:   &authz.Resource{Type: "catalog-entity", Ref: m[0], Attributes: raw},
	})
	switch {
	case err != nil:
		slog.WarnContext(r.Context(), "permission check failed", "err", err)
		writeError(w, http.StatusServiceUnavailable, "permission_unavailable", "permissions cannot be checked")
		return nil, false
	case !allowed:
		writeError(w, http.StatusForbidden, "forbidden", "you may not see this entity's workflow runs")
		return nil, false
	}
	sel, ok, err := selector(st.cfg.labelsOf(e), e)
	if err != nil {
		writeError(w, http.StatusUnprocessableEntity, "bad_label", err.Error())
		return nil, false
	}
	if ok {
		if _, ok, err = s.daguHasRun(r.Context(), st.cfg, sel, dag, id); err != nil {
			slog.WarnContext(r.Context(), "cannot look up the Dagu run", "dag", dag, "err", err)
			writeError(w, http.StatusBadGateway, "dagu_error", err.Error())
			return nil, false
		}
	}
	if !ok {
		writeError(w, http.StatusNotFound, "not_found", "no such run of this entity")
		return nil, false
	}
	w.Header().Set("Cache-Control", "no-store")
	return &runTarget{st: st, identity: identity, ref: m[0], raw: raw, dag: dag, id: id}, true
}

// handleRun serves GET /api<mount>/run?ref=&dag=&id=: one of the entity's
// runs with its steps and outputs.
func (s *server) handleRun(w http.ResponseWriter, r *http.Request) {
	t, ok := s.target(w, r)
	if !ok {
		return
	}
	c := t.st.cfg
	base := "/api/v1/dag-runs/" + url.PathEscape(t.dag) + "/" + url.PathEscape(t.id)
	var raw struct {
		Details struct {
			Name         string     `json:"name"`
			DAGRunID     string     `json:"dagRunId"`
			StatusLabel  string     `json:"statusLabel"`
			QueuedAt     string     `json:"queuedAt"`
			StartedAt    string     `json:"startedAt"`
			FinishedAt   string     `json:"finishedAt"`
			TriggerType  string     `json:"triggerType"`
			TriggerActor string     `json:"triggerActor"`
			Params       string     `json:"params"`
			Labels       []string   `json:"labels"`
			Error        string     `json:"error"`
			Nodes        []daguNode `json:"nodes"`
			OnInit       *daguNode  `json:"onInit"`
			OnSuccess    *daguNode  `json:"onSuccess"`
			OnFailure    *daguNode  `json:"onFailure"`
			OnAbort      *daguNode  `json:"onAbort"`
			OnExit       *daguNode  `json:"onExit"`
			OnWait       *daguNode  `json:"onWait"`
		} `json:"dagRunDetails"`
	}
	if err := s.daguGet(r.Context(), c, base, &raw); err != nil {
		daguFailed(w, r, err)
		return
	}
	d := raw.Details
	ans := runDetail{
		DAG: d.Name, ID: d.DAGRunID, Status: d.StatusLabel,
		QueuedAt: dagTime(d.QueuedAt), StartedAt: dagTime(d.StartedAt), FinishedAt: dagTime(d.FinishedAt),
		Trigger: d.TriggerType, TriggerActor: d.TriggerActor, Params: d.Params, Labels: d.Labels, Error: d.Error,
		URL:   c.ExternalURL + "/dag-runs/" + url.PathEscape(d.Name) + "/" + url.PathEscape(d.DAGRunID),
		Steps: []step{}, Handlers: map[string]step{}, Outputs: map[string]string{}, Refresh: c.refresh,
	}
	if ans.Labels == nil {
		ans.Labels = []string{}
	}
	for i := range d.Nodes {
		ans.Steps = append(ans.Steps, d.Nodes[i].step())
	}
	for name, n := range map[string]*daguNode{"init": d.OnInit, "success": d.OnSuccess, "failure": d.OnFailure, "abort": d.OnAbort, "exit": d.OnExit, "wait": d.OnWait} {
		if n != nil && n.Step.Name != "" {
			ans.Handlers[name] = n.step()
		}
	}
	ans.Logs, _ = s.mayReadLogs(r.Context(), t) // no logs when it cannot be told
	// Outputs are a bonus: a run without them, or a Dagu that cannot say,
	// still shows.
	var outs struct {
		Outputs map[string]any `json:"outputs"`
	}
	if s.daguGet(r.Context(), c, base+"/outputs", &outs) == nil {
		for k, v := range outs.Outputs {
			if str, ok := v.(string); ok {
				ans.Outputs[k] = str
			} else if b, err := json.Marshal(v); err == nil {
				ans.Outputs[k] = string(b)
			}
		}
	}
	writeJSON(w, http.StatusOK, ans)
}

// handleStepOutputs serves GET /api<mount>/step-outputs?ref=&dag=&id=&step=:
// the values one step of the run published.
func (s *server) handleStepOutputs(w http.ResponseWriter, r *http.Request) {
	name := r.URL.Query().Get("step")
	if !dagRE.MatchString(name) {
		writeError(w, http.StatusBadRequest, "bad_step", "malformed step name")
		return
	}
	t, ok := s.target(w, r)
	if !ok {
		return
	}
	var raw struct {
		Outputs []struct {
			Name      string `json:"name"`
			Value     string `json:"value"`
			Truncated bool   `json:"truncated"`
			Size      int    `json:"size"`
		} `json:"outputs"`
		OutputVariable *struct {
			Name      string `json:"name"`
			Value     string `json:"value"`
			Truncated bool   `json:"truncated"`
			Size      int    `json:"size"`
		} `json:"outputVariable"`
	}
	path := "/api/v1/dag-runs/" + url.PathEscape(t.dag) + "/" + url.PathEscape(t.id) + "/steps/" + url.PathEscape(name) + "/outputs"
	if err := s.daguGet(r.Context(), t.st.cfg, path, &raw); err != nil {
		daguFailed(w, r, err)
		return
	}
	type value struct {
		Name      string `json:"name"`
		Value     string `json:"value"`
		Truncated bool   `json:"truncated,omitempty"`
		Size      int    `json:"size"`
	}
	ans := struct {
		Outputs []value `json:"outputs"`
	}{Outputs: []value{}}
	if v := raw.OutputVariable; v != nil && v.Name != "" {
		ans.Outputs = append(ans.Outputs, value{v.Name, v.Value, v.Truncated, v.Size})
	}
	for _, v := range raw.Outputs {
		ans.Outputs = append(ans.Outputs, value{v.Name, v.Value, v.Truncated, v.Size})
	}
	writeJSON(w, http.StatusOK, ans)
}

// errDaguNotFound is a 404 from Dagu.
var errDaguNotFound = errors.New("Dagu has no such run or step")

// daguFailed answers a failed read from Dagu: Dagu's not found as such.
func daguFailed(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, errDaguNotFound) {
		writeError(w, http.StatusNotFound, "not_found", err.Error())
		return
	}
	slog.WarnContext(r.Context(), "cannot read from Dagu", "err", err)
	writeError(w, http.StatusBadGateway, "dagu_error", err.Error())
}

// daguGet reads path from Dagu with the read token into v.
func (s *server) daguGet(ctx context.Context, c *config, path string, v any) error {
	body, err := s.daguRead(ctx, c, path, "application/json")
	if err != nil {
		return err
	}
	defer body.Close()
	if err := json.NewDecoder(io.LimitReader(body, maxDaguAnswer)).Decode(v); err != nil {
		return errors.New("malformed answer from Dagu")
	}
	return nil
}

// daguRead asks Dagu for path with the read token, and returns the body of
// an OK answer, which the caller closes.
func (s *server) daguRead(ctx context.Context, c *config, path, accept string) (io.ReadCloser, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.URL+path, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", accept)
	if c.TokenFile != "" {
		tok, err := os.ReadFile(c.TokenFile)
		if err != nil {
			return nil, errors.New("cannot read the Dagu token file")
		}
		req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(string(tok)))
	}
	resp, err := s.client.Do(req)
	if err != nil {
		return nil, errors.New("Dagu cannot be reached")
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
	}
	switch {
	case resp.StatusCode == http.StatusNotFound:
		return nil, errDaguNotFound
	case resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden:
		return nil, errors.New("Dagu refused the plugin's token")
	case resp.StatusCode != http.StatusOK:
		return nil, errors.New("Dagu answered " + resp.Status)
	}
	return resp.Body, nil
}
