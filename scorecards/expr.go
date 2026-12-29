package main

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"cel.dev/cel-go/cel"
	"cel.dev/cel-go/common/ast"
	"cel.dev/cel-go/common/types"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/celx"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/facts"
)

// expr is an expression of a check, compiled.
type expr struct {
	prog  cel.Program
	facts []string // the facts it reads, such as deployments.lastSucceededAt
	// usesTier and usesWithin say that it calls the functions that read the
	// catalog's Environments and hierarchy.
	usesTier, usesWithin bool
}

// baseEnv is what every expression has: the entity, the time, and the
// functions of kigumi's other expressions.
var baseEnv = mustEnv()

func mustEnv() *cel.Env {
	env, err := cel.NewEnv(append(celx.Options(),
		cel.Variable("entity", cel.MapType(cel.StringType, cel.DynType)),
		cel.Variable("now", cel.TimestampType))...)
	if err != nil {
		panic("scorecards: building the CEL environment: " + err.Error())
	}
	return env
}

var errFactsVar = errors.New("facts is read one fact at a time, by its whole name, such as facts.deployments.lastSucceededAt")

// compile compiles src, which must give a bool. The facts it names have the
// types known has; one it does not have can be of any type, so that a
// scorecard outlives a plugin that offered it.
func compile(src string, known map[string]facts.Fact) (*expr, error) {
	parsed, iss := baseEnv.Parse(src)
	if iss != nil && iss.Err() != nil {
		return nil, iss.Err()
	}
	x := &expr{}
	var err error
	if x.facts, err = factNames(parsed.NativeRep().Expr()); err != nil {
		return nil, err
	}
	var vars []cel.EnvOption
	for _, n := range x.facts {
		vars = append(vars, cel.Variable("facts."+n, celType(known[n].Type)))
	}
	env, err := baseEnv.Extend(vars...)
	if err != nil {
		return nil, err
	}
	checked, iss := env.Compile(src)
	if iss != nil && iss.Err() != nil {
		return nil, iss.Err()
	}
	if t := checked.OutputType(); !t.IsAssignableType(cel.BoolType) && !t.IsAssignableType(cel.DynType) {
		return nil, fmt.Errorf("must give true or false, not %s", t)
	}
	ast.PreOrderVisit(checked.NativeRep().Expr(), ast.NewExprVisitor(func(e ast.Expr) {
		if e.Kind() == ast.CallKind {
			x.usesTier = x.usesTier || e.AsCall().FunctionName() == celx.TierFn
			x.usesWithin = x.usesWithin || e.AsCall().FunctionName() == celx.WithinFn
		}
	}))
	x.prog, err = env.Program(checked, cel.CostLimit(celx.CostLimit), cel.EvalOptions(cel.OptPartialEval))
	return x, err
}

// celType is the type an expression sees. A fact can be null, when there is
// none. A number is of any type for the checker, so that == 0 works as well
// as == 0.0.
func celType(t facts.Type) *cel.Type {
	switch t {
	case facts.Boolean:
		return cel.NullableType(cel.BoolType)
	case facts.String:
		return cel.NullableType(cel.StringType)
	case facts.Time:
		return cel.TimestampType // null can be compared with it already
	case facts.Strings:
		return cel.ListType(cel.StringType)
	}
	return cel.DynType
}

// factNames are the facts e reads: every facts.<about>.<name> in it. Facts
// read any other way can't be told ahead, so that is an error.
func factNames(e ast.Expr) ([]string, error) {
	var names []string
	var bad error
	inName := map[int64]bool{} // the ids of the parts of a name
	ast.PreOrderVisit(e, ast.NewExprVisitor(func(e ast.Expr) {
		if e.Kind() == ast.IdentKind && e.AsIdent() == "facts" && !inName[e.ID()] {
			bad = errFactsVar
		}
		if e.Kind() != ast.SelectKind {
			return
		}
		about := e.AsSelect().Operand()
		if about.Kind() != ast.SelectKind {
			return
		}
		root := about.AsSelect().Operand()
		if root.Kind() != ast.IdentKind || root.AsIdent() != "facts" {
			return
		}
		inName[root.ID()] = true
		n := about.AsSelect().FieldName() + "." + e.AsSelect().FieldName()
		switch {
		case e.AsSelect().IsTestOnly():
			bad = fmt.Errorf("has(facts.%s): a fact that is not known makes the check unknown; to ask whether there is one, write facts.%s != null", n, n)
		case !facts.NameRE.MatchString(n):
			bad = fmt.Errorf("facts.%s: not a fact's name, such as facts.deployments.lastSucceededAt", n)
		case !slices.Contains(names, n):
			names = append(names, n)
		}
	}))
	slices.Sort(names)
	return names, bad
}

// factValue is a fact of an entity that is known and not too old.
type factValue struct {
	value      any // nil: there is none
	observedAt time.Time
	url        string
}

// world is what an expression sees beside its entity and facts.
type world struct {
	now       time.Time
	envTier   func(ref string) (string, error)
	ancestors celx.Ancestors
}

// verdict is what an expression says.
type verdict int

const (
	no verdict = iota
	yes
	unknown
)

// eval evaluates x on e with what is known of its facts. When it is unknown,
// why says so, for the scorecard's owner.
//
// A fact that is not known makes the answer unknown, unless the rest
// decides it, as in facts.a.b || true. An expression that fails because a
// fact has no value (null) gives no: never deployed is not deployed in the
// last 30 days. One that fails otherwise is unknown: it is the expression's
// fault, not the entity's.
func (x *expr) eval(e map[string]any, known map[string]factValue, w *world) (v verdict, why string) {
	vars := map[string]any{"entity": e, "now": w.now}
	var missing []*cel.AttributePatternType
	var absent []string
	none := false
	for _, n := range x.facts {
		f, ok := known[n]
		if !ok {
			missing, absent = append(missing, cel.AttributePattern("facts."+n)), append(absent, n)
			continue
		}
		none = none || f.value == nil
		if f.value == nil {
			vars["facts."+n] = types.NullValue
		} else {
			vars["facts."+n] = f.value
		}
	}
	bound, err := cel.FunctionVars(vars, map[string]cel.LateBoundFunction{
		celx.TierFn: celx.TierBinding(w.envTier), celx.WithinFn: celx.WithinBinding(w.ancestors)})
	if err != nil {
		return unknown, err.Error()
	}
	var in any = bound
	if len(missing) > 0 {
		if in, err = cel.PartialVars(bound, missing...); err != nil {
			return unknown, err.Error()
		}
	}
	out, _, err := x.prog.Eval(in)
	switch {
	case err != nil && none:
		return no, ""
	case err != nil:
		return unknown, "the expression failed: " + err.Error()
	case types.IsUnknown(out):
		return unknown, "not known: " + strings.Join(absent, ", ")
	}
	switch b := out.Value().(type) {
	case bool:
		if b {
			return yes, ""
		}
		return no, ""
	}
	if none {
		return no, ""
	}
	return unknown, "the expression did not give true or false"
}
