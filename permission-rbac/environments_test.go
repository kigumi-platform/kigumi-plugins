package main

import (
	"context"
	"os"
	"strings"
	"testing"

	catalogspec "kigumi.sadman.xyz/kigumi/spec/catalog"
)

func envEnt(name, tier string) map[string]any {
	return ent("Environment", "default", name, map[string]any{"owner": "group:default/platform", "tier": tier})
}

func inEnv(kind, env string) map[string]any {
	spec := map[string]any{"owner": "group:default/dev"}
	if env != "" {
		spec["environment"] = env
	}
	return ent(kind, "default", "x", spec)
}

func TestTier(t *testing.T) {
	f := newFakeCatalog(t)
	f.set(envEnt("prod-eu", "production"), envEnt("dev", "development"), envEnt("broken", "prod"))
	set, _, _, err := f.client().feed(context.Background(), environmentFeed)
	if err != nil {
		t.Fatal(err)
	}
	prog, uses, err := compileWhen(`tier(context.e) == context.want`)
	if err != nil || len(uses.feeds) != 1 || uses.feeds[0] != environmentFeed {
		t.Fatalf("%v %v", uses, err)
	}
	other := inEnv("Environment", "environment:default/prod-eu")
	other["apiVersion"] = "acme.com/v1"
	loaded := &PolicySet{feedData: map[*feed]feedSet{environmentFeed: set}}
	for _, c := range []struct {
		name string
		ps   *PolicySet
		e    any
		want string
		err  string
	}{
		{"an environment's own", loaded, envEnt("staging", "staging"), "staging", ""},
		{"an environment's own, without Environments", &PolicySet{}, envEnt("staging", "staging"), "staging", ""},
		{"an environment without a usable tier", loaded, envEnt("x", "prod"), "", `environment x: tier "prod" is not one of`},
		{"in an environment", loaded, inEnv("Component", "environment:default/prod-eu"), "production", ""},
		{"a resource in one", loaded, inEnv("Resource", "environment:default/dev"), "development", ""},
		{"another group's Environment is an entity", loaded, other, "production", ""},
		{"in none", loaded, inEnv("Component", ""), "", ""},
		{"in none, without Environments", &PolicySet{}, inEnv("Component", ""), "", ""},
		{"in one the catalog has not", loaded, inEnv("Component", "environment:default/gone"), "", "the catalog has no environment:default/gone"},
		{"in one with a bad tier", loaded, inEnv("Component", "environment:default/broken"), "", "environment:default/broken cannot be read"},
		{"in what is not an Environment", loaded, inEnv("Component", "group:default/dev"), "", "group:default/dev is not an Environment"},
		{"without Environments", &PolicySet{}, inEnv("Component", "environment:default/prod-eu"), "", "the catalog's Environments are unavailable"},
		{"a ref", loaded, "prod-eu", "production", ""},
		{"a full ref", loaded, "environment:default/dev", "development", ""},
		{"an empty ref", &PolicySet{}, "", "", ""},
		{"a ref the catalog has not", loaded, "gone", "", `tier("gone"): the catalog has no environment:default/gone`},
		{"not an entity or ref", loaded, 42, "", "no such overload"},
	} {
		ok, err := c.ps.evalWhen(prog, Identity{}, Check{Context: map[string]any{"e": c.e, "want": c.want}})
		if (err == nil) != (c.err == "") || err != nil && !strings.Contains(err.Error(), c.err) || err == nil && !ok {
			t.Errorf("%s: %v %v, want %q %q", c.name, ok, err, c.want, c.err)
		}
	}
	// A literal ref is checked when the policies load.
	if _, uses, _ := compileWhen(`tier("prod-eu") == "production"`); len(uses.refs) != 1 || uses.refs[0].f != environmentFeed {
		t.Errorf("literal ref: %v", uses.refs)
	}
}

// The tiers docs/conditions.md names are the contract's.
func TestTiersDocumented(t *testing.T) {
	b, err := os.ReadFile("docs/conditions.md")
	if err != nil {
		t.Fatal(err)
	}
	tiers := catalogspec.Tiers
	want := "Tiers are `" + strings.Join(tiers[:len(tiers)-1], "`, `") + "` and `" + tiers[len(tiers)-1] + "`."
	if !strings.Contains(string(b), want) {
		t.Errorf("docs/conditions.md does not say %q", want)
	}
}

func kindRequests(f *fakeCatalog, kind string) int {
	n := 0
	for _, r := range f.seen() {
		if strings.Contains(r, "kind="+kind) {
			n++
		}
	}
	return n
}

// Environments are read while a condition calls tier, alongside Schedules,
// each fed to its own function.
func TestEnvironmentsLoader(t *testing.T) {
	f := newFakeCatalog(t)
	f.set(freezeEnt("default", "change-freeze"), envEnt("prod", "production"))
	dir := t.TempDir()
	policy := func(when string) string {
		return "apiVersion: rbac.kigumi/v1\nkind: Role\nmetadata: {name: r}\nspec: {permissions: [a.b]}\n---\n" +
			"apiVersion: rbac.kigumi/v1\nkind: RoleBinding\nmetadata: {name: b}\nspec: {role: r, subjects: [\"*\"]}\n---\n" +
			"apiVersion: rbac.kigumi/v1\nkind: Policy\nmetadata: {name: p}\nspec:\n  rules:\n    - effect: deny\n      subjects: [\"*\"]\n" +
			"      permissions: [a.b]\n      when: '" + when + "'\n"
	}
	write(t, dir+"/p.yaml", policy(`activeDuring("change-freeze")`))
	l := newLoader(dir)
	l.core = f.client()
	ctx := context.Background()
	if !l.Reload(ctx) || len(l.Problems()) != 0 || kindRequests(f, "environment") != 0 || kindRequests(f, "schedule") == 0 {
		t.Fatalf("activeDuring alone: %v", l.Problems())
	}
	both := `activeDuring("change-freeze") && tier(context.e) == "production"`
	write(t, dir+"/p.yaml", policy(both))
	if !l.Reload(ctx) || len(l.Problems()) != 0 || kindRequests(f, "environment") == 0 {
		t.Fatalf("tier not applied: %v", l.Problems())
	}
	denied := func(env string) bool {
		ps := l.Current()
		ps.clock = clockAt(inFreeze)
		return !ps.Decide(member("x"), Check{Permission: "a.b", Context: map[string]any{"e": inEnv("Component", env)}}, nil).Allow
	}
	if !denied("environment:default/prod") || denied("") {
		t.Error("tier not read from the catalog's Environments")
	}
	// An Environment's tier changes: picked up on the next poll.
	f.set(freezeEnt("default", "change-freeze"), envEnt("prod", "staging"))
	if !l.Reload(ctx) || denied("environment:default/prod") {
		t.Error("changed Environment not picked up")
	}
	// The catalog fails: a problem for each kind, and the deny rule denies.
	f.fail(500, "x")
	l.Reload(ctx)
	p := l.Problems()
	if len(p) != 2 || p[0].Source != environmentFeed.source() || p[1].Source != scheduleFeed.source() ||
		!strings.Contains(p[0].Message, "Environments unavailable; tier is an error") || !denied("environment:default/prod") {
		t.Errorf("failure: %v", p)
	}
}
