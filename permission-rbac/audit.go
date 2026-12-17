package main

import (
	"context"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/audit"
)

// typePolicyLoad is the plugin's audit type, after its name: which policy
// documents decide, recorded when they change or a change is rejected.
func (s *server) typePolicyLoad() string { return s.name + ".policy.load" }

// auditTypes are the manifest's audit.types.
func (s *server) auditTypes() []map[string]any {
	return []map[string]any{{
		"type": s.typePolicyLoad(), "class": "config_change", "severity": "high", "activity": "update", "resource": "policy",
		"description": "The roles, role bindings and policies that decide changed, or a change was rejected for problems and the last good ones stay in force.",
		"when":        "When the plugin starts, and when the policy files or Policy entities it reads change, including a change it rejects. A change of the catalog's groups or of a feed alone is not one.",
		"schema": map[string]any{"type": "object", "additionalProperties": false, "properties": map[string]any{
			"documents": map[string]any{"type": "integer", "description": "How many policy documents the set was built from."},
			"digest":    map[string]any{"type": "string", "description": "The documents' sha256, the same for the same documents: which set decided when. A rejected set's covers its problems too."},
			"problems":  map[string]any{"type": "integer", "description": "How many problems the documents have; a rejected set has at least one."},
		}},
	}}
}

// reportPolicy reports the documents of a set built, when they differ from
// those last reported or the set's fate does.
func (s *server) reportPolicy(digest string, docs int, probs []Problem, inForce bool) {
	s.policyMu.Lock()
	same := s.lastPolicy == digest && s.lastInForce == inForce
	s.lastPolicy, s.lastInForce = digest, inForce
	s.policyMu.Unlock()
	if same {
		return
	}
	ev := audit.Event{Type: s.typePolicyLoad(), Outcome: audit.Success, Resource: &audit.Resource{Type: "policy", ID: digest},
		Data: map[string]any{"documents": docs, "digest": digest, "problems": len(probs)}}
	if !inForce {
		ev.Outcome, ev.Reason = audit.Failure, "invalid"
	}
	s.audit.Report(context.Background(), nil, ev)
}
