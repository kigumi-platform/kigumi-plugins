package main

import (
	"errors"
	"fmt"
	"strings"

	"cel.dev/cel-go/cel"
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

// compileWhen compiles a condition. The result type must be bool (or dyn,
// which is checked at evaluation time).
func compileWhen(src string) (cel.Program, error) {
	ast, iss := celEnv.Compile(src)
	if iss != nil && iss.Err() != nil {
		return nil, iss.Err()
	}
	if t := ast.OutputType(); !t.IsAssignableType(cel.BoolType) && !t.IsAssignableType(cel.DynType) {
		return nil, fmt.Errorf("condition must evaluate to bool, got %s", t)
	}
	return celEnv.Program(ast, cel.CostLimit(celCostLimit))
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
func evalWhen(prog cel.Program, id Identity, c Check) (bool, error) {
	if prog == nil {
		return true, nil
	}
	groups := id.Groups
	if groups == nil {
		groups = []string{}
	}
	attrs := map[string]any{}
	var rtype, rref string
	if c.Resource != nil {
		rtype, rref = c.Resource.Type, c.Resource.Ref
		if c.Resource.Attributes != nil {
			attrs = c.Resource.Attributes
		}
	}
	out, _, err := prog.Eval(map[string]any{
		"user": map[string]any{
			"sub": id.Sub, "groups": groups, "guest": id.Guest, "name": id.Name, "email": id.Email,
		},
		"resource":     attrs,
		"permission":   c.Permission,
		"resourceType": rtype,
		"resourceRef":  rref,
	})
	if err != nil {
		return false, err
	}
	b, ok := out.Value().(bool)
	if !ok {
		return false, errors.New("condition did not evaluate to bool")
	}
	return b, nil
}
