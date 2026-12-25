package main

import (
	"encoding/json"
	"strings"

	catalogspec "kigumi.sadman.xyz/kigumi/spec/catalog"
)

// A Workflow's own triggers (spec.triggers) are listed on its page with
// the engine's, under ids of their own. Pausing is the engine's: while the
// engine has the workflow paused, they start nothing, and their decisions
// say Paused.

// repoTriggerPrefix starts the id of a Workflow's own trigger on its page,
// apart from the engine's.
const repoTriggerPrefix = "kigumi:"

// ownTriggers are the Workflow's spec.triggers as its page lists them;
// suspended is whether the engine has the workflow paused.
func (s *server) ownTriggers(e *entity, suspended bool) []trigger {
	if s.evaluator == nil || len(e.Spec.Triggers) == 0 {
		return nil
	}
	var raw []any
	if json.Unmarshal(e.Spec.Triggers, &raw) != nil {
		return nil
	}
	spec := map[string]any{"triggers": raw}
	if len(e.Spec.Targets) > 0 && string(e.Spec.Targets) != "null" {
		spec["targets"] = true
	}
	ts, _ := catalogspec.ParseTriggers(spec)
	var out []trigger
	for _, t := range ts {
		v := trigger{ID: repoTriggerPrefix + t.Name, Type: "repository", Title: t.Name, Description: describeTrigger(t), On: triggerOn(t), Suspended: suspended}
		if t.WorkflowRun != nil {
			v.Type = "workflowRun"
		}
		if t.Event != nil {
			v.Type = "event"
		}
		out = append(out, v)
	}
	return out
}

// triggerKinds are the kinds of change a Workflow's own trigger starts runs
// on, as its page names them; one repository trigger can take several.
var triggerKinds = []string{"push", "pullRequest", "tag", "image", eventWorkflowRun, "event"}

// triggerOn is which of triggerKinds t takes.
func triggerOn(t catalogspec.Trigger) []string {
	r := t.Repository
	takes := []bool{r.Push != nil, r.PullRequest != nil, r.Tag != nil, r.Image != nil, t.WorkflowRun != nil, t.Event != nil}
	var out []string
	for i, k := range triggerKinds {
		if takes[i] {
			out = append(out, k)
		}
	}
	return out
}

// describeTrigger says in a line what starts a trigger's runs.
func describeTrigger(t catalogspec.Trigger) string {
	if t.WorkflowRun != nil {
		return "When a run of " + t.WorkflowRun.Workflow + " ends: " + strings.Join(t.RunStatuses(), ", ")
	}
	if ev := t.Event; ev != nil {
		what := make([]string, len(ev.Types))
		for i, typ := range ev.Types {
			what[i] = deliveryText[typ]
		}
		of := "the entities the trigger selects"
		if t.Target == "matchedEntities" {
			of = "the workflow's entities"
		}
		return "When " + strings.Join(what, ", or ") + ", for " + of
	}
	var parts []string
	r := t.Repository
	repo := r.Ref
	if r.FromTargets {
		repo = "the targets' repositories"
	}
	// globs is what g takes, and what of it it leaves out.
	globs := func(g catalogspec.Globs, any string) string {
		s := any
		if len(g.Include) > 0 {
			s = strings.Join(g.Include, ", ")
		}
		if len(g.Exclude) > 0 {
			s += " but " + strings.Join(g.Exclude, ", ")
		}
		return s
	}
	if r.Push != nil {
		parts = append(parts, "pushes to "+globs(r.Push.Branches, "any branch"))
	}
	if r.PullRequest != nil {
		parts = append(parts, "pull requests into "+globs(r.PullRequest.Branches, "any branch"))
	}
	if r.Tag != nil {
		parts = append(parts, "tags "+globs(r.Tag.Tags, "any tag"))
	}
	if r.Image != nil {
		parts = append(parts, "image tags "+globs(r.Image.Tags, "any tag"))
	}
	return "On " + strings.Join(parts, ", ") + " in " + repo
}
