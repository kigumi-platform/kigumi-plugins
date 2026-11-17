package main

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"cel.dev/cel-go/cel"
	"cel.dev/cel-go/common/ast"
	"cel.dev/cel-go/common/types"
	"cel.dev/cel-go/common/types/ref"
)

// celCostLimit bounds the work one condition may do per evaluation.
const celCostLimit = 10000

// celEnv is shared by every condition: compiled once, safe for concurrent use.
var celEnv = mustEnv()

func mustEnv() *cel.Env {
	strMap := cel.MapType(cel.StringType, cel.DynType)
	env, err := cel.NewEnv(
		cel.OptionalTypes(),
		cel.Variable("user", strMap),
		cel.Variable("resource", strMap),
		cel.Variable("permission", cel.StringType),
		cel.Variable("resourceType", cel.StringType),
		cel.Variable("resourceRef", cel.StringType),
		cel.Variable("context", strMap),
		cel.Variable(ownerDepthVar, cel.IntType),
		cel.Variable("now", cel.TimestampType),
		// Bound for each check, to the set's Schedules and Environments and
		// the check's now.
		cel.Function(activeDuringFn,
			cel.Overload("activeDuring_string", []*cel.Type{cel.StringType}, cel.BoolType, cel.LateFunctionBinding())),
		cel.Function(tierFn,
			cel.Overload("tier_map", []*cel.Type{strMap}, cel.StringType, cel.LateFunctionBinding()),
			cel.Overload("tier_string", []*cel.Type{cel.StringType}, cel.StringType, cel.LateFunctionBinding())),
		cel.Function("ref",
			cel.Overload("ref_string_string", []*cel.Type{cel.StringType, cel.StringType}, cel.StringType,
				cel.BinaryBinding(func(s, kind ref.Val) ref.Val {
					return types.String(NormalizeRef(string(s.(types.String)), string(kind.(types.String))))
				}))),
	)
	if err != nil {
		panic("permission-rbac: building CEL environment: " + err.Error())
	}
	return env
}

// ownerDepthVar is the condition variable saying how far below the caller
// the resource's owner is; see PolicySet.ownerDepth.
const ownerDepthVar = "ownerDepth"

// activeDuringFn is the condition function saying whether a Schedule is
// active now; see PolicySet.activeDuring.
const activeDuringFn = "activeDuring"

// condUses is what a condition needs beyond the check: the group hierarchy
// for ownerDepth, the feeds its functions read, and the entities it names
// as literals, which can be checked when it loads.
type condUses struct {
	owner bool
	feeds []*feed
	refs  []feedRef
}

// compileWhen compiles a condition, and says what it uses.
// The result type must be bool (or dyn, which is checked at evaluation time).
func compileWhen(src string) (cel.Program, condUses, error) {
	var uses condUses
	checked, iss := celEnv.Compile(src)
	if iss != nil && iss.Err() != nil {
		return nil, uses, iss.Err()
	}
	if t := checked.OutputType(); !t.IsAssignableType(cel.BoolType) && !t.IsAssignableType(cel.DynType) {
		return nil, uses, fmt.Errorf("condition must evaluate to bool, got %s", t)
	}
	for _, r := range checked.NativeRep().ReferenceMap() {
		uses.owner = uses.owner || r.Name == ownerDepthVar
	}
	ast.PreOrderVisit(checked.NativeRep().Expr(), ast.NewExprVisitor(func(e ast.Expr) {
		if e.Kind() != ast.CallKind {
			return
		}
		f := feedOf(e.AsCall().FunctionName())
		if f == nil {
			return
		}
		uses.feeds = append(uses.feeds, f)
		if args := e.AsCall().Args(); len(args) == 1 && args[0].Kind() == ast.LiteralKind {
			if s, ok := args[0].AsLiteral().(types.String); ok {
				uses.refs = append(uses.refs, feedRef{f: f, ref: string(s)})
			}
		}
	}))
	prog, err := celEnv.Program(checked, cel.CostLimit(celCostLimit))
	return prog, uses, err
}

// NormalizeRef normalizes an entity ref like catalog.v1: the kind is lowercased,
// a missing kind takes defaultKind and a missing namespace becomes "default".
// An empty input or empty name yields "".
func NormalizeRef(s, defaultKind string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	kind := defaultKind
	if k, rest, ok := strings.Cut(s, ":"); ok {
		if k != "" {
			kind = k
		}
		s = rest
	}
	ns, name, ok := strings.Cut(s, "/")
	if !ok {
		ns, name = "default", s
	}
	if name == "" {
		return ""
	}
	return strings.ToLower(kind) + ":" + ns + "/" + name
}

// parseRef splits kind:namespace/name; ok is false for anything else.
func parseRef(s string) (kind, ns, name string, ok bool) {
	kind, rest, ok := strings.Cut(s, ":")
	if !ok || kind == "" {
		return "", "", "", false
	}
	ns, name, ok = strings.Cut(rest, "/")
	if !ok || ns == "" || name == "" || strings.ContainsAny(rest, ":") || strings.Count(rest, "/") != 1 {
		return "", "", "", false
	}
	return strings.ToLower(kind), ns, name, true
}

// evalWhen evaluates a compiled condition. A nil program (no condition) is
// true. Errors, including exceeded cost and non-bool results, are returned.
// ps may be nil: ownerDepth then counts direct ownership only.
func (ps *PolicySet) evalWhen(prog cel.Program, id Identity, c Check) (bool, error) {
	if prog == nil {
		return true, nil
	}
	groups := id.Groups
	if groups == nil {
		groups = []string{}
	}
	attrs, ctx := map[string]any{}, c.Context
	if ctx == nil {
		ctx = map[string]any{}
	}
	var rtype, rref string
	if c.Resource != nil {
		rtype, rref = c.Resource.Type, c.Resource.Ref
		if c.Resource.Attributes != nil {
			attrs = c.Resource.Attributes
		}
	}
	now := ps.now()
	act, err := cel.FunctionVars(map[string]any{
		"user": map[string]any{
			"sub": id.Sub, "groups": groups, "guest": id.Guest, "name": id.Name, "email": id.Email,
		},
		"resource":     attrs,
		"permission":   c.Permission,
		"resourceType": rtype,
		"resourceRef":  rref,
		"context":      ctx,
		"now":          now,
		// Worked out only when a condition reads it.
		ownerDepthVar: func() any { return ps.ownerDepth(id, attrs) },
	}, map[string]cel.LateBoundFunction{
		activeDuringFn: func(_ string, args ...ref.Val) ref.Val {
			active, err := ps.activeDuring(string(args[0].(types.String)), now)
			if err != nil {
				return types.NewErr("%s", err.Error())
			}
			return types.Bool(active)
		},
		tierFn: func(_ string, args ...ref.Val) ref.Val {
			t, err := ps.tier(args[0])
			if err != nil {
				return types.NewErr("%s", err.Error())
			}
			return types.String(t)
		},
	})
	if err != nil {
		return false, err
	}
	out, _, err := prog.Eval(act)
	if err != nil {
		return false, err
	}
	b, ok := out.Value().(bool)
	if !ok {
		return false, errors.New("condition did not evaluate to bool")
	}
	return b, nil
}

// ownerDepth is how far below the caller the owner of a resource with attrs
// (spec.owner, a group unless it names another kind) is: 0 when the owner is
// the caller or one of their groups, n when it is a group n levels below one
// of their groups, and -1 when it is neither or there is no owner. Levels
// follow the group hierarchy; without it only 0 or -1.
func (ps *PolicySet) ownerDepth(id Identity, attrs map[string]any) int {
	spec, _ := attrs["spec"].(map[string]any)
	s, _ := spec["owner"].(string)
	owner := NormalizeRef(s, "group")
	switch {
	case owner == "":
		return -1
	case owner == id.Sub:
		return 0
	}
	var parents map[string][]string
	if ps != nil {
		parents = ps.parents
	}
	seen := map[string]bool{owner: true}
	level := []string{owner}
	for depth := 0; len(level) > 0; depth++ {
		var next []string
		for _, g := range level {
			if slices.Contains(id.Groups, g) {
				return depth
			}
			for _, p := range parents[g] {
				if !seen[p] {
					seen[p] = true
					next = append(next, p)
				}
			}
		}
		level = next
	}
	return -1
}
