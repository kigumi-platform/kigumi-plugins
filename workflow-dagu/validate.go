package main

import (
	"encoding/json"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/entitytemplate"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/workflowfields"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/workflowsecrets"
)

// entity-validator.v1: the catalog asks what is wrong with the Workflows
// this engine runs, as far as only the engine can tell: what it refuses
// when it describes or starts one, and the form fields its templates,
// steps and prefill name that the DAG has no param for. The workflows
// plugin checks the rest, which is every engine's. Of the kinds whose runs
// are shown, it checks the labels annotation (labels.go).

const (
	validatorCapability = "entity-validator.v1"
	maxValidateBody     = 32 << 20
	maxProblems         = 50  // per entity, entity-validator.v1's limit
	maxMessage          = 500 // per problem
)

type validationProblem struct {
	Severity string `json:"severity"`
	Message  string `json:"message"`
	Field    string `json:"field,omitempty"`
}

func (s *server) handleValidatedKinds(w http.ResponseWriter, r *http.Request) {
	kinds := []string{"workflow"}
	if c := s.cfg.Load(); c != nil {
		kinds = append(kinds, c.annotatedKinds()...)
	}
	slices.Sort(kinds)
	writeJSON(w, http.StatusOK, map[string]any{"items": slices.Compact(kinds)})
}

// annotatedKinds are the kinds whose runs are shown, by match or by a rule
// of their own, lowercase, so whose labels annotation is read.
func (c *config) annotatedKinds() []string {
	var out []string
	for _, k := range c.match.Kinds {
		if k = strings.ToLower(k); k != "workflow" && !strings.ContainsAny(k, "*?.") {
			out = append(out, k)
		}
	}
	for k := range c.kindLabels {
		out = append(out, k)
	}
	return out
}

// validateAnnotation is what is wrong with e's labels annotation: an error
// in a check, a warning when the catalog loads, so the entity stays and
// only its runs cannot be had.
func (c *config) validateAnnotation(e *entity, check bool) []validationProblem {
	_, err := c.overrides(e)
	if err == nil {
		return nil
	}
	path, msg, _ := strings.Cut(err.Error(), ": ")
	sev := "warning"
	if check {
		sev = "error"
	}
	return []validationProblem{{Severity: sev, Field: path, Message: msg + "; the entity's runs couldn't be listed, and none starts for it, until it is fixed"}}
}

func (s *server) handleValidate(w http.ResponseWriter, r *http.Request) {
	c := s.cfg.Load()
	if c == nil {
		writeError(w, http.StatusServiceUnavailable, "not_configured", "the plugin has no config yet")
		return
	}
	var in struct {
		Mode     string   `json:"mode"`
		Entities []entity `json:"entities"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxValidateBody)).Decode(&in); err != nil || (in.Mode != "load" && in.Mode != "check") {
		writeError(w, http.StatusBadRequest, "bad_request", `want {"mode": "load" or "check", "entities": [...]}`)
		return
	}
	// Each DAG is read once a call, however many Workflows run it.
	dags := map[string]*dagParams{}
	params := func(dag string) *dagParams {
		if p, ok := dags[dag]; ok {
			return p
		}
		p := &dagParams{}
		d, code, err := s.describe(r.Context(), &call{cfg: c, dag: dag})
		switch {
		case err == nil:
			p.fields = formFields(d.fields)
			p.described = d
		case code == http.StatusNotFound:
			p.missing = err.Error()
		default:
			p.down = err.Error()
		}
		dags[dag] = p
		return p
	}
	items := []map[string]any{}
	annotated := c.annotatedKinds()
	for i := range in.Entities {
		e := &in.Entities[i]
		ref := strings.ToLower(e.Kind) + ":" + namespace(e) + "/" + e.Metadata.Name
		if slices.Contains(annotated, strings.ToLower(e.Kind)) {
			if ps := c.validateAnnotation(e, in.Mode == "check"); len(ps) > 0 {
				items = append(items, map[string]any{"ref": ref, "problems": ps})
			}
			continue
		}
		if engine, _ := e.Spec["engine"].(string); engine != s.name || !strings.EqualFold(e.Kind, "workflow") {
			continue
		}
		ps := validateWorkflow(e, in.Mode == "check", params)
		if len(ps) == 0 {
			continue
		}
		items = append(items, map[string]any{"ref": "workflow:" + e.Metadata.Namespace + "/" + e.Metadata.Name, "problems": ps[:min(len(ps), maxProblems)]})
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

// dagParams is what Dagu says of a DAG for a check: its form fields, or
// why there are none, missing when it has no such DAG and down when it
// cannot be asked.
type dagParams struct {
	fields        []field
	described     *described
	missing, down string
}

func (p *dagParams) has(name string) bool {
	return slices.ContainsFunc(p.fields, func(f field) bool { return f.Name == name })
}

// validateWorkflow answers what is wrong with e as this engine runs it: its
// own labels as runLabels reads them, its DAG, which must be there (a
// warning in a check, where it may come later), its entity fields as
// describing and starting check them (checkEntityFields), and, of the
// DAG's params, a where that takes the value of a field the DAG has not,
// so its field takes nothing, and, as warnings, a label, a prefill and a
// step that name one, which are left out. Dagu that cannot be asked is a
// warning: what only the DAG tells is not checked.
func validateWorkflow(e *entity, check bool, params func(dag string) *dagParams) []validationProblem {
	var out []validationProblem
	add := func(sev, field, msg string) {
		if len(msg) > maxMessage {
			msg = msg[:maxMessage-3] + "..."
		}
		out = append(out, validationProblem{Severity: sev, Field: field, Message: msg})
	}
	labels, err := e.ownLabels()
	if err != nil {
		path, msg := splitProblem(err.Error())
		add("error", path, msg+"; no run of it starts until it is fixed")
	}
	dag, _ := e.Spec["workflow"].(string)
	if !dagRE.MatchString(dag) {
		add("error", "spec.workflow", "not a DAG name, so the workflow can be neither described nor started")
		return out
	}
	p := params(dag)
	switch {
	case p.missing != "":
		sev := "error"
		if check {
			sev = "warning"
		}
		add(sev, "spec.workflow", p.missing+", so the workflow can be neither described nor started")
		return out
	case p.down != "":
		add("warning", "spec.workflow", p.down+", so the form fields the Workflow names are not checked against the DAG's params")
		return out
	}
	missing := func(names []string) []string {
		return slices.DeleteFunc(slices.Clone(names), p.has)
	}
	fields, fieldsErr := workflowfields.Parse(e.Spec)
	var pickerFields map[string]workflowfields.PickerField
	if fieldsErr == nil {
		pickerFields, fieldsErr = workflowfields.ParsePickers(e.Spec)
	}
	if fieldsErr == nil { // else the workflows plugin says why
		if err := checkEntityFields(fields, pickerFields, p.fields); err != nil {
			path, msg := splitProblem(err.Error())
			add("error", path, msg)
		}
		for _, name := range slices.Sorted(maps.Keys(fields)) {
			if gone := missing(fields[name].DependsOn()); len(gone) > 0 {
				add("error", "spec.fields."+name+".where", "takes the value of "+strings.Join(gone, " and ")+", which the DAG has no param for, so the field waits for it and takes nothing")
			}
		}
	}
	slices.SortFunc(labels, func(a, b label) int { return strings.Compare(a.key, b.key) })
	for _, l := range labels {
		if gone := missing(valueFields(l.tmpl)); len(gone) > 0 {
			add("warning", "spec.labels."+l.key, "takes the value of "+strings.Join(gone, " and ")+", which the DAG has no param for, so no run has the label")
		}
		if p := refProblem(l.tmpl, []string{"workflow"}, fields); p != "" {
			add("error", "spec.labels."+l.key, p+"; no run of it starts until it is fixed")
		}
		for _, name := range entityReads(l.tmpl) {
			if f, ok := fields[name]; fieldsErr == nil && (!ok || f.Multiple || f.Discover) {
				add("warning", "spec.labels."+l.key, "reads the entity in "+name+", which is not an entity field that takes one entity and does not discover, so no run has the label")
			}
		}
	}
	if prefill, ok := e.Spec["prefill"].(map[string]any); ok {
		for _, name := range slices.Sorted(maps.Keys(prefill)) {
			if !p.has(name) {
				add("warning", "spec.prefill."+name, "the DAG has no param "+name+", so nothing is filled in")
			}
		}
	}
	if len(workflowsecrets.Names(e.Spec)) > 0 {
		if msg := p.described.untoldSecrets(e); msg != "" {
			add("warning", "spec.secrets", msg)
		}
	}
	steps, _ := e.Spec["steps"].([]any)
	for i, st := range steps {
		m, _ := st.(map[string]any)
		names, _ := m["fields"].([]any)
		for j, n := range names {
			if name, ok := n.(string); ok && !p.has(name) {
				add("warning", "spec.steps["+strconv.Itoa(i)+"].fields["+strconv.Itoa(j)+"]", "the DAG has no param "+name+", so the page does not show it")
			}
		}
	}
	return out
}

// valueFields is the form fields a template takes the values of
// ({values.X}, or {entities.X...} of the entity it holds), each once.
func valueFields(t *entitytemplate.Template) []string {
	out := entityReads(t)
	for _, f := range t.Fields() {
		if key, ok := strings.CutPrefix(f, entitytemplate.Values+"."); ok && !slices.Contains(out, key) {
			out = append(out, key)
		}
	}
	return out
}

// entityReads is the form fields whose entities a template reads
// ({entities.X...}), each once.
func entityReads(t *entitytemplate.Template) []string {
	var out []string
	for _, f := range t.Fields() {
		if name, _, ok := entitytemplate.EntityField(f); ok && !slices.Contains(out, name) {
			out = append(out, name)
		}
	}
	return out
}

// splitProblem splits an error that starts with a path, "spec.labels.x:
// what", into its path and what; one without a path is all message.
func splitProblem(s string) (path, msg string) {
	if p, m, ok := strings.Cut(s, ": "); ok && strings.HasPrefix(p, "spec.") && !strings.ContainsAny(p, " ") {
		return p, m
	}
	return "", s
}
