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
	// Context is facts about the action, named by the permission's plugin,
	// such as a workflow run's labels and target.
	Context map[string]any
	// GrantedBy are the declared permissions that imply Permission: an
	// allow of any of them allows it too. A deny names Permission itself.
	GrantedBy []string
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
	return ps.plan(id, c.Permission, c.GrantedBy, grants).decide(c)
}

// plan is what can decide checks of one permission for one identity: the
// rules and bindings that name both. A list asks about thousands of resources
// at once, and only the rest, the resource and the condition, differs.
type plan struct {
	ps       *PolicySet
	id       Identity
	deny     []plannedRule
	bindings []*RoleBinding
	allow    []plannedRule
	grants   bool // resources may hand out the permission
	timed    bool // an answer may differ later though nothing changed
}

type plannedRule struct {
	*Rule
	policy string
	n      int // its place in the policy, for the reason
}

func (ps *PolicySet) plan(id Identity, permission string, grantedBy, grants []string) *plan {
	c := Check{Permission: permission, GrantedBy: grantedBy}
	p := &plan{ps: ps, id: id, grants: allowsPermission(grants, c)}
	for _, pol := range ps.Policies {
		for i, r := range pol.Rules {
			if !ruleNames(r, id, c) {
				continue
			}
			p.timed = p.timed || r.Timed
			switch r.Effect {
			case "deny":
				p.deny = append(p.deny, plannedRule{r, pol.Name, i})
			case "allow":
				p.allow = append(p.allow, plannedRule{r, pol.Name, i})
			}
		}
	}
	for _, b := range ps.Bindings {
		if role := ps.Roles[b.Role]; role != nil && subjectMatches(b.Subjects, b.Expanded, id, false) && allowsPermission(role.Permissions, c) {
			p.bindings = append(p.bindings, b)
			p.timed = p.timed || b.Timed
		}
		// A resource grants what it hands out to those who hold a role.
		p.timed = p.timed || p.grants && b.Resources == nil && b.Timed
	}
	return p
}

// decide decides c, a check of the plan's permission.
func (p *plan) decide(c Check) Result {
	// Deny pass.
	for _, r := range p.deny {
		if !selectorMatches(r.Resources, c.Resource) {
			continue
		}
		if ok, err := p.ps.evalWhen(r.WhenProg, p.id, c); ok || err != nil {
			return Result{false, fmt.Sprintf("policy/%s#%d", r.policy, r.n)}
		}
	}
	// Allow pass: role bindings, policy rules, resource-side grants.
	for _, b := range p.bindings {
		if !selectorMatches(b.Resources, c.Resource) {
			continue
		}
		if ok, err := p.ps.evalWhen(b.WhenProg, p.id, c); ok && err == nil {
			return Result{true, "rolebinding/" + b.Name}
		}
	}
	for _, r := range p.allow {
		if !selectorMatches(r.Resources, c.Resource) {
			continue
		}
		if ok, err := p.ps.evalWhen(r.WhenProg, p.id, c); ok && err == nil {
			return Result{true, fmt.Sprintf("policy/%s#%d", r.policy, r.n)}
		}
	}
	if p.grants {
		if i := p.ps.resourceGrant(p.id, c); i >= 0 {
			return Result{true, fmt.Sprintf("resource-access#%d", i)}
		}
	}
	return defaultDeny
}

// resourceGrant returns the index of the first metadata.access entry that
// allows the check, or -1. The permission is one resources may hand out.
func (ps *PolicySet) resourceGrant(id Identity, c Check) int {
	if c.Resource == nil {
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
		if !allowsPermission(perms, c) || !ps.holdsUnscoped(name, id, c) {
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
		if b.Role != role || b.Resources != nil || !subjectMatches(b.Subjects, b.Expanded, id, false) {
			continue
		}
		if ok, err := ps.evalWhen(b.WhenProg, id, c); ok && err == nil {
			return true
		}
	}
	return false
}

// ruleNames reports whether r names id and c's permission; its resources and
// condition remain to be checked.
func ruleNames(r *Rule, id Identity, c Check) bool {
	perms := matchesAny(r.Permissions, c.Permission)
	if r.Effect != "deny" {
		perms = allowsPermission(r.Permissions, c)
	}
	return perms && subjectMatches(r.Subjects, r.Expanded, id, r.Effect == "deny")
}

// allowsPermission reports whether patterns allow c's permission: they
// match it, or a permission that implies it.
func allowsPermission(patterns []string, c Check) bool {
	return matchesAny(patterns, c.Permission) || slices.ContainsFunc(c.GrantedBy, func(p string) bool { return matchesAny(patterns, p) })
}

// subjectMatches: "*" matches anyone, else the identity or one of its groups
// must be listed, or one of its groups must be a descendant, within
// inheritDepth, of a listed group. No subjects match nobody. A service
// account gets only what is granted to it or its groups, so "*" grants it
// nothing; in a deny, "*" still matches it, so a deny never misses one. A
// plugin is not anyone: only rules that name it in plugins ("plugin:default/*"
// for every plugin) match it, allow or deny, so a deny meant for people does
// not stop a plugin, and one meant for plugins says so.
func subjectMatches(subjects []string, x *expansion, id Identity, deny bool) bool {
	if strings.HasPrefix(id.Sub, "plugin:") {
		return slices.Contains(subjects, id.Sub) || slices.Contains(subjects, "plugin:default/*")
	}
	everyone := deny || !strings.HasPrefix(id.Sub, "serviceaccount:")
	for _, s := range subjects {
		if s == "*" && everyone || s == id.Sub || slices.Contains(id.Groups, s) {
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
