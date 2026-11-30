package celx

import (
	"errors"
	"strings"
	"testing"

	"cel.dev/cel-go/cel"
)

func TestWithin(t *testing.T) {
	env, err := cel.NewEnv(append(Options(), cel.Variable("e", cel.MapType(cel.StringType, cel.DynType)))...)
	if err != nil {
		t.Fatal(err)
	}
	hierarchy := map[string][]string{
		"component:default/payments": {"system:default/billing", "domain:default/sales", "domain:default/commerce"},
		"system:default/billing":     {"domain:default/sales", "domain:default/commerce"},
		"domain:default/sales":       {"domain:default/commerce"},
		"component:team-a/ui":        {"system:team-a/web"},
	}
	down := false
	ancestors := func(r string) ([]string, error) {
		if down {
			return nil, errors.New("the catalog's hierarchy is unavailable")
		}
		return hierarchy[r], nil
	}
	worker := map[string]any{"apiVersion": "kigumi/v1", "kind": "Component", "metadata": map[string]any{"name": "worker", "namespace": "default"},
		"relations": []any{map[string]any{"type": "ownedBy", "targetRef": "group:default/dev"}, map[string]any{"type": "partOf", "targetRef": "component:default/payments"}}}
	bare := map[string]any{"apiVersion": "kigumi/v1", "kind": "Component", "metadata": map[string]any{"name": "payments", "namespace": "default"}}
	commerce := map[string]any{"apiVersion": "kigumi/v1", "kind": "Domain", "metadata": map[string]any{"name": "commerce"}, "relations": []any{}}
	for _, c := range []struct {
		expr string
		e    map[string]any
		want bool
		err  string
	}{
		{`within(e, "domain:commerce")`, worker, true, ""},
		{`within(e, "component:payments")`, worker, true, ""},       // its own parent
		{`within(e, " Domain:default/Commerce")`, worker, true, ""}, // as refs are written
		{`within(e, "domain:other")`, worker, false, ""},
		{`within(e, "domain:commerce")`, commerce, false, ""}, // not itself
		{`within(e, "system:billing")`, bare, true, ""},       // no relations: by its ref
		{`within("component:payments", "domain:sales")`, nil, true, ""},
		{`within("component:team-a/ui", "system:web")`, nil, false, ""}, // another namespace's
		{`within("component:gone", "domain:sales")`, nil, false, ""},    // not there: inside nothing
		// A boundary rule: everything it depends on is in its domain.
		{`e.relations.filter(r, r.type == "partOf").all(r, r.targetRef == "domain:default/commerce" || within(r.targetRef, "domain:commerce"))`, worker, true, ""},
		{`within(e, "commerce")`, worker, false, `"commerce" is not a ref with its kind`},
		{`within("payments", "domain:sales")`, nil, false, `"payments" is not a ref with its kind`},
	} {
		ast, iss := env.Compile(c.expr)
		if iss.Err() != nil {
			t.Fatalf("%s: %v", c.expr, iss.Err())
		}
		prog, _ := env.Program(ast)
		vars, _ := cel.FunctionVars(map[string]any{"e": c.e}, map[string]cel.LateBoundFunction{WithinFn: WithinBinding(ancestors)})
		out, _, err := prog.Eval(vars)
		if (err == nil) != (c.err == "") || err != nil && !strings.Contains(err.Error(), c.err) || err == nil && out.Value() != c.want {
			t.Errorf("%s: %v %v, want %v %q", c.expr, out, err, c.want, c.err)
		}
	}
	down = true
	ast, _ := env.Compile(`within(e, "domain:commerce")`)
	prog, _ := env.Program(ast)
	vars, _ := cel.FunctionVars(map[string]any{"e": worker}, map[string]cel.LateBoundFunction{WithinFn: WithinBinding(ancestors)})
	if _, _, err := prog.Eval(vars); err == nil || !strings.Contains(err.Error(), "unavailable") {
		t.Errorf("hierarchy unavailable: %v", err)
	}
}
