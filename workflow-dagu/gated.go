package main

import (
	"path"
	"strings"
)

// A DAG's runs ask kigumi's run gate about a Workflow when a precondition
// of the DAG runs kigumi workflow gate naming it. Dagu runs a run's DAG
// preconditions before any step, and skips the run when one fails, so the
// Workflow's spec.suspend and the policies on workflow.run.start hold its
// scheduled runs back only then.

// gatedFor is whether the DAG's runs ask the gate about the Workflow e.
func (d *described) gatedFor(e *entity) bool {
	if d == nil || d.dag == nil {
		return false
	}
	ref := namespace(e) + "/" + e.Metadata.Name
	for _, p := range d.dag.DAG.Preconditions {
		if asksGate(p.Condition, ref) {
			return true
		}
	}
	return false
}

// asksGate is whether the command line cmd runs kigumi workflow gate with
// the Workflow ref, such as
// kigumi workflow gate default/backup --run "$DAG_NAME~$DAG_RUN_ID" --on-error deny.
func asksGate(cmd, ref string) bool {
	words := strings.Fields(cmd)
	for i := 0; i+2 < len(words); i++ {
		if path.Base(unquote(words[i])) != "kigumi" || words[i+1] != "workflow" || words[i+2] != "gate" {
			continue
		}
		for _, w := range words[i+3:] {
			if unquote(w) == ref {
				return true
			}
		}
	}
	return false
}

func unquote(w string) string { return strings.Trim(w, `"'`) }

// suspendEnabled is whether the Workflow e has a spec.suspend enabled,
// whatever its until: the workflows plugin tells when it holds.
func suspendEnabled(e *entity) bool {
	s, _ := e.Spec["suspend"].(map[string]any)
	on, _ := s["enabled"].(bool)
	return on
}
