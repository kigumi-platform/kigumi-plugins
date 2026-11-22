package main

import (
	"fmt"
	"strings"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/catalog"
)

// Each Role, RoleBinding and Policy entity shows on its page whether it
// is in force (entity-status.v1), as its Applied condition. The plugin
// loads the documents all or none: one with a problem keeps the whole
// change out, so an entity without one of its own may be held back too.

const (
	appliedCondition = "Applied"
	maxStatusMessage = 500
)

// reportBuilt reports each catalog document of a set just built: in
// force, held back by other documents' problems, or invalid itself; and
// forgets those reported before that are no longer read.
func (s *server) reportBuilt(refs []string, probs []Problem, inForce bool) {
	if s.status == nil {
		return
	}
	own := map[string][]string{}
	others := map[string]bool{}
	for _, p := range probs {
		ref, ok := strings.CutPrefix(p.Source, catalogSource+":")
		if ok {
			own[ref] = append(own[ref], p.Message)
		}
		others[p.Source] = true
	}
	s.statusMu.Lock()
	defer s.statusMu.Unlock()
	now := make(map[string]bool, len(refs))
	for _, ref := range refs {
		now[ref] = true
		c := catalog.Condition{Type: appliedCondition, Status: "True", Reason: "InForce", Message: "In force"}
		switch msgs := own[ref]; {
		case len(msgs) > 0:
			msg := msgs[0]
			if len(msgs) > 1 {
				msg += fmt.Sprintf(" (and %d more problems)", len(msgs)-1)
			}
			c = catalog.Condition{Type: appliedCondition, Status: "False", Reason: "Invalid",
				Message: clip("Not in force, nor are other changes until it is fixed: " + msg)}
		case !inForce:
			n := len(others)
			c = catalog.Condition{Type: appliedCondition, Status: "False", Reason: "Held", Severity: catalog.SeverityWarning,
				Message: fmt.Sprintf("Not in force yet: %d other policy %s problems, which keep every change out until they are fixed", n, plural(n, "document has", "documents have"))}
		}
		s.status.Report(ref, c)
	}
	for ref := range s.reported {
		if !now[ref] {
			s.status.Clear(ref)
		}
	}
	s.reported = now
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

// clip is msg cut to what a condition's message may hold.
func clip(msg string) string {
	if r := []rune(msg); len(r) > maxStatusMessage {
		return string(r[:maxStatusMessage-1]) + "…"
	}
	return msg
}
