package main

import (
	"fmt"
	"slices"
	"strings"
)

// Identity is the verified caller a check is decided for.
type Identity struct {
	Sub    string
	Groups []string
	Guest  bool
	Name   string
	Email  string
}

// Resource is what a check targets.
type Resource struct {
	Type       string
	Ref        string
	Attributes map[string]any
}

// Check asks whether a permission is allowed, optionally on a resource.
type Check struct {
	Permission string
	Resource   *Resource
}

// Result is a decision and the rule that made it.
type Result struct {
	Allow  bool
	Reason string
}

var defaultDeny = Result{false, "default-deny"}

// Decide evaluates one check. Default deny; any matching deny wins; a
// condition that errors denies in the deny pass and never allows in the allow
// pass. grants are the permission patterns resources may hand out themselves.
// It is safe for concurrent use.
func (ps *PolicySet) Decide(id Identity, c Check, grants []string) Result {
	// Deny pass.
	for _, p := range ps.Policies {
		for i, r := range p.Rules {
			if r.Effect != "deny" || !ruleMatches(r, id, c) {
				continue
			}
			if ok, err := evalWhen(r.WhenProg, id, c); ok || err != nil {
				return Result{false, fmt.Sprintf("policy/%s#%d", p.Name, i)}
			}
		}
	}
	// Allow pass: role bindings, policy rules, resource-side grants.
	for _, b := range ps.Bindings {
		role := ps.Roles[b.Role]
		if role == nil || !subjectMatches(b.Subjects, b.Expanded, id) || !matchesAny(role.Permissions, c.Permission) ||
			!selectorMatches(b.Resources, c.Resource) {
			continue
		}
		if ok, err := evalWhen(b.WhenProg, id, c); ok && err == nil {
			return Result{true, "rolebinding/" + b.Name}
		}
	}
	for _, p := range ps.Policies {
		for i, r := range p.Rules {
			if r.Effect != "allow" || !ruleMatches(r, id, c) {
				continue
			}
			if ok, err := evalWhen(r.WhenProg, id, c); ok && err == nil {
				return Result{true, fmt.Sprintf("policy/%s#%d", p.Name, i)}
			}
		}
	}
	if i := ps.resourceGrant(id, c, grants); i >= 0 {
		return Result{true, fmt.Sprintf("resource-access#%d", i)}
	}
	return defaultDeny
}

// resourceGrant returns the index of the first metadata.access entry that
// allows the check, or -1.
func (ps *PolicySet) resourceGrant(id Identity, c Check, grants []string) int {
	if c.Resource == nil || !matchesAny(grants, c.Permission) {
		return -1
	}
	md, _ := c.Resource.Attributes["metadata"].(map[string]any)
	access, _ := md["access"].([]any)
	for i, raw := range access {
		entry, _ := raw.(map[string]any)
		name, _ := entry["role"].(string)
		role := ps.Roles[name]
		if role == nil {
			continue
		}
		list, _ := entry["permissions"].([]any)
		perms := make([]string, 0, len(list))
		for _, p := range list {
			s, ok := p.(string)
			if !ok {
				perms = nil
				break
			}
			perms = append(perms, s)
		}
		if len(perms) == 0 {
			continue // absent, empty or malformed
		}
		if !matchesAny(perms, c.Permission) || !ps.holdsUnscoped(name, id, c) {
			continue
		}
		return i
	}
	return -1
}

// holdsUnscoped reports whether id holds role through a binding without a
// resource selector whose condition holds for this check.
func (ps *PolicySet) holdsUnscoped(role string, id Identity, c Check) bool {
	for _, b := range ps.Bindings {
		if b.Role != role || b.Resources != nil || !subjectMatches(b.Subjects, b.Expanded, id) {
			continue
		}
		if ok, err := evalWhen(b.WhenProg, id, c); ok && err == nil {
			return true
		}
	}
	return false
}

func ruleMatches(r *Rule, id Identity, c Check) bool {
	return subjectMatches(r.Subjects, r.Expanded, id) && matchesAny(r.Permissions, c.Permission) && selectorMatches(r.Resources, c.Resource)
}

// subjectMatches: omitted or "*" matches anyone, else the identity or one of
// its groups must be listed, or one of its groups must be a descendant, within
// inheritDepth, of a listed group.
func subjectMatches(subjects []string, x *expansion, id Identity) bool {
	if len(subjects) == 0 {
		return true
	}
	for _, s := range subjects {
		if s == "*" || s == id.Sub || slices.Contains(id.Groups, s) {
			return true
		}
	}
	return x.matches(id.Groups)
}

func matchesAny(patterns []string, permission string) bool {
	for _, p := range patterns {
		if MatchPermission(p, permission) {
			return true
		}
	}
	return false
}

// selectorMatches: no selector matches everything; a selector never matches a
// check without a resource.
func selectorMatches(sel *Selector, r *Resource) bool {
	if sel == nil {
		return true
	}
	if r == nil {
		return false
	}
	if len(sel.Types) > 0 && !slices.Contains(sel.Types, r.Type) {
		return false
	}
	if len(sel.Refs) > 0 && !slices.Contains(sel.Refs, r.Ref) {
		return false
	}
	if len(sel.Kinds) > 0 || len(sel.Namespaces) > 0 {
		kind, ns, _, ok := parseRef(r.Ref)
		if !ok {
			return false
		}
		if len(sel.Kinds) > 0 && !slices.Contains(sel.Kinds, strings.ToLower(kind)) {
			return false
		}
		if len(sel.Namespaces) > 0 && !slices.Contains(sel.Namespaces, ns) {
			return false
		}
	}
	return true
}
