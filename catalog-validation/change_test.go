package main

import (
	"slices"
	"strings"
	"testing"
)

func withLabels(e map[string]any, labels map[string]any) map[string]any {
	e["metadata"].(map[string]any)["labels"] = labels
	return e
}

// Namespaces, types and label values are patterns: * for any run, the
// whole value, types in any case; a field the entity has not matches none.
func TestMatchGlobs(t *testing.T) {
	h := newHarness(t)
	h.cat.set(validationRule("kigumi-system", "globs", []any{"component"}, `false`, "x", map[string]any{"match": map[string]any{
		"kinds": []any{"component"}, "namespaces": []any{"team-*"}, "types": []any{"SERV*"}, "labels": map[string]any{"env": "*-prod"}}}))
	prod := map[string]any{"env": "eu-prod"}
	got := h.validate("load",
		withLabels(comp("team-a", "hit", "service", ""), prod),
		withLabels(comp("team-b", "hit-too", "service-mesh", ""), prod),
		withLabels(comp("default", "other-ns", "service", ""), prod),
		withLabels(comp("team-a", "other-type", "library", ""), prod),
		withLabels(comp("team-a", "no-type", "", ""), prod),
		withLabels(comp("team-a", "other-label", "service", ""), map[string]any{"env": "eu-prod-2"}),
		comp("team-a", "no-label", "service", ""),
	)
	if len(got) != 2 || got["component:team-a/hit"] == nil || got["component:team-b/hit-too"] == nil {
		t.Errorf("%v", got)
	}
	// "*" is any value, but not none.
	h.cat.set(validationRule("kigumi-system", "typed", []any{"component"}, `false`, "x", map[string]any{"match": map[string]any{"kinds": []any{"component"}, "types": []any{"*"}}}))
	h.s.rules.Forget()
	if got := h.validate("load", comp("default", "typed", "library", ""), comp("default", "untyped", "", "")); len(got) != 1 || got["component:default/typed"] == nil {
		t.Errorf("types *: %v", got)
	}
}

// A team's rule naming namespaces beyond its own says so, a pattern that
// takes in its own as well.
func TestScopeWarningPatterns(t *testing.T) {
	h := newHarness(t)
	r := validationRule("team-a", "r", []any{"component"}, `true`, "x", map[string]any{"match": map[string]any{
		"kinds": []any{"component"}, "namespaces": []any{"team-a", "team-*", "team-b"}}})
	got := h.validate("load", r)[ruleKind+":team-a/r"]
	if len(got) != 2 || !strings.Contains(got[0].Message, `never the other namespaces "team-*" names`) || !strings.Contains(got[1].Message, "never team-b;") {
		t.Errorf("%v", got)
	}
}

// A change's rules apply to the rest of it as they would once merged: a
// new one, a changed one in place of the catalog's, and one that cannot
// be applied taking the catalog's out. Loading uses the catalog's.
func TestChangeRulesApply(t *testing.T) {
	h := newHarness(t)
	h.cat.set(teamPrefix, needsEnv)
	stricter := validationRule("team-a", "prefix", []any{"component"}, `entity.metadata.name.startsWith("a-x")`, "longer prefix.", nil)
	broken := validationRule("kigumi-system", "services-name-environment", []any{"component"}, `nope(`, "x", nil)
	added := validationRule("team-a", "added", []any{"component"}, `false`, "added says no.", map[string]any{"severity": "warning"})
	a := comp("team-a", "a-thing", "service", "")
	got := h.validate("check", stricter, broken, added, a)
	var msgs []string
	for _, p := range got["component:team-a/a-thing"] {
		msgs = append(msgs, p.Severity+" "+p.Message+" "+p.Rule)
	}
	want := []string{"warning added says no. " + ruleKind + ":team-a/added", "error longer prefix. " + ruleKind + ":team-a/prefix"}
	if strings.Join(msgs, "|") != strings.Join(want, "|") {
		t.Errorf("check: %q\nwant %q", msgs, want)
	}
	// The catalog's rules, as they are, on load: the changed ones are not
	// the catalog's yet.
	got = h.validate("load", stricter, broken, added, a)
	if p := got["component:team-a/a-thing"]; len(p) != 1 || p[0].Rule != ruleKind+":kigumi-system/services-name-environment" {
		t.Errorf("load: %v", p)
	}
}

// A changed rule says what it would newly fail among the catalog's
// entities, by severity and namespace, without naming any, as a warning on
// itself: not what fails already, not the change's own entities.
func TestChangeRuleImpact(t *testing.T) {
	h := newHarness(t)
	warnEnv := validationRule("kigumi-system", "env", []any{"component"}, `has(entity.spec.environment)`, "no env.", map[string]any{"severity": "warning"})
	cat := []map[string]any{warnEnv, environment("kigumi-system", "prod", "production")}
	for _, c := range []struct{ ns, name, env string }{
		{"default", "d1", ""}, {"default", "d2", ""}, {"default", "d3", "kigumi-system/prod"},
		{"team-a", "a1", ""}, {"team-b", "b1", "kigumi-system/prod"}, {"default", "in-change", ""},
	} {
		cat = append(cat, comp(c.ns, c.name, "service", c.env))
	}
	h.cat.set(cat...)
	impact := func(rule map[string]any, extra ...map[string]any) *problem {
		t.Helper()
		ps := h.validate("check", append([]map[string]any{rule}, extra...)...)[ruleKind+":"+rule["metadata"].(map[string]any)["namespace"].(string)+"/"+rule["metadata"].(map[string]any)["name"].(string)]
		for _, p := range ps {
			if strings.HasPrefix(p.Message, "merged, ") || strings.HasPrefix(p.Message, "cannot tell") {
				return &p
			}
		}
		return nil
	}
	inChange := comp("default", "in-change", "service", "kigumi-system/prod")

	// Unchanged: nothing new.
	if p := impact(warnEnv); p != nil {
		t.Errorf("unchanged rule: %v", p)
	}
	// warning to error: those failing it now become errors, but for the
	// one the change fixes.
	asError := validationRule("kigumi-system", "env", []any{"component"}, `has(entity.spec.environment)`, "no env.", nil)
	p := impact(asError, inChange)
	want := "merged, this rule would newly fail 3 entities now in the catalog, 3 as errors: 2 in default, 1 in team-a. To let their owners fix them first, merge it with severity warning and make it an error later."
	if p == nil || p.Severity != "warning" || p.Message != want || p.Rule != "" {
		t.Errorf("as error: %+v\nwant %q", p, want)
	}
	// A new rule failing the rest, as warnings, in more namespaces than named.
	all := []map[string]any{validationRule("kigumi-system", "names", []any{"component"}, `entity.metadata.name == "d1"`, "x", map[string]any{"severity": "warning"})}
	extra := cat
	for _, ns := range []string{"n1", "n2", "n3", "n4", "n5"} {
		extra = append(extra, comp(ns, "x", "service", ""))
	}
	h.cat.set(extra...)
	p = impact(all[0])
	want = "merged, this rule would newly fail 10 entities now in the catalog, 10 as warnings: 3 in default, 1 in n1, 1 in n2, 1 in n3, 1 in n4, 3 more namespaces."
	if p == nil || p.Message != want {
		t.Errorf("new rule: %+v\nwant %q", p, want)
	}
	// A team's rule: its own namespace only, which the catalog is asked for.
	team := validationRule("team-a", "t", []any{"component"}, `false`, "x", nil)
	if p := impact(team); p == nil || !strings.Contains(p.Message, "newly fail 1 entity now in the catalog, 1 as an error: 1 in team-a.") {
		t.Errorf("team rule: %+v", p)
	}
	// What the catalog has not all read yet may be more.
	h.cat.incomplete = true
	if p := impact(team); p == nil || !strings.Contains(p.Message, "the catalog has not read every source, so there may be more") {
		t.Errorf("incomplete: %+v", p)
	}
	// One the catalog cannot be asked about is a warning saying so, once
	// the rules are known.
	h.cat.status = 500
	if p := impact(team); p == nil || p.Severity != "warning" || !strings.HasPrefix(p.Message, "cannot tell what this rule would fail among the catalog's entities: ") {
		t.Errorf("catalog failing: %+v", p)
	}
}

// A change's rule that calls tier reads the catalog's Environments, though
// no rule of the catalog's does.
func TestChangeRuleTier(t *testing.T) {
	h := newHarness(t)
	h.cat.set(teamPrefix, environment("kigumi-system", "prod", "production"))
	r := validationRule("kigumi-system", "no-prod", []any{"component"}, `tier(entity) != "production"`, "not in production.", nil)
	got := h.validate("check", r, comp("default", "c", "service", "environment:kigumi-system/prod"))["component:default/c"]
	if len(got) != 1 || got[0].Message != "not in production." {
		t.Errorf("%v", got)
	}
}

// A rule's match is an entity selector: names, tags and not select too.
func TestMatchSelector(t *testing.T) {
	h := newHarness(t)
	h.cat.set(validationRule("kigumi-system", "sel", []any{"component"}, `false`, "x", map[string]any{"match": map[string]any{
		"kinds": []any{"component"}, "names": []any{"pay-*"},
		"not": []any{map[string]any{"types": []any{"library"}}}}}))
	got := h.validate("load",
		comp("default", "pay-api", "service", ""),
		comp("default", "pay-lib", "library", ""),
		comp("default", "other", "service", ""),
	)
	if len(got) != 1 || got["component:default/pay-api"] == nil {
		t.Errorf("%v", got)
	}
}

// A rule in a namespace that is not global checks that namespace only,
// whatever its match says; a global one checks every namespace.
func TestRuleOwnNamespace(t *testing.T) {
	h := newHarness(t)
	match := map[string]any{"match": map[string]any{"kinds": []any{"component"}, "namespaces": []any{"*"}}}
	h.cat.set(validationRule("team-a", "mine", []any{"component"}, `false`, "x", match),
		validationRule("kigumi-system", "everyone", []any{"component"}, `entity.metadata.name != "all"`, "y", match))
	got := h.validate("load", comp("team-a", "c", "service", ""), comp("team-b", "c", "service", ""), comp("team-b", "all", "service", ""))
	if p := got["component:team-a/c"]; len(p) != 1 || p[0].Rule != ruleKind+":team-a/mine" {
		t.Errorf("team-a: %v", p)
	}
	if p := got["component:team-b/c"]; len(p) != 0 {
		t.Errorf("team-b: %v", p)
	}
	if p := got["component:team-b/all"]; len(p) != 1 || p[0].Rule != ruleKind+":kigumi-system/everyone" {
		t.Errorf("global: %v", p)
	}
}

// A match asking for what a rule cannot know, the user looking, a tier or
// problems, is a problem on the rule, which is not applied.
func TestRuleMatchNeedsNoViewer(t *testing.T) {
	h := newHarness(t)
	for name, tt := range map[string]struct {
		match map[string]any
		want  string
	}{
		"me":               {map[string]any{"owners": []any{"me"}}, "spec.match: me and my-groups"},
		"my-groups in not": {map[string]any{"not": []any{map[string]any{"owners": []any{"my-groups"}}}}, "spec.match: me and my-groups"},
		"relation me":      {map[string]any{"relations": []any{map[string]any{"type": "hasMember", "targets": []any{"me"}}}}, "spec.match: me and my-groups"},
		"tiers":            {map[string]any{"tiers": []any{"production"}}, "spec.match: tiers can't be matched"},
		"problems":         {map[string]any{"problems": "none"}, "spec.match: problems can't be matched"},
		"filter":           {map[string]any{"filter": "true"}, "spec.match.filter is not supported"},
		"bad ref":          {map[string]any{"owners": []any{"a/b/c"}}, "spec.match.owners[0]"},
	} {
		match := map[string]any{"kinds": []any{"component"}}
		for k, v := range tt.match {
			match[k] = v
		}
		r := validationRule("kigumi-system", "r", []any{"component"}, `false`, "x", map[string]any{"match": match})
		h.cat.set(r)
		h.s.rules.Forget()
		got := h.validate("load", r, comp("default", "c", "service", ""))
		if p := got[ruleKind+":kigumi-system/r"]; len(p) != 1 || !strings.Contains(strings.TrimPrefix(p[0].Field+": ", ": ")+p[0].Message, tt.want) {
			t.Errorf("%s: %v", name, p)
		}
		if p := got["component:default/c"]; len(p) != 0 {
			t.Errorf("%s: the rule was applied: %v", name, p)
		}
	}
}

// A rule may select by what an entity is inside, at any depth, as the
// catalog sends it; from a catalog that does not, the rule fails closed.
// What a changed rule would newly fail is what the catalog says it
// selects, as the entities listed do not say what they are inside.
func TestRuleWithin(t *testing.T) {
	h := newHarness(t)
	r := validationRule("kigumi-system", "pci", []any{"component"}, `false`, "pci.", map[string]any{
		"match": map[string]any{"kinds": []any{"component"}, "within": []any{"domain:commerce"}}})
	h.cat.set(r)
	in, out := comp("default", "in", "service", ""), comp("default", "out", "service", "")
	anc := map[string][]string{"component:default/in": {"system:default/billing", "domain:default/commerce"}}
	got := h.validateIn("load", anc, in, out)
	if p := got["component:default/in"]; len(p) != 1 || p[0].Message != "pci." {
		t.Errorf("inside: %v", p)
	}
	if p := got["component:default/out"]; len(p) != 0 {
		t.Errorf("outside: %v", p)
	}
	got = h.validate("load", in)
	if p := got["component:default/in"]; len(p) != 1 || !strings.Contains(p[0].Message, "the catalog did not say what the entity is inside") {
		t.Errorf("an older catalog: %v", p)
	}

	h.cat.set(r, in, out, comp("team-a", "a", "service", ""))
	h.cat.ancestors = map[string][]string{"component:default/in": anc["component:default/in"], "component:team-a/a": {"domain:default/commerce"}}
	asError := validationRule("kigumi-system", "pci", []any{"component"}, `false`, "pci.", map[string]any{
		"match": map[string]any{"kinds": []any{"component"}, "within": []any{"domain:commerce", "domain:sales"}}})
	h.cat.ancestors["component:default/out"] = []string{"domain:default/sales"}
	ps := h.validateIn("check", map[string][]string{}, asError)[ruleKind+":kigumi-system/pci"]
	want := "merged, this rule would newly fail 1 entity now in the catalog, 1 as an error: 1 in default."
	if len(ps) != 1 || !strings.HasPrefix(ps[0].Message, want) {
		t.Errorf("impact: %v, want %q", ps, want)
	}
	if h.cat.queries != 2 {
		t.Errorf("%d queries, want one for each rule", h.cat.queries)
	}
}

// A boundary rule asks within of what an entity depends on: of the
// entities sent, as the request says, of the rest, as the catalog's
// hierarchy does. It fails closed while the hierarchy is unavailable.
func TestBoundaryRule(t *testing.T) {
	h := newHarness(t)
	r := validationRule("kigumi-system", "payments-boundary", []any{"component"},
		`entity.relations.filter(r, r.type == "dependsOn").all(r, within(r.targetRef, "domain:payments"))`,
		"depends on a component outside the payments domain.", map[string]any{
			"match": map[string]any{"kinds": []any{"component"}, "within": []any{"domain:payments"}}})
	self := validationRule("kigumi-system", "pay-tag", []any{"component"},
		`!within(entity, "domain:payments") || "pci" in entity.metadata.?tags.orValue([])`, "a payments component is tagged pci.", nil)
	h.cat.set(r, self)
	h.cat.ancestors = map[string][]string{
		"component:default/ledger": {"system:default/books", "domain:default/payments"},
		"component:default/web":    {"system:default/site", "domain:default/storefront"},
		"system:default/pay":       {"domain:default/payments"},
	}
	deps := func(name string, on ...string) map[string]any {
		e := comp("default", name, "service", "")
		// As the catalog sends it: with its partOf relation to its system.
		rels := []any{map[string]any{"type": "partOf", "targetRef": "system:default/pay"}}
		for _, o := range on {
			rels = append(rels, map[string]any{"type": "dependsOn", "targetRef": o})
		}
		e["relations"] = rels
		return e
	}
	good, bad := deps("good", "component:default/ledger"), deps("bad", "component:default/ledger", "component:default/web")
	// A dependency sent with them counts as the request places it.
	moved := deps("moved", "component:default/new")
	newOne := comp("default", "new", "service", "")
	anc := map[string][]string{
		"component:default/good": {"domain:default/payments"}, "component:default/bad": {"domain:default/payments"},
		"component:default/moved": {"domain:default/payments"}, "component:default/new": {"system:default/x", "domain:default/payments"},
	}
	got := h.validateIn("load", anc, good, bad, moved, newOne)
	msgs := func(ref string) (out []string) {
		for _, p := range got[ref] {
			out = append(out, p.Message)
		}
		return out
	}
	for ref, want := range map[string][]string{
		"component:default/good":  {"a payments component is tagged pci."},
		"component:default/bad":   {"depends on a component outside the payments domain.", "a payments component is tagged pci."},
		"component:default/moved": {"a payments component is tagged pci."},
	} {
		g := msgs(ref)
		slices.Sort(g)
		slices.Sort(want)
		if !slices.Equal(g, want) {
			t.Errorf("%s: %q, want %q", ref, g, want)
		}
	}
	h.cat.status = 503
	h.s.hierarchy.Forget()
	got = h.validateIn("load", anc, good)
	if p := got["component:default/good"]; len(p) != 2 || !strings.Contains(p[0].Message+p[1].Message, "the rule could not check it: within(\"component:default/ledger\", \"domain:default/payments\"): the catalog's hierarchy is unavailable") {
		t.Errorf("unavailable: %v", p)
	}
}
