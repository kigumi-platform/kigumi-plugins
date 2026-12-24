package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"cel.dev/cel-go/cel"
	"cel.dev/cel-go/common/ast"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/catalog"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/celx"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/entitymatch"
	catalogspec "kigumi.sadman.xyz/kigumi/spec/catalog"
)

// Rules are catalog entities of the kind ValidationRule (validation.kigumi),
// so the platform and teams write them as code, reviewed like any change.

const (
	ruleKind      = "validationrule.validation.kigumi"
	rulesTTL      = 10 * time.Second
	maxKinds      = 20
	maxExpression = 2000
	maxMessage    = 300
	maxProblems   = 50 // what entity-validator.v1 takes for one entity
)

var (
	kindRefRE = regexp.MustCompile(`^[a-z][a-z0-9]*(\.[a-z0-9]([a-z0-9-]*[a-z0-9])?)*$`)
	fieldRE   = regexp.MustCompile(`^[A-Za-z0-9_.\[\]-]{1,200}$`)
)

// celEnv is every rule's: the entity, ref and tier, as kigumi's other
// expressions have them.
var celEnv = mustEnv()

func mustEnv() *cel.Env {
	env, err := cel.NewEnv(append(celx.Options(),
		cel.Variable("entity", cel.MapType(cel.StringType, cel.DynType)))...)
	if err != nil {
		panic("catalog-validation: building CEL environment: " + err.Error())
	}
	return env
}

// entity is an entity as catalog.v1 answers it: what matching reads, and
// the whole of it as the rule's expression reads it.
type entity struct {
	APIVersion string `json:"apiVersion"`
	Kind       string `json:"kind"`
	Metadata   struct {
		Name      string            `json:"name"`
		Namespace string            `json:"namespace"`
		Labels    map[string]string `json:"labels"`
	} `json:"metadata"`
	Spec map[string]any `json:"spec"`
	raw  map[string]any
	// sel is the entity as a selector looks at it. Its tier and problems
	// are not known: readRule refuses a match that asks for them. Its
	// ancestors are, from the request, when the catalog sends them.
	sel entitymatch.Entity
}

func readEntity(b json.RawMessage) (*entity, error) {
	e := &entity{}
	if err := json.Unmarshal(b, e); err != nil {
		return nil, err
	}
	if err := json.Unmarshal(b, &e.raw); err != nil {
		return nil, err
	}
	var err error
	if e.sel, err = entitymatch.FromJSON(b); err != nil {
		return nil, err
	}
	return e, nil
}

func (e *entity) kindRef() string { return catalogspec.KindRefOf(e.APIVersion, e.Kind) }

func (e *entity) ref() string {
	return e.kindRef() + ":" + e.Metadata.Namespace + "/" + e.Metadata.Name
}

// rule is a ValidationRule as this plugin applies it.
type rule struct {
	ref       string
	namespace string
	match     entitymatch.Match
	kinds     []string // match.kinds
	spaces    []string // match.namespaces
	severity  string
	message   string
	field     string
	prog      cel.Program
	usesTier  bool
	// usesWithin says the expression calls within, which reads the
	// catalog's hierarchy.
	usesWithin bool
}

// ruleSpec is the spec of a ValidationRule.
type ruleSpec struct {
	Owner      string            `json:"owner"`
	Match      entitymatch.Match `json:"match"`
	Severity   string            `json:"severity"`
	Expression string            `json:"expression"`
	Message    string            `json:"message"`
	Field      string            `json:"field"`
}

// readRule reads a ValidationRule entity. An error says why the rule is
// not applied; it is the problem shown on the rule.
func readRule(e *entity) (*rule, error) {
	b, _ := json.Marshal(e.Spec)
	var sp ruleSpec
	// Strictly, as the schema: a misspelt key of the match would leave the
	// rule checking more than its author meant.
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&sp); err != nil {
		return nil, fmt.Errorf("spec: %v", strings.TrimPrefix(err.Error(), "json: "))
	}
	r := &rule{ref: e.ref(), namespace: e.Metadata.Namespace, match: sp.Match, kinds: sp.Match.Kinds,
		spaces: sp.Match.Namespaces, severity: sp.Severity, message: strings.TrimSpace(sp.Message), field: sp.Field}
	if r.severity == "" {
		r.severity = "error"
	}
	switch {
	case sp.Owner == "":
		return nil, errors.New("spec.owner: required, so someone answers for the rule")
	case len(r.kinds) == 0 || len(r.kinds) > maxKinds:
		return nil, fmt.Errorf("spec.match.kinds: 1 to %d kind refs", maxKinds)
	case r.severity != "error" && r.severity != "warning":
		return nil, fmt.Errorf("spec.severity: %q, want error or warning", r.severity)
	case r.message == "" || len([]rune(r.message)) > maxMessage:
		return nil, fmt.Errorf("spec.message: 1 to %d characters", maxMessage)
	case r.field != "" && !fieldRE.MatchString(r.field):
		return nil, fmt.Errorf("spec.field: %q is not a dotted path, such as spec.environment", r.field)
	case strings.TrimSpace(sp.Expression) == "" || len(sp.Expression) > maxExpression:
		return nil, fmt.Errorf("spec.expression: 1 to %d characters", maxExpression)
	}
	for _, k := range r.kinds {
		if !kindRefRE.MatchString(k) {
			return nil, fmt.Errorf("spec.match.kinds: %q is not a kind ref, such as component or outgoingwebhook.notify.kigumi", k)
		}
	}
	if err := checkMatch(&sp.Match); err != nil {
		return nil, err
	}
	prog, uses, err := compile(sp.Expression)
	if err != nil {
		return nil, fmt.Errorf("spec.expression: %v", err)
	}
	r.prog, r.usesTier, r.usesWithin = prog, uses.tier, uses.within
	return r, nil
}

// fnUses says which of the functions that read the catalog an expression
// calls: tier, the Environments; within, the hierarchy.
type fnUses struct{ tier, within bool }

// compile compiles an expression, which must give a bool, and says which
// of them it calls.
func compile(src string) (cel.Program, fnUses, error) {
	var uses fnUses
	checked, iss := celEnv.Compile(src)
	if iss != nil && iss.Err() != nil {
		return nil, uses, iss.Err()
	}
	if t := checked.OutputType(); !t.IsAssignableType(cel.BoolType) && !t.IsAssignableType(cel.DynType) {
		return nil, uses, fmt.Errorf("must give a bool, not %s", t)
	}
	ast.PreOrderVisit(checked.NativeRep().Expr(), ast.NewExprVisitor(func(e ast.Expr) {
		if e.Kind() == ast.CallKind {
			uses.tier = uses.tier || e.AsCall().FunctionName() == celx.TierFn
			uses.within = uses.within || e.AsCall().FunctionName() == celx.WithinFn
		}
	}))
	prog, err := celEnv.Program(checked, cel.CostLimit(celx.CostLimit))
	return prog, uses, err
}

// checkMatch says what a rule's match may not have, beyond what the
// selector allows: a rule is checked for no user and the validator knows
// neither an entity's tier nor its problems (the expression has tier), so a
// match on them could not be told, and the plugin matches a kind by its kind
// ref, as written. within it may have: the catalog sends what each entity
// is inside.
func checkMatch(m *entitymatch.Match) error {
	if err := cmp.Or(m.Check(), m.CheckKindRefs()); err != nil {
		return fmt.Errorf("spec.match.%v", err)
	}
	switch m.Asks() {
	case "user":
		return errors.New("spec.match: me and my-groups are the user looking, and a rule is checked for no one")
	case "tiers":
		return errors.New("spec.match: tiers can't be matched here; call tier in the expression")
	case "problems":
		return errors.New("spec.match: problems can't be matched here, as the rules are among the validators that find them")
	}
	return nil
}

// applies reports whether r checks e: the entity is one its match selects,
// in the rule's own namespace or, for a global rule, any.
func (r *rule) applies(e *entity, global bool) bool {
	return (global || e.Metadata.Namespace == r.namespace) && r.match.Matches(e.sel)
}

// mayApply reports whether r could check e, whatever e is inside: whether
// r's match without within takes it, where it is not known.
func (r *rule) mayApply(e *entity, global bool) bool {
	m := r.match
	m.Within = nil
	m.Not = slices.DeleteFunc(slices.Clone(m.Not), func(n entitymatch.Match) bool { return len(n.Within) > 0 })
	return (global || e.Metadata.Namespace == r.namespace) && m.Matches(e.sel)
}

// check evaluates r on e: whether it passes, or why it could not be told.
func (r *rule) check(e *entity, envTier func(string) (string, error), ancestors celx.Ancestors) (bool, error) {
	vars, err := cel.FunctionVars(map[string]any{"entity": e.raw},
		map[string]cel.LateBoundFunction{celx.TierFn: celx.TierBinding(envTier), celx.WithinFn: celx.WithinBinding(ancestors)})
	if err != nil {
		return false, err
	}
	out, _, err := r.prog.Eval(vars)
	if err != nil {
		return false, err
	}
	ok, isBool := out.Value().(bool)
	if !isBool {
		return false, errors.New("the expression did not give a bool")
	}
	return ok, nil
}

// ruleSet is the catalog's rules that can be applied, and the kinds they
// check.
type ruleSet struct {
	rules      []*rule
	kinds      []string
	usesTier   bool
	usesWithin bool
}

// add adds r to rs.
func (rs *ruleSet) add(r *rule) {
	rs.rules = append(rs.rules, r)
	rs.usesTier = rs.usesTier || r.usesTier
	rs.usesWithin = rs.usesWithin || r.usesWithin
	for _, k := range r.kinds {
		if !slices.Contains(rs.kinds, k) {
			rs.kinds = append(rs.kinds, k)
		}
	}
}

// get is the rule by ref, nil when rs has none.
func (rs *ruleSet) get(ref string) *rule {
	for _, r := range rs.rules {
		if r.ref == ref {
			return r
		}
	}
	return nil
}

// with is rs as it would be once the rules a change proposes merge: each
// one in place of the catalog's by its ref, or added. proposed has every
// rule the change has by ref, nil for one that cannot be applied, which
// takes the catalog's out as merging it would. rs is not changed.
func (rs *ruleSet) with(proposed map[string]*rule) *ruleSet {
	out := &ruleSet{}
	for _, r := range rs.rules {
		if _, ok := proposed[r.ref]; !ok {
			out.add(r)
		}
	}
	for _, r := range proposed {
		if r != nil {
			out.add(r)
		}
	}
	sort.Slice(out.rules, func(i, j int) bool { return out.rules[i].ref < out.rules[j].ref })
	sort.Strings(out.kinds)
	return out
}

// fetchRules reads every ValidationRule the catalog has, in every
// namespace, as the plugin. A rule that cannot be applied is left out:
// validating it says why.
func (s *server) fetchRules(ctx context.Context) (*ruleSet, bool, error) {
	rs := &ruleSet{}
	invalid := 0
	complete, err := s.catalog.List(ctx, catalog.Query{Kind: ruleKind}, "", func(b json.RawMessage) {
		e, err := readEntity(b)
		if err != nil {
			slog.Warn("ignoring a validation rule", "err", err)
			invalid++
			return
		}
		r, err := readRule(e)
		if err != nil {
			slog.Warn("ignoring a validation rule", "ref", e.ref(), "err", err)
			invalid++
			return
		}
		rs.add(r)
	})
	if errors.Is(err, catalog.ErrNoCatalog) {
		return nil, false, err
	}
	if err == nil && s.metrics != nil {
		s.metrics.rules.WithLabelValues("applied").Set(float64(len(rs.rules)))
		s.metrics.rules.WithLabelValues("invalid").Set(float64(invalid))
	}
	sort.Slice(rs.rules, func(i, j int) bool { return rs.rules[i].ref < rs.rules[j].ref })
	sort.Strings(rs.kinds)
	return rs, complete, err
}

// envSet is the catalog's Environments by ref: each one's tier, or why it
// has none that can be used.
type envSet map[string]envEntry

type envEntry struct {
	tier string
	err  error
}

func (s *server) fetchEnvironments(ctx context.Context) (envSet, bool, error) {
	set := envSet{}
	complete, err := s.catalog.List(ctx, catalog.Query{Kind: "environment"}, "", func(b json.RawMessage) {
		if e, err := readEntity(b); err == nil {
			set[e.ref()] = envOf(e)
		}
	})
	return set, complete, err
}

// fetchHierarchy reads the catalog's hierarchy, which within reads. The
// cache calls it one at a time.
func (s *server) fetchHierarchy(ctx context.Context) (*catalog.Hierarchy, bool, error) {
	h, err := s.catalog.Hierarchy(ctx, s.last)
	if err != nil {
		return nil, false, err
	}
	s.last = h
	return h, h.Complete, nil
}

func envOf(e *entity) envEntry {
	t, _ := e.Spec["tier"].(string)
	return envEntry{t, celx.CheckTier(t)}
}
