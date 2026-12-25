package main

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/entitymatch"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/entitytemplate"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/picker"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/workflowfields"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/timezone"
	catalogspec "kigumi.sadman.xyz/kigumi/spec/catalog"
)

// entity-validator.v1: the catalog asks what is wrong with Workflow entities
// as far as the form is concerned, and gets what the plugin would refuse or
// ignore: entity fields workflowfields.Parse rejects, targets that select
// nothing, prefill templates that do not parse, and a requires no plugin
// declares. The engine owns the rest: it checks the Workflow's own form
// fields and steps when it describes the Workflow.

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
	writeJSON(w, http.StatusOK, map[string]any{"items": []string{"workflow"}})
}

func (s *server) handleValidate(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Mode     string `json:"mode"`
		Entities []struct {
			APIVersion string `json:"apiVersion"`
			Kind       string `json:"kind"`
			entity
		} `json:"entities"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxValidateBody)).Decode(&in); err != nil || (in.Mode != "load" && in.Mode != "check") {
		writeError(w, http.StatusBadRequest, "bad_request", `want {"mode": "load" or "check", "entities": [...]}`)
		return
	}
	var declared map[string]bool // read when a field says requires; nil when unknown
	pk := s.pickerCheck(r.Context())
	items := []map[string]any{}
	for i := range in.Entities {
		e := &in.Entities[i]
		ps := validateWorkflow(&e.entity, func() map[string]bool {
			if declared == nil {
				declared = s.declaredPermissions(r)
			}
			return declared
		}, pk)
		ps = append(ps, validateSuspend(&e.entity, s.now())...)
		if len(ps) == 0 {
			continue
		}
		if len(ps) > maxProblems {
			ps = ps[:maxProblems]
		}
		ref := entitymatch.KindRef(e.APIVersion, e.Kind) + ":" + e.Metadata.Namespace + "/" + e.Metadata.Name
		items = append(items, map[string]any{"ref": ref, "problems": ps})
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

// declaredPermissions is the names of the permissions the plugins declare,
// as core lists them, or nil when it cannot be told: a requires is then not
// judged.
func (s *server) declaredPermissions(r *http.Request) map[string]bool {
	if s.core == "" {
		return nil
	}
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	defer cancel()
	code, body, err := s.coreCall(ctx, http.MethodGet, "", "/_kigumi/permissions", nil)
	if err != nil || code != http.StatusOK {
		return nil
	}
	var ans struct {
		Items []struct {
			Name string `json:"name"`
		} `json:"items"`
	}
	if json.Unmarshal(body, &ans) != nil {
		return nil
	}
	out := make(map[string]bool, len(ans.Items))
	for _, it := range ans.Items {
		out[it.Name] = true
	}
	return out
}

// validateWorkflow answers what is wrong with e, one problem for each field
// where it can: what workflowfields.Parse refuses, a where that reads the
// entity the run is for of a Workflow that is for no entity, a target that
// cannot be read, a prefill template that does not parse and, as warnings,
// a prefill of a Workflow for no entity and a requires no plugin declares
// (declared is asked only when there is one), and a trigger's with template
// that does not parse.
func validateWorkflow(e *entity, declared func() map[string]bool, pk *pickerCheck) []validationProblem {
	var out []validationProblem
	add := func(sev, field, msg string) {
		if len(msg) > maxMessage {
			msg = msg[:maxMessage-3] + "..."
		}
		out = append(out, validationProblem{Severity: sev, Field: field, Message: msg})
	}

	if raw := e.Spec.Fields; raw != nil {
		fields, ok := raw.(map[string]any)
		if !ok {
			add("error", "spec.fields", "must be an object of field names to entity fields")
		}
		names := make([]string, 0, len(fields))
		for name := range fields {
			names = append(names, name)
		}
		slices.Sort(names)
		failed := false
		for _, name := range names {
			one := map[string]any{"fields": map[string]any{name: fields[name]}}
			parsed, err := workflowfields.Parse(one)
			var pickers map[string]workflowfields.PickerField
			if err == nil {
				pickers, err = workflowfields.ParsePickers(one)
			}
			if err != nil {
				failed = true
				path, msg := splitProblem(err.Error())
				add("error", path, msg)
				continue
			}
			if pf, ok := pickers[name]; ok {
				for _, p := range pk.problems(pf, hasTargets(e)) {
					add(p.Severity, p.Field, p.Message)
				}
				continue
			}
			if reads := parsed[name].TargetFields(); len(reads) > 0 && !hasTargets(e) {
				add("error", "spec.fields."+name+".where", "reads {"+strings.Join(reads, "}, {")+"} of the entity the run is for, but the Workflow has no spec.targets, so a run is for no entity and the field takes nothing")
			}
			if f := parsed[name]; f.Requires != "" {
				if d := declared(); d != nil && !d[f.Requires] {
					add("warning", "spec.fields."+name+".requires", "no plugin declares the permission "+f.Requires+", so it is never granted by name; check the spelling, or install the plugin that declares it")
				}
			}
		}
		if ok && !failed { // what only the fields together can be: a circle, too many
			if _, err := workflowfields.Parse(map[string]any{"fields": fields}); err != nil {
				path, msg := splitProblem(err.Error())
				add("error", path, msg)
			}
		}
	}

	if len(e.Spec.Targets) > 0 && string(e.Spec.Targets) != "null" {
		var targets []json.RawMessage
		if err := json.Unmarshal(e.Spec.Targets, &targets); err != nil {
			add("error", "spec.targets", "must be a list of entity selectors, which makes the workflow one for no entity")
		}
		for i, raw := range targets {
			if _, err := readTarget(raw); err != nil {
				add("error", "spec.targets["+strconv.Itoa(i)+"]", err.Error()+"; the entry selects no entity")
			}
		}
	}

	if len(e.Spec.Prefill) > 0 && string(e.Spec.Prefill) != "null" {
		var templates map[string]string
		if err := json.Unmarshal(e.Spec.Prefill, &templates); err != nil {
			add("error", "spec.prefill", "must be an object of form field names to templates, such as {name}")
		}
		names := make([]string, 0, len(templates))
		for name := range templates {
			names = append(names, name)
		}
		slices.Sort(names)
		for _, name := range names {
			if _, err := entitytemplate.Parse(templates[name]); err != nil {
				add("error", "spec.prefill."+name, "the template is not read, so the field is left empty: "+err.Error())
			}
		}
		if len(templates) > 0 && !hasTargets(e) {
			add("warning", "spec.prefill", "fills the form from the entity the run is for, but the Workflow has no spec.targets, so it is started for no entity and fills nothing")
		}
	}

	// A repository trigger's with: the rest of a trigger the catalog checks.
	var triggers []struct {
		With map[string]string `json:"with"`
		When string            `json:"when"`

		Event *catalogspec.TriggerEvent `json:"event"`
	}
	json.Unmarshal(e.Spec.Triggers, &triggers)
	for i, t := range triggers {
		if t.When != "" {
			if _, err := compileWhen(t.When); err != nil {
				add("error", "spec.triggers["+strconv.Itoa(i)+"].when", "the expression doesn't compile, so the trigger starts nothing: "+err.Error())
			}
		}
		if t.Event != nil && len(t.Event.Entities) > 0 {
			if p := eventSelectorProblem(t.Event.Entities); p != "" {
				add("error", "spec.triggers["+strconv.Itoa(i)+"].event.entities", p)
			}
		}
		names := make([]string, 0, len(t.With))
		for name := range t.With {
			names = append(names, name)
		}
		slices.Sort(names)
		for _, name := range names {
			if _, err := entitytemplate.Parse(t.With[name], entitytemplate.Trigger); err != nil {
				add("error", "spec.triggers["+strconv.Itoa(i)+"].with."+name, "the template is not read, so the trigger's runs leave the field empty: "+err.Error())
			}
		}
	}
	return out
}

// pickerCheck checks a picker field's picker against what core and the
// providers answer, asked as this plugin, once per validation: a picker
// that is not there, or a parameter its listing does not declare. What
// cannot be asked now is not judged.
type pickerCheck struct {
	self    string // this plugin, whose own picker is for entity fields
	named   func() map[string]picker.Named
	listing func(plugin string) (*picker.Listing, bool) // nil, true: no such provider
}

func (s *server) pickerCheck(ctx context.Context) *pickerCheck {
	c := &picker.Client{Core: s.core, Token: s.coreToken}
	var named map[string]picker.Named
	askedNamed := false
	listings := map[string]*picker.Listing{}
	gone := map[string]bool{}
	return &pickerCheck{
		self: s.name,
		named: func() map[string]picker.Named {
			if !askedNamed && s.core != "" {
				askedNamed = true
				ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
				defer cancel()
				named, _ = c.Named(ctx, "")
			}
			return named
		},
		listing: func(plugin string) (*picker.Listing, bool) {
			if l, ok := listings[plugin]; ok || gone[plugin] || s.core == "" {
				return l, gone[plugin]
			}
			ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
			defer cancel()
			l, err := c.Listing(ctx, "", plugin)
			switch {
			case errors.Is(err, picker.ErrNotFound):
				gone[plugin] = true
			case err == nil:
				listings[plugin] = &l
			}
			return listings[plugin], gone[plugin]
		},
	}
}

// problems are what is wrong with f's picker. forEntity says the Workflow
// has targets, so its runs are for an entity to fill parameters from.
func (pk *pickerCheck) problems(f workflowfields.PickerField, forEntity bool) []validationProblem {
	var out []validationProblem
	add := func(sev, field, msg string) {
		out = append(out, validationProblem{Severity: sev, Field: field, Message: msg})
	}
	at := "spec.fields." + f.Name + ".picker"
	if f.Named != "" {
		if pk == nil {
			return nil
		}
		if named := pk.named(); named != nil {
			if _, ok := named[f.Named]; !ok {
				add("warning", at+".name", f.Named+" isn't a named picker of kigumi.yml that the workflows plugin can use, so the field offers nothing")
			}
		}
		return out
	}
	if !forEntity {
		if _, missing := f.Fill(nil); missing != "" {
			add("error", at+".params", "reads "+missing+" of the entity the run is for, but the Workflow has no spec.targets, so a run is for no entity and the field takes nothing")
		}
	}
	plugin, id, _ := strings.Cut(f.Source, "/")
	if pk == nil {
		return out
	}
	if plugin == pk.self {
		add("error", at+".source", f.Source+" is the picker of entity fields: write the field as an entity field instead")
		return out
	}
	l, gone := pk.listing(plugin)
	switch {
	case gone:
		add("error", at+".source", "no plugin "+plugin+" provides pickers (picker.v1) that the workflows plugin can use, so the field offers nothing")
		return out
	case l == nil:
		return out
	}
	i := slices.IndexFunc(l.Items, func(p picker.Picker) bool { return p.ID == id })
	if i < 0 {
		add("error", at+".source", plugin+" has no picker "+id+", so the field offers nothing")
		return out
	}
	for _, k := range slices.Sorted(maps.Keys(f.Params)) {
		if !slices.ContainsFunc(l.Items[i].Params, func(p picker.Param) bool { return p.Name == k }) {
			add("error", at+".params."+k, "picker "+f.Source+" takes no parameter "+k)
		}
	}
	return out
}

// hasTargets reports whether e is for some entity: its spec.targets has an
// entry. One that cannot be read is reported on its own.
func hasTargets(e *entity) bool {
	var targets []json.RawMessage
	return json.Unmarshal(e.Spec.Targets, &targets) == nil && len(targets) > 0
}

// splitProblem splits an error of workflowfields.Parse, "spec.fields.X.y:
// what", into its path and what; one without a path is all message.
func splitProblem(s string) (path, msg string) {
	if p, m, ok := strings.Cut(s, ": "); ok && strings.HasPrefix(p, "spec.") && !strings.ContainsAny(p, " ") {
		return p, m
	}
	return "", s
}

// validateSuspend warns of a spec.suspend that does not do what it seems
// to: an until while it is not enabled, and one that has passed, after
// which the gate no longer skips its scheduled runs.
func validateSuspend(e *entity, now time.Time) []validationProblem {
	sp := e.Spec.Suspend
	if sp == nil || sp.Until == "" {
		return nil
	}
	if !sp.Enabled {
		return []validationProblem{{Severity: "warning", Field: "spec.suspend.until", Message: "is ignored while enabled is false"}}
	}
	if on, until := e.suspendedAt(now); !on && !until.IsZero() {
		return []validationProblem{{Severity: "warning", Field: "spec.suspend.until",
			Message: "passed at " + timezone.Format(until, timezone.Org()) + ": the gate no longer skips its scheduled runs; remove spec.suspend"}}
	}
	return nil
}
