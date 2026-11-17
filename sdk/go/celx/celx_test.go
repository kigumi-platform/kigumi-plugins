package celx

import (
	"errors"
	"strings"
	"testing"

	"cel.dev/cel-go/cel"
)

func entity(apiVersion, kind, name string, spec map[string]any) map[string]any {
	return map[string]any{"apiVersion": apiVersion, "kind": kind, "metadata": map[string]any{"name": name, "namespace": "default"}, "spec": spec}
}

func TestTier(t *testing.T) {
	env, err := cel.NewEnv(cel.OptionalTypes(), cel.Variable("e", cel.DynType), Tier(), Ref())
	if err != nil {
		t.Fatal(err)
	}
	ast, iss := env.Compile(`tier(e)`)
	if iss.Err() != nil {
		t.Fatal(iss.Err())
	}
	prog, err := env.Program(ast, cel.CostLimit(CostLimit))
	if err != nil {
		t.Fatal(err)
	}
	tiers := map[string]string{"environment:default/prod-eu": "production", "environment:ops/dev": "development"}
	envTier := func(r string) (string, error) {
		if r == "environment:default/broken" {
			return "", errors.New("environment:default/broken cannot be read")
		}
		if t, ok := tiers[r]; ok {
			return t, nil
		}
		return "", errors.New("the catalog has no " + r)
	}
	comp := func(env string) map[string]any {
		spec := map[string]any{"owner": "group:default/dev"}
		if env != "" {
			spec["environment"] = env
		}
		return entity("kigumi/v1", "Component", "c", spec)
	}
	for _, c := range []struct {
		name string
		e    any
		want string
		err  string
	}{
		{"an environment's own", entity("kigumi/v1", "Environment", "s", map[string]any{"tier": "staging"}), "staging", ""},
		{"an environment's own, by a Backstage apiVersion", entity("backstage.io/v1alpha1", "Environment", "s", map[string]any{"tier": "testing"}), "testing", ""},
		{"an environment without a usable tier", entity("kigumi/v1", "Environment", "x", map[string]any{"tier": "prod"}), "", `environment x: tier "prod" is not one of production, staging, testing, development, other`},
		{"in an environment", comp("environment:default/prod-eu"), "production", ""},
		{"in an environment by short ref", comp("ops/dev"), "development", ""},
		{"another group's Environment is an entity", entity("acme.com/v1", "Environment", "x", map[string]any{"tier": "staging", "environment": "prod-eu"}), "production", ""},
		{"in none", comp(""), "", ""},
		{"in one that is not there", comp("environment:default/gone"), "", `tier("environment:default/gone"): the catalog has no environment:default/gone`},
		{"in one that cannot be read", comp("broken"), "", "environment:default/broken cannot be read"},
		{"in what is not an Environment", comp("group:dev"), "", `tier("group:dev"): group:default/dev is not an Environment`},
		{"in what is not a ref", comp("a/b/c"), "", `tier("a/b/c"): not an Environment ref`},
		{"a ref", "prod-eu", "production", ""},
		{"an empty ref", "", "", ""},
		{"not an entity or ref", 42, "", "no such overload"},
	} {
		act, err := cel.NewActivation(map[string]any{"e": c.e})
		if err != nil {
			t.Fatal(err)
		}
		vars, err := cel.FunctionVars(act, map[string]cel.LateBoundFunction{TierFn: TierBinding(envTier)})
		if err != nil {
			t.Fatal(err)
		}
		out, _, err := prog.Eval(vars)
		if (err == nil) != (c.err == "") || err != nil && !strings.Contains(err.Error(), c.err) {
			t.Errorf("%s: %v %v, want %q %q", c.name, out, err, c.want, c.err)
			continue
		}
		if err == nil && out.Value() != c.want {
			t.Errorf("%s: %v, want %q", c.name, out.Value(), c.want)
		}
	}
}

func TestRef(t *testing.T) {
	env, err := cel.NewEnv(Ref())
	if err != nil {
		t.Fatal(err)
	}
	for in, want := range map[string]string{
		`ref("team-a", "group")`:          "group:default/team-a",
		`ref("Group:ops/team-a", "user")`: "group:ops/team-a",
		`ref("", "group")`:                "",
		`ref("ns/", "group")`:             "",
	} {
		ast, iss := env.Compile(in)
		if iss.Err() != nil {
			t.Fatal(iss.Err())
		}
		prog, _ := env.Program(ast)
		out, _, err := prog.Eval(cel.NoVars())
		if err != nil || out.Value() != want {
			t.Errorf("%s: %v %v, want %q", in, out, err, want)
		}
	}
}
