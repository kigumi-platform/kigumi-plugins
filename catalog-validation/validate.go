package main

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/catalog"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/glob"
)

// maxMessageOut is the longest problem message entity-validator.v1 takes.
const maxMessageOut = 500

type problem struct {
	Severity string `json:"severity"`
	Message  string `json:"message"`
	Field    string `json:"field,omitempty"`
	Rule     string `json:"rule,omitempty"` // the ValidationRule's ref, which the catalog links
}

// validation is one validate request: the rules, the config, and the
// Environments tier reads.
type validation struct {
	rules *ruleSet
	cfg   *config
	check bool // mode check: the entities are proposed, not in the catalog yet
	// batch are the Environments among the entities sent, which count over
	// the catalog's, so a change that adds an Environment and what runs in
	// it checks as one.
	batch        envSet
	envs         envSet
	envsComplete bool
	metrics      *cvMetrics // nil counts nothing
	// sent is what the entities sent are inside, as the request says (nil
	// from a catalog older than within), and hierarchy the catalog's, for
	// within: the entities sent count over the catalog's, as they may be
	// proposed where it has them elsewhere. nil hierarchy is unavailable.
	sent      map[string][]string
	inBatch   map[string]bool
	hierarchy *catalog.Hierarchy
	// unseen is set while a rule is evaluated when it asked for an
	// Environment that is not there, as far as can be seen.
	unseen bool
}

// global reports whether r applies to every namespace.
func (v *validation) global(r *rule) bool {
	return slices.Contains(v.cfg.GlobalNamespaces, r.namespace)
}

// envTier is the tier of the Environment r names, for tier.
func (v *validation) envTier(r string) (string, error) {
	e, ok := v.batch[r]
	if !ok {
		e, ok = v.envs[r]
	}
	switch {
	case !ok && !v.envsComplete:
		v.unseen = true
		return "", errors.New("the catalog has not listed every Environment yet")
	case !ok:
		v.unseen = true
		return "", fmt.Errorf("the catalog has no %s", r)
	case e.err != nil:
		return "", fmt.Errorf("%s has no tier: %v", r, e.err)
	}
	return e.tier, nil
}

// ancestors is what the entity a full ref names is inside, for within: an
// entity sent, as the request says, else as the catalog's hierarchy does.
func (v *validation) ancestors(ref string) ([]string, error) {
	ref = strings.ToLower(ref)
	if v.sent != nil && v.inBatch[ref] {
		return v.sent[ref], nil
	}
	as, err := v.hierarchy.Of(ref)
	if err != nil {
		v.unseen = true
	}
	return as, err
}

// problems are what the rules say of e, and, for a rule, what keeps it
// from being applied.
func (v *validation) problems(e *entity) []problem {
	kref := e.kindRef()
	var out []problem
	if kref == ruleKind {
		out = append(out, v.ruleProblems(e)...)
	}
	for _, r := range v.rules.rules {
		if !e.sel.AncestorsKnown && r.match.UsesWithin() && r.mayApply(e, v.global(r)) {
			// A catalog older than within: what the rule would say is
			// unknown, so it fails closed, as one that cannot tell does.
			out = append(out, problem{Severity: r.severity, Field: r.field, Rule: r.ref,
				Message: clip(r.message+"; the rule could not check it: the catalog did not say what the entity is inside, which the rule's within asks", maxMessageOut)})
			continue
		}
		if !r.applies(e, v.global(r)) {
			continue
		}
		v.unseen = false
		ok, err := r.check(e, v.envTier, v.ancestors)
		v.metrics.evaluated(ok, err)
		p := problem{Severity: r.severity, Field: r.field, Message: r.message, Rule: r.ref}
		switch {
		case err != nil:
			// A rule that cannot tell fails closed, so the gap is seen.
			p.Message += "; the rule could not check it: " + err.Error()
			if v.check && v.unseen {
				p.Severity = "warning" // it may come with the same change
			}
		case ok:
			continue
		}
		p.Message = clip(p.Message, maxMessageOut)
		out = append(out, p)
	}
	return out[:min(len(out), maxProblems)]
}

// ruleProblems are why a rule is not applied, or would never apply.
func (v *validation) ruleProblems(e *entity) []problem {
	r, err := readRule(e)
	if err != nil {
		field, msg := splitProblem(err.Error())
		return []problem{{Severity: "error", Field: field, Message: clip(msg+"; the rule is not applied until it is fixed", maxMessageOut)}}
	}
	if v.global(r) {
		return nil
	}
	var out []problem
	move := fmt.Sprintf("to check other namespaces, put it in one of catalog-validation's globalNamespaces (%s)", strings.Join(v.cfg.GlobalNamespaces, ", "))
	for _, p := range r.spaces {
		var msg string
		switch {
		case p == r.namespace:
			continue
		case glob.Match(p, r.namespace):
			msg = fmt.Sprintf("a rule in namespace %s checks %s only, never the other namespaces %q names; %s", r.namespace, r.namespace, p, move)
		default:
			msg = fmt.Sprintf("a rule in namespace %s checks %s only, never %s; %s", r.namespace, r.namespace, p, move)
		}
		out = append(out, problem{Severity: "warning", Field: "spec.match.namespaces", Message: clip(msg, maxMessageOut)})
	}
	return out
}

// splitProblem splits an error of readRule, "spec.match.kinds: what", into
// its path and what; one without a path is all message.
func splitProblem(s string) (path, msg string) {
	if p, m, ok := strings.Cut(s, ": "); ok && strings.HasPrefix(p, "spec.") && !strings.ContainsAny(p, " ") {
		return p, m
	}
	return "", s
}

func clip(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n-1]) + "…"
	}
	return s
}
