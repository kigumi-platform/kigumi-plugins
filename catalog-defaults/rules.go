package main

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strings"

	"cel.dev/cel-go/cel"
	"cel.dev/cel-go/common/ast"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/celx"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/entitymatch"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/entitytemplate"
	catalogspec "kigumi.sadman.xyz/kigumi/spec/catalog"
)

// Rules are catalog entities of the kind DefaultRule (defaults.kigumi), so
// the platform and teams write them as code, reviewed like any change. The
// catalog sends them with every request (inputs), so the plugin keeps
// nothing between requests.

const (
	ruleKind = "defaultrule.defaults.kigumi"
	maxKinds = 20
	maxWhen  = 2000
	maxSet   = 100 // fields one rule sets; entity-defaults.v1 takes as many fills of one entity
	maxPath  = 10  // keys of a fill's path, as entity-defaults.v1 takes
	maxKey   = 253
)

var kindRefRE = regexp.MustCompile(`^[a-z][a-z0-9]*(\.[a-z0-9]([a-z0-9-]*[a-z0-9])?)*$`)

// celEnv is every rule's when: the entity, as kigumi's other expressions
// have it.
var celEnv = mustEnv()

func mustEnv() *cel.Env {
	env, err := cel.NewEnv(append(celx.Options(),
		cel.Variable("entity", cel.MapType(cel.StringType, cel.DynType)))...)
	if err != nil {
		panic("catalog-defaults: building CEL environment: " + err.Error())
	}
	return env
}

// entity is an entity as the catalog sends it: as its source has it, refs
// full, no relations.
type entity struct {
	ref       string
	kindRef   string
	namespace string
	raw       map[string]any         // the whole of it, as when reads it
	spec      json.RawMessage        // its spec as sent, which a rule reads with numbers kept exact
	sel       entitymatch.Entity     // as a selector looks at it
	tmpl      *entitytemplate.Entity // as a template reads it
}

// readEntity reads an entity of a request. An error says what it lacks of
// what entity-defaults.v1 requires.
func readEntity(b json.RawMessage) (*entity, error) {
	var in struct {
		APIVersion string          `json:"apiVersion"`
		Kind       string          `json:"kind"`
		Metadata   map[string]any  `json:"metadata"`
		Spec       json.RawMessage `json:"spec"`
	}
	if err := json.Unmarshal(b, &in); err != nil {
		return nil, fmt.Errorf("not an entity: %v", strings.TrimPrefix(err.Error(), "json: "))
	}
	name, _ := in.Metadata["name"].(string)
	ns, _ := in.Metadata["namespace"].(string)
	switch {
	case in.APIVersion == "" || in.Kind == "":
		return nil, errors.New("apiVersion and kind are required")
	case name == "" || ns == "":
		return nil, errors.New("metadata.name and metadata.namespace are required")
	case len(in.Spec) == 0 || in.Spec[0] != '{':
		return nil, errors.New("spec is required, an object")
	}
	e := &entity{kindRef: catalogspec.KindRefOf(in.APIVersion, in.Kind), namespace: ns, spec: in.Spec}
	e.ref = e.kindRef + ":" + ns + "/" + name
	if err := json.Unmarshal(b, &e.raw); err != nil {
		return nil, err
	}
	var err error
	if e.sel, err = entitymatch.FromJSON(b); err != nil {
		return nil, err
	}
	// Built from the selector's view rather than decoded, so a label that
	// is not a string, which the catalog reports, does not refuse the
	// whole request.
	t := &entitytemplate.Entity{APIVersion: in.APIVersion, Kind: in.Kind, Spec: e.sel.Spec}
	t.Metadata.Name, t.Metadata.Namespace = name, ns
	t.Metadata.Labels, t.Metadata.Annotations = e.sel.Labels, e.sel.Annotations
	e.tmpl = t
	return e, nil
}

// configKind reports whether a kind ref is a configuration kind, of a group
// ending in .kigumi, such as validationrule.validation.kigumi: rules and
// policies stay as written, so they are never filled in.
func configKind(kref string) bool {
	_, group, ok := strings.Cut(kref, ".")
	return ok && strings.HasSuffix(group, ".kigumi")
}

// rule is a DefaultRule as this plugin applies it.
type rule struct {
	ref       string
	namespace string
	global    bool // in one of globalNamespaces, so it applies to every namespace
	match     entitymatch.Match
	prog      cel.Program // nil without when
	set       []leaf      // in path order
}

// leaf is one field a rule sets: a template, or a literal value.
type leaf struct {
	path  []string
	field string // as a problem names it: spec.set.<path, dotted>
	tmpl  *entitytemplate.Template
	value any // when tmpl is nil
}

// ruleSpec is the spec of a DefaultRule.
type ruleSpec struct {
	Owner string            `json:"owner"`
	Match entitymatch.Match `json:"match"`
	When  string            `json:"when"`
	Set   map[string]any    `json:"set"`
}

// readRule reads a DefaultRule entity. The rule is nil when it cannot be
// applied; the problems say why, and what of it is left out, on the rule.
func readRule(e *entity, global bool, globals []string) (*rule, []problem) {
	var sp ruleSpec
	// Strictly, as the schema: a misspelt key of the match would leave the
	// rule filling in more than its author meant. Numbers are kept as
	// written, so a literal comes out as it went in.
	dec := json.NewDecoder(bytes.NewReader(e.spec))
	dec.DisallowUnknownFields()
	dec.UseNumber()
	if err := dec.Decode(&sp); err != nil {
		return nil, []problem{notApplied(e.ref, "", "spec: "+strings.TrimPrefix(err.Error(), "json: "))}
	}
	r := &rule{ref: e.ref, namespace: e.namespace, global: global, match: sp.Match}
	if err := checkSpec(&sp); err != nil {
		field, msg := splitProblem(err.Error())
		return nil, []problem{notApplied(e.ref, field, msg)}
	}
	var ps []problem
	applied := true
	paths := sortedLeaves(sp.Set)
	if len(paths) > maxSet {
		return nil, []problem{notApplied(e.ref, "spec.set", fmt.Sprintf("%d fields; a rule sets at most %d", len(paths), maxSet))}
	}
	for _, p := range paths {
		l, msg, fatal := readLeaf(p.path, p.value, global, globals)
		switch {
		case fatal:
			ps = append(ps, notApplied(e.ref, l.field, msg))
			applied = false
		case msg != "":
			ps = append(ps, problem{Ref: e.ref, Severity: "error", Field: l.field, Message: clip(msg+"; this field is not set, the rule's others are", maxMessageOut)})
		default:
			r.set = append(r.set, l)
		}
	}
	if strings.TrimSpace(sp.When) != "" {
		prog, err := compile(sp.When)
		if err != nil {
			ps = append(ps, notApplied(e.ref, "spec.when", err.Error()))
			applied = false
		}
		r.prog = prog
	}
	ps = append(ps, scopeProblems(e.ref, r, &sp.Match, globals)...)
	if !applied {
		return nil, ps
	}
	return r, ps
}

// checkSpec says what keeps a rule from being applied at all, beyond its
// set and when.
func checkSpec(sp *ruleSpec) error {
	switch {
	case sp.Owner == "":
		return errors.New("spec.owner: required, so someone answers for the rule")
	case len(sp.Match.Kinds) == 0 || len(sp.Match.Kinds) > maxKinds:
		return fmt.Errorf("spec.match.kinds: 1 to %d kind refs", maxKinds)
	case len(sp.Set) == 0:
		return errors.New("spec.set: required, the fields the rule fills in, as the entity has them, such as metadata: {labels: {env: prod}}")
	case len(sp.When) > maxWhen:
		return fmt.Errorf("spec.when: at most %d characters", maxWhen)
	}
	for _, k := range sp.Match.Kinds {
		if !kindRefRE.MatchString(k) {
			return fmt.Errorf("spec.match.kinds: %q is not a kind ref, such as component or resource", k)
		}
	}
	return checkMatch(&sp.Match)
}

// checkMatch says what a rule's match may not have, beyond what the
// selector allows. A rule is applied for no user, before the catalog knows
// an entity's tier or problems, and entity-defaults.v1 sends entities
// without relations, as a default may add one, so a match on them could
// not be told; and the plugin matches a kind by its kind ref, as written.
func checkMatch(m *entitymatch.Match) error {
	if err := cmp.Or(m.Check(), m.CheckKindRefs()); err != nil {
		return fmt.Errorf("spec.match.%v", err)
	}
	switch m.Asks() {
	case "user":
		return errors.New("spec.match: me and my-groups are the user looking, and a rule is applied for no one")
	case "tiers":
		return errors.New("spec.match: tiers can't be matched here, as defaults are filled in before the catalog knows an entity's Environment; match spec.environment with fields")
	case "problems":
		return errors.New("spec.match: problems can't be matched here, as defaults are filled in before entities are validated")
	case "within":
		return errors.New("spec.match: within can't be matched here, as defaults are filled in before the catalog knows how entities nest; match the ref fields with fields, such as spec.system")
	}
	related := func(n *entitymatch.Match) bool {
		return len(n.Owners) > 0 || len(n.Systems) > 0 || len(n.Environments) > 0 || len(n.Relations) > 0
	}
	if related(m) || slices.ContainsFunc(m.Not, func(n entitymatch.Match) bool { return related(&n) }) {
		return errors.New("spec.match: owners, systems, environments and relations can't be matched here, as the catalog sends entities without relations, which a default may add; match the ref fields with fields, such as spec.owner")
	}
	return nil
}

// compile compiles a when, which must give a bool. It may not call tier
// or within: the catalog sends no Environments and no hierarchy, and an
// entity's tier, or what it is inside, may come from a default itself.
func compile(src string) (cel.Program, error) {
	checked, iss := celEnv.Compile(src)
	if iss != nil && iss.Err() != nil {
		return nil, iss.Err()
	}
	if t := checked.OutputType(); !t.IsAssignableType(cel.BoolType) && !t.IsAssignableType(cel.DynType) {
		return nil, fmt.Errorf("must give a bool, not %s", t)
	}
	usesTier, usesWithin := false, false
	ast.PreOrderVisit(checked.NativeRep().Expr(), ast.NewExprVisitor(func(e ast.Expr) {
		if e.Kind() == ast.CallKind {
			usesTier = usesTier || e.AsCall().FunctionName() == celx.TierFn
			usesWithin = usesWithin || e.AsCall().FunctionName() == celx.WithinFn
		}
	}))
	switch {
	case usesTier:
		return nil, errors.New("tier isn't available here, as defaults are filled in before the catalog knows an entity's Environment; read entity.spec.environment instead")
	case usesWithin:
		return nil, errors.New("within isn't available here, as defaults are filled in before the catalog knows how entities nest, and may set what they are part of; read the ref fields instead, such as entity.spec.system")
	}
	return celEnv.Program(checked, cel.CostLimit(celx.CostLimit))
}

// when evaluates r's when on e: whether r fills it in, or why that could
// not be told.
func (r *rule) when(e *entity) (bool, error) {
	if r.prog == nil {
		return true, nil
	}
	out, _, err := r.prog.Eval(map[string]any{"entity": e.raw})
	if err != nil {
		return false, err
	}
	ok, isBool := out.Value().(bool)
	if !isBool {
		return false, errors.New("when did not give a bool")
	}
	return ok, nil
}

// applies reports whether r fills in e: an entity its match selects, in the
// rule's own namespace or, for a global rule, any.
func (r *rule) applies(e *entity) bool {
	return (r.global || e.namespace == r.namespace) && r.match.Matches(e.sel)
}

type setPath struct {
	path  []string
	value any
}

// sortedLeaves walks set, a map mirroring the entity's shape, into its
// leaves, sorted by path so that the answer is the same every time: a map
// recurses, anything else is a leaf. A path stops where it can go no
// further, so readLeaf can say what is wrong with it once.
func sortedLeaves(set map[string]any) []setPath {
	var out []setPath
	var walk func(path []string, v any)
	walk = func(path []string, v any) {
		m, isMap := v.(map[string]any)
		if !isMap || len(m) == 0 || len(path) > 0 && !descend(path) {
			out = append(out, setPath{slices.Clone(path), v})
			return
		}
		for k, x := range m {
			walk(append(path, k), x)
		}
	}
	walk(nil, set)
	sort.Slice(out, func(i, j int) bool { return slices.Compare(out[i].path, out[j].path) < 0 })
	return out
}

// descend reports whether a map at path is walked into: a field may be
// set under it.
func descend(path []string) bool {
	switch {
	case len(path) > maxPath:
		return false
	case path[0] == "spec":
		return true
	case path[0] != "metadata":
		return false
	case len(path) == 1:
		return true
	}
	switch path[1] {
	case "labels", "annotations":
		return len(path) == 2
	case "access":
		return true
	}
	return false
}

// readLeaf reads one field a rule sets. msg says what is wrong with it;
// fatal, that the rule cannot be applied, as for a template that does not
// parse, else only this field is left out.
func readLeaf(path []string, v any, global bool, globals []string) (l leaf, msg string, fatal bool) {
	l = leaf{path: path, field: "spec.set." + strings.Join(path, ".")}
	if m := allowed(path, v); m != "" {
		return l, m, false
	}
	if !global && (path[0] == "spec" && path[1] == "owner" || path[0] == "metadata" && path[1] == "access") {
		return l, fmt.Sprintf("%s decides who may see an entity, so only a rule in one of the catalog's globalNamespaces (%s) may set it", strings.Join(path[:2], "."), strings.Join(globals, ", ")), false
	}
	s, isString := v.(string)
	if !isString {
		l.value = v
		return l, "", false
	}
	t, err := entitytemplate.Parse(s)
	if err != nil {
		return l, "a template: " + err.Error(), true
	}
	l.tmpl = t
	return l, "", false
}

// allowed says what is wrong with setting path to v: "" when nothing is.
// A rule fills in what describes an entity, never what names it (its
// kind, name or namespace), as entity-defaults.v1 allows.
func allowed(path []string, v any) string {
	_, isString := v.(string)
	_, isList := v.([]any)
	m, isMap := v.(map[string]any)
	dotted := strings.Join(path, ".")
	for _, k := range path {
		if k == "" || len(k) > maxKey {
			return fmt.Sprintf("a key of 1 to %d characters", maxKey)
		}
	}
	switch {
	case len(path) > maxPath:
		return fmt.Sprintf("at most %d keys deep", maxPath)
	case v == nil:
		return "null fills nothing in: leave the field out"
	case isMap && len(m) == 0:
		return "an empty map fills nothing in: leave it out"
	case path[0] == "spec" && len(path) == 1:
		return "spec is a map: set each field by its key, such as spec: {lifecycle: production}"
	case path[0] == "spec":
		return ""
	case path[0] != "metadata":
		return dotted + " cannot be set: a rule sets fields under metadata (labels, annotations, title, description, tags, links, access) and spec"
	case len(path) == 1:
		return "metadata is a map: set each field by its key, such as metadata: {labels: {env: prod}}"
	}
	switch path[1] {
	case "labels", "annotations":
		switch {
		case len(path) == 2:
			return dotted + " is a map: set each by its key, such as " + dotted + ": {env: prod}"
		case len(path) > 3 || !isString:
			return "a label's or annotation's value is a string"
		}
	case "title", "description":
		if !isString {
			return dotted + " is a string"
		}
	case "tags":
		for _, t := range listOf(v) {
			if _, ok := t.(string); !ok {
				return "metadata.tags is a list of strings"
			}
		}
		if !isList {
			return "metadata.tags is a list of strings, written as it is: [go, pci]"
		}
	case "links":
		if !isList {
			return "metadata.links is a list, written as it is"
		}
	case "access":
		if len(path) == 2 {
			return "metadata.access is a map: set each field by its key"
		}
	default:
		return dotted + " cannot be set: a rule sets fields under metadata (labels, annotations, title, description, tags, links, access) and spec"
	}
	return ""
}

func listOf(v any) []any {
	l, _ := v.([]any)
	return l
}

// scopeProblems are what a rule's scope keeps it from doing: a team's rule
// that names other namespaces never fills them in, and a rule that matches
// only configuration kinds fills in nothing.
func scopeProblems(ref string, r *rule, m *entitymatch.Match, globals []string) []problem {
	var out []problem
	var config []string
	for _, k := range m.Kinds {
		if configKind(k) {
			config = append(config, k)
		}
	}
	switch {
	case len(config) > 0 && len(config) == len(m.Kinds):
		out = append(out, problem{Ref: ref, Severity: "warning", Field: "spec.match.kinds",
			Message: clip(fmt.Sprintf("%s: configuration kinds, of a group ending in .kigumi, are never filled in, so this rule fills in nothing", strings.Join(config, ", ")), maxMessageOut)})
	case len(config) > 0:
		out = append(out, problem{Ref: ref, Severity: "warning", Field: "spec.match.kinds",
			Message: clip(fmt.Sprintf("%s: configuration kinds, of a group ending in .kigumi, are never filled in; leave them out", strings.Join(config, ", ")), maxMessageOut)})
	}
	if r.global {
		return out
	}
	move := fmt.Sprintf("to fill in other namespaces, put it in one of the catalog's globalNamespaces (%s)", strings.Join(globals, ", "))
	for _, p := range m.Namespaces {
		if p == r.namespace {
			continue
		}
		out = append(out, problem{Ref: ref, Severity: "warning", Field: "spec.match.namespaces",
			Message: clip(fmt.Sprintf("a rule in namespace %s fills in %s only, never %s; %s", r.namespace, r.namespace, p, move), maxMessageOut)})
	}
	return out
}

// notApplied is the problem of a rule that cannot be applied.
func notApplied(ref, field, msg string) problem {
	return problem{Ref: ref, Severity: "error", Field: field, Message: clip(msg+"; the rule is not applied until it is fixed", maxMessageOut)}
}

// splitProblem splits an error of checkSpec, "spec.match.kinds: what", into
// its path and what; one without a path is all message.
func splitProblem(s string) (path, msg string) {
	if p, m, ok := strings.Cut(s, ": "); ok && strings.HasPrefix(p, "spec.") && !strings.ContainsAny(p, " ") {
		return p, m
	}
	return "", s
}
