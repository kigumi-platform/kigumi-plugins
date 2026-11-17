package main

import (
	"errors"
	"fmt"
	"slices"
	"strings"
)

// maxMessageOut is the longest problem message entity-validator.v1 takes.
const maxMessageOut = 500

type problem struct {
	Severity string `json:"severity"`
	Message  string `json:"message"`
	Field    string `json:"field,omitempty"`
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

// problems are what the rules say of e, and, for a rule, what keeps it
// from being applied.
func (v *validation) problems(e *entity) []problem {
	kref := e.kindRef()
	var out []problem
	if kref == ruleKind {
		out = append(out, v.ruleProblems(e)...)
	}
	for _, r := range v.rules.rules {
		if !r.applies(e, kref, v.global(r)) {
			continue
		}
		v.unseen = false
		ok, err := r.check(e, v.envTier)
		p := problem{Severity: r.severity, Field: r.field, Message: r.message}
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
		p.Message = clip(p.Message+" ("+ruleName(r.ref)+")", maxMessageOut)
		out = append(out, p)
	}
	return out[:min(len(out), maxProblems)]
}

// ruleProblems are why a rule is not applied, or would never apply.
func (v *validation) ruleProblems(e *entity) []problem {
	r, err := readRule(e)
	if err != nil {
		return []problem{{Severity: "error", Message: clip(err.Error()+"; the rule is not applied until it is fixed", maxMessageOut)}}
	}
	if v.global(r) {
		return nil
	}
	var out []problem
	for _, ns := range r.spaces {
		if ns != r.namespace {
			out = append(out, problem{Severity: "warning", Field: "spec.match.namespaces", Message: clip(fmt.Sprintf(
				"a rule in namespace %s checks %s only, never %s; to check other namespaces, put it in one of catalog-validation's globalNamespaces (%s)",
				r.namespace, r.namespace, ns, strings.Join(v.cfg.GlobalNamespaces, ", ")), maxMessageOut)})
		}
	}
	return out
}

// ruleName is how problems name a rule: ValidationRule <namespace>/<name>.
func ruleName(ref string) string {
	_, nsName, _ := strings.Cut(ref, ":")
	return "ValidationRule " + nsName
}

func clip(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n-1]) + "…"
	}
	return s
}
