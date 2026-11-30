package celx

import (
	"errors"
	"os"
	"regexp"
	"strings"
	"testing"

	"cel.dev/cel-go/cel"
)

const guide = "../../../guides/expressions.md"

// The functions table of guides/expressions.md is what every kigumi
// expression has: each example is true of the entity the guide describes,
// and every function Options adds beyond CEL's standard ones is in it.
func TestFunctionsDocumented(t *testing.T) {
	b, err := os.ReadFile(guide)
	if err != nil {
		t.Fatal(err)
	}
	_, table, ok := strings.Cut(string(b), "<!-- functions: each example is run by go test in sdk/go/celx -->\n")
	table, _, ok2 := strings.Cut(table, "<!-- /functions -->")
	if !ok || !ok2 {
		t.Fatal("guides/expressions.md has no functions table")
	}
	env, err := cel.NewEnv(append(Options(), cel.Variable("entity", cel.MapType(cel.StringType, cel.DynType)))...)
	if err != nil {
		t.Fatal(err)
	}
	entity := map[string]any{
		"apiVersion": "kigumi/v1", "kind": "Component",
		"metadata": map[string]any{"name": "payments-prod", "namespace": "default",
			"labels": map[string]any{"cost-center": "cc-42"}, "tags": []any{"go", "pci"}},
		"spec": map[string]any{"type": "service", "owner": "group:default/dev", "environment": "environment:default/prod"},
	}
	envTier := func(r string) (string, error) {
		if r == "environment:default/prod" {
			return "production", nil
		}
		return "", errors.New("no " + r)
	}
	hierarchy := func(r string) ([]string, error) {
		return map[string][]string{
			"component:default/payments-prod": {"system:default/billing", "domain:default/commerce"},
			"system:default/billing":          {"domain:default/commerce"},
		}[r], nil
	}
	cell := regexp.MustCompile("`([^`]+)`")
	var named string
	rows := 0
	for line := range strings.Lines(table) {
		cols := strings.Split(strings.TrimSpace(line), " | ")
		if len(cols) != 3 || !strings.HasPrefix(cols[0], "| `") {
			continue
		}
		rows++
		named += cols[0]
		m := cell.FindStringSubmatch(cols[2])
		if m == nil {
			t.Errorf("%s: no example", cols[0])
			continue
		}
		ast, iss := env.Compile(m[1])
		if iss.Err() != nil {
			t.Errorf("%s: %v", m[1], iss.Err())
			continue
		}
		prog, err := env.Program(ast, cel.CostLimit(CostLimit))
		if err != nil {
			t.Fatal(err)
		}
		vars, _ := cel.FunctionVars(map[string]any{"entity": entity}, map[string]cel.LateBoundFunction{TierFn: TierBinding(envTier), WithinFn: WithinBinding(hierarchy)})
		if out, _, err := prog.Eval(vars); err != nil || out.Value() != true {
			t.Errorf("%s: %v %v, want true", m[1], out, err)
		}
	}
	if rows < 20 {
		t.Errorf("%d rows", rows)
	}
	base, _ := cel.NewEnv(cel.OptionalTypes())
	for name := range env.Functions() {
		if !base.HasFunction(name) && !strings.Contains(named, "`"+name+"(") {
			t.Errorf("function %s is not in the table of guides/expressions.md", name)
		}
	}
}
