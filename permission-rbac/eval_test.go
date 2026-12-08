package main

import (
	"fmt"
	"strings"
	"testing"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/celx"
)

// mustSet parses and builds YAML policy documents, failing on any problem.
func mustSet(t *testing.T, yamlDocs string) *PolicySet {
	t.Helper()
	docs, probs := ParseDocuments("test.yaml", []byte(yamlDocs))
	if len(probs) > 0 {
		t.Fatalf("parse problems: %v", probs)
	}
	ps, probs := Build(docs)
	if len(probs) > 0 {
		t.Fatalf("build problems: %v", probs)
	}
	return ps
}

const baseDocs = `
apiVersion: rbac.kigumi/v1
kind: Role
metadata: { name: editor }
spec: { permissions: [catalog.entity.read, catalog.entity.update] }
---
apiVersion: rbac.kigumi/v1
kind: Role
metadata: { name: reader }
spec: { permissions: [catalog.entity.read] }
`

func entity(ref string, attrs map[string]any) *Resource {
	return &Resource{Type: "catalog-entity", Ref: ref, Attributes: attrs}
}

type decideCase struct {
	name   string
	docs   string
	id     Identity
	check  Check
	grants []string
	want   Result
}

func runCases(t *testing.T, cases []decideCase) {
	t.Helper()
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ps := mustSet(t, baseDocs+"---\n"+tc.docs)
			got := ps.Decide(tc.id, tc.check, tc.grants)
			if got != tc.want {
				t.Fatalf("got %+v, want %+v", got, tc.want)
			}
		})
	}
}

var (
	alice = Identity{Sub: "user:default/alice", Groups: []string{"group:default/dev"}}
	guest = Identity{Sub: "user:default/anon", Guest: true}
	bot   = Identity{Sub: "serviceaccount:default/deploy-bot", Groups: []string{"group:default/deployers"}}
	read  = Check{Permission: "catalog.entity.read"}
)

func TestDecideBindings(t *testing.T) {
	bind := func(subjects, extra string) string {
		return "apiVersion: rbac.kigumi/v1\nkind: RoleBinding\nmetadata: { name: b }\nspec:\n  role: editor\n  subjects: " + subjects + "\n" + extra
	}
	readOf := func(ref string, attrs map[string]any) Check {
		return Check{Permission: "catalog.entity.read", Resource: entity(ref, attrs)}
	}
	runCases(t, []decideCase{
		{"user subject", bind("[user:default/alice]", ""), alice, read, nil, Result{true, "rolebinding/b"}},
		{"group subject", bind("[group:default/dev]", ""), alice, read, nil, Result{true, "rolebinding/b"}},
		{"other subject", bind("[user:default/bob]", ""), alice, read, nil, defaultDeny},
		{"star subject", bind("['*']", ""), alice, read, nil, Result{true, "rolebinding/b"}},
		{"star subject guest", bind("['*']", ""), guest, read, nil, Result{true, "rolebinding/b"}},
		{"service account subject", bind("[serviceaccount:default/deploy-bot]", ""), bot, read, nil, Result{true, "rolebinding/b"}},
		{"service account group subject", bind("[group:default/deployers]", ""), bot, read, nil, Result{true, "rolebinding/b"}},
		{"star grants no service account", bind("['*']", ""), bot, read, nil, defaultDeny},
		{"user of the same name", bind("[user:default/deploy-bot]", ""), bot, read, nil, defaultDeny},
		{"service account is no user", bind("[serviceaccount:default/alice]", ""), alice, read, nil, defaultDeny},
		{"permission not in role", bind("['*']", ""), alice, Check{Permission: "catalog.entity.delete"}, nil, defaultDeny},
		{"scope type match", bind("['*']", "  resources: { types: [catalog-entity] }\n"), alice, readOf("component:default/x", nil), nil, Result{true, "rolebinding/b"}},
		{"scope type mismatch", bind("['*']", "  resources: { types: [plugin] }\n"), alice, readOf("component:default/x", nil), nil, defaultDeny},
		{"scope ref match", bind("['*']", "  resources: { refs: [component:default/x] }\n"), alice, readOf("component:default/x", nil), nil, Result{true, "rolebinding/b"}},
		{"scope ref mismatch", bind("['*']", "  resources: { refs: [component:default/x] }\n"), alice, readOf("component:default/y", nil), nil, defaultDeny},
		{"scope kind qualified core", bind("['*']", "  resources: { kinds: [api.kigumi] }\n"), alice, readOf("api:default/x", nil), nil, Result{true, "rolebinding/b"}},
		{"scope kind other group", bind("['*']", "  resources: { kinds: [policy.rbac.kigumi] }\n"), alice, readOf("policy.rbac.kigumi:kigumi-system/x", nil), nil, Result{true, "rolebinding/b"}},
		{"scope kind other group not core", bind("['*']", "  resources: { kinds: [component.acme.com] }\n"), alice, readOf("component:default/x", nil), nil, defaultDeny},
		{"scope kind match case-insensitive", bind("['*']", "  resources: { kinds: [API] }\n"), alice, readOf("Api:default/x", nil), nil, Result{true, "rolebinding/b"}},
		{"scope kind mismatch", bind("['*']", "  resources: { kinds: [api] }\n"), alice, readOf("component:default/x", nil), nil, defaultDeny},
		{"scope namespace match", bind("['*']", "  resources: { namespaces: [prod] }\n"), alice, readOf("component:prod/x", nil), nil, Result{true, "rolebinding/b"}},
		{"scope namespace mismatch", bind("['*']", "  resources: { namespaces: [prod] }\n"), alice, readOf("component:default/x", nil), nil, defaultDeny},
		{"scope AND", bind("['*']", "  resources: { kinds: [api], namespaces: [prod] }\n"), alice, readOf("component:prod/x", nil), nil, defaultDeny},
		{"unparsable ref matches neither", bind("['*']", "  resources: { kinds: [component] }\n"), alice, readOf("garbage", nil), nil, defaultDeny},
		{"unparsable ref vs namespaces", bind("['*']", "  resources: { namespaces: [default] }\n"), alice, readOf("a:b:c/d", nil), nil, defaultDeny},
		{"scoped binding without resource", bind("['*']", "  resources: { types: [catalog-entity] }\n"), alice, read, nil, defaultDeny},
		{"unscoped binding without resource", bind("['*']", ""), alice, read, nil, Result{true, "rolebinding/b"}},
	})
}

func TestDecideConditions(t *testing.T) {
	bindWhen := func(when string) string {
		return "apiVersion: rbac.kigumi/v1\nkind: RoleBinding\nmetadata: { name: b }\nspec:\n  role: editor\n  subjects: ['*']\n  when: '" + when + "'\n"
	}
	ruleDoc := func(effect, when string) string {
		return "apiVersion: rbac.kigumi/v1\nkind: Policy\nmetadata: { name: p }\nspec:\n  rules:\n    - effect: " + effect + "\n      subjects: ['*']\n      permissions: [catalog.entity.*]\n      when: '" + when + "'\n"
	}
	prod := map[string]any{"metadata": map[string]any{"labels": map[string]any{"tier": "prod"}}}
	noTier := map[string]any{"metadata": map[string]any{"labels": map[string]any{}}}
	res := func(attrs map[string]any) Check {
		return Check{Permission: "catalog.entity.read", Resource: entity("component:default/x", attrs)}
	}
	items := make([]any, 200)
	for i := range items {
		items[i] = int64(i)
	}
	const tierProd = `resource.metadata.labels[?"tier"].orValue("") == "prod"`
	runCases(t, []decideCase{
		{"binding when true", bindWhen(`user.sub == "user:default/alice"`), alice, read, nil, Result{true, "rolebinding/b"}},
		{"binding when false", bindWhen(`user.sub == "user:default/bob"`), alice, read, nil, defaultDeny},
		{"binding when groups in", bindWhen(`"group:default/dev" in user.groups`), alice, read, nil, Result{true, "rolebinding/b"}},
		{"binding when guest", bindWhen(`!user.guest`), guest, read, nil, defaultDeny},
		{"binding when permission", bindWhen(`permission == "catalog.entity.read"`), alice, read, nil, Result{true, "rolebinding/b"}},
		{"binding when resourceType", bindWhen(`resourceType == "catalog-entity" && resourceRef == "component:default/x"`), alice, res(nil), nil, Result{true, "rolebinding/b"}},
		{"resource strings empty without resource", bindWhen(`resourceType == "" && resourceRef == ""`), alice, read, nil, Result{true, "rolebinding/b"}},
		{"allow when error does not allow", bindWhen(`resource.missing == "x"`), alice, res(nil), nil, defaultDeny},
		{"allow when non-bool does not allow", bindWhen(`resource.metadata.name`), alice, res(map[string]any{"metadata": map[string]any{"name": "x"}}), nil, defaultDeny},
		{"policy allow when error does not allow", ruleDoc("allow", `resource.missing == "x"`), alice, res(nil), nil, defaultDeny},
		{"policy allow when true", ruleDoc("allow", tierProd), alice, res(prod), nil, Result{true, "policy/p#0"}},
		{"missing label via optional", ruleDoc("allow", tierProd), alice, res(noTier), nil, defaultDeny},
		{"missing label via optional, deny not triggered", ruleDoc("deny", tierProd), alice, res(noTier), nil, defaultDeny},
		{"deny when true", ruleDoc("deny", tierProd), alice, res(prod), nil, Result{false, "policy/p#0"}},
		{"deny when false", ruleDoc("deny", `false`), alice, res(prod), nil, defaultDeny},
		{"deny when missing attribute without optional denies", ruleDoc("deny", tierProd), alice, res(nil), nil, Result{false, "policy/p#0"}},
		{"deny when error denies", ruleDoc("deny", `resource.missing == "x"`), alice, res(nil), nil, Result{false, "policy/p#0"}},
		{"deny when cost exceeded denies", ruleDoc("deny", `resource.items.all(a, resource.items.all(b, b >= 0))`), alice, res(map[string]any{"items": items}), nil, Result{false, "policy/p#0"}},
		{"allow when cost exceeded does not allow", ruleDoc("allow", `resource.items.all(a, resource.items.all(b, b >= 0))`), alice, res(map[string]any{"items": items}), nil, defaultDeny},
		{"cost within limit", ruleDoc("allow", `resource.items.all(a, a >= 0)`), alice, res(map[string]any{"items": items}), nil, Result{true, "policy/p#0"}},
		{"ref() in when", bindWhen(`ref("team-a", "group") == "group:default/team-a"`), alice, read, nil, Result{true, "rolebinding/b"}},
	})
}

func TestDecidePolicies(t *testing.T) {
	pol := func(rules string) string {
		return "apiVersion: rbac.kigumi/v1\nkind: Policy\nmetadata: { name: p }\nspec:\n  rules:\n" + rules
	}
	runCases(t, []decideCase{
		{"allow rule", pol("    - { effect: allow, subjects: ['group:default/dev'], permissions: ['catalog.*'] }\n"), alice, read, nil, Result{true, "policy/p#0"}},
		{"allow rule omitted subjects", pol("    - { effect: allow, subjects: ['*'], permissions: ['catalog.*'] }\n"), guest, read, nil, Result{true, "policy/p#0"}},
		{"allow rule wrong subject", pol("    - { effect: allow, subjects: ['user:default/bob'], permissions: ['catalog.*'] }\n"), alice, read, nil, defaultDeny},
		{"rule index in reason", pol("    - { effect: allow, subjects: ['user:default/bob'], permissions: ['catalog.*'] }\n    - { effect: allow, subjects: ['*'], permissions: ['catalog.*'] }\n"), alice, read, nil, Result{true, "policy/p#1"}},
		{"deny rule", pol("    - { effect: deny, subjects: ['*'], permissions: ['catalog.entity.read'] }\n"), alice, read, nil, Result{false, "policy/p#0"}},
		{"star allow rule skips service accounts", pol("    - { effect: allow, subjects: ['*'], permissions: ['catalog.*'] }\n"), bot, read, nil, defaultDeny},
		{"star deny rule hits service accounts", pol("    - { effect: deny, subjects: ['*'], permissions: ['catalog.entity.read'] }\n    - { effect: allow, subjects: ['serviceaccount:default/deploy-bot'], permissions: ['catalog.*'] }\n"), bot, read, nil, Result{false, "policy/p#0"}},
		{"deny scoped rule skips unscoped check", pol("    - { effect: deny, subjects: ['*'], permissions: ['catalog.*'], resources: { types: [catalog-entity] } }\n"), alice, read, nil, defaultDeny},
		{"deny scoped rule hits", pol("    - { effect: deny, subjects: ['*'], permissions: ['catalog.*'], resources: { types: [catalog-entity] } }\n"), alice, Check{Permission: "catalog.entity.read", Resource: entity("component:default/x", nil)}, nil, Result{false, "policy/p#0"}},
	})
}

// A matching deny beats every allow source.
func TestDenyBeatsEachAllowSource(t *testing.T) {
	deny := `
---
apiVersion: rbac.kigumi/v1
kind: Policy
metadata: { name: deny }
spec:
  rules:
    - { effect: deny, subjects: ['*'], permissions: ['catalog.entity.read'] }
`
	access := map[string]any{"metadata": map[string]any{"access": []any{map[string]any{"role": "handle", "permissions": []any{"catalog.entity.read"}}}}}
	check := Check{Permission: "catalog.entity.read", Resource: entity("component:default/x", access)}
	grants := []string{"catalog.entity.read"}
	handle := "apiVersion: rbac.kigumi/v1\nkind: Role\nmetadata: { name: handle }\nspec: { permissions: [] }\n---\n"
	sources := map[string]struct {
		src  string
		want Result
	}{
		"rolebinding": {"apiVersion: rbac.kigumi/v1\nkind: RoleBinding\nmetadata: { name: b }\nspec: { role: editor, subjects: ['*'] }\n", Result{true, "rolebinding/b"}},
		"policy":      {"apiVersion: rbac.kigumi/v1\nkind: Policy\nmetadata: { name: a }\nspec:\n  rules:\n    - { effect: allow, subjects: ['*'], permissions: ['*'] }\n", Result{true, "policy/a#0"}},
		"resource":    {handle + "apiVersion: rbac.kigumi/v1\nkind: RoleBinding\nmetadata: { name: b }\nspec: { role: handle, subjects: ['*'] }\n", Result{true, "resource-access#0"}},
	}
	for name, tc := range sources {
		src := tc.src
		t.Run(name, func(t *testing.T) {
			if got := mustSet(t, baseDocs+"---\n"+src).Decide(alice, check, grants); got != tc.want {
				t.Fatalf("precondition: want %+v without deny, got %+v", tc.want, got)
			}
			got := mustSet(t, baseDocs+"---\n"+src+deny).Decide(alice, check, grants)
			if got != (Result{false, "policy/deny#0"}) {
				t.Fatalf("got %+v", got)
			}
		})
	}
}

func TestResourceSideGrants(t *testing.T) {
	// "base" holds nothing useful itself, so only entries can grant through it.
	roles := `
apiVersion: rbac.kigumi/v1
kind: Role
metadata: { name: base }
spec: { permissions: [other.thing.use] }
---
apiVersion: rbac.kigumi/v1
kind: Role
metadata: { name: wide }
spec: { permissions: [catalog.entity.read] }
---
apiVersion: rbac.kigumi/v1
kind: Role
metadata: { name: handle }
spec: { permissions: [] }
`
	bind := func(role, extra string) string {
		return "apiVersion: rbac.kigumi/v1\nkind: RoleBinding\nmetadata: { name: " + role + "-b }\nspec:\n  role: " + role + "\n  subjects: ['group:default/dev']\n" + extra
	}
	access := func(entries ...any) *Resource {
		return entity("component:default/x", map[string]any{"metadata": map[string]any{"access": entries}})
	}
	entry := func(role string, perms ...any) map[string]any {
		e := map[string]any{"role": role}
		if perms != nil {
			e["permissions"] = perms
		}
		return e
	}
	const read = "catalog.entity.read"
	g := []string{"catalog.entity.*"}
	cases := []struct {
		name   string
		docs   string
		res    *Resource
		perm   string
		grants []string
		want   Result
	}{
		{"allowed", bind("base", ""), access(entry("base", read)), read, g, Result{true, "resource-access#0"}},
		{"entry index in reason", bind("base", ""), access(entry("nope"), "junk", entry("base", read)), read, g, Result{true, "resource-access#2"}},
		{"blocked by grants", bind("base", ""), access(entry("base", read)), read, []string{"catalog.api.*"}, defaultDeny},
		{"no grants", bind("base", ""), access(entry("base", read)), read, nil, defaultDeny},
		{"role bound only with scope", bind("base", "  resources: { kinds: [api] }\n"), access(entry("base", read)), read, g, defaultDeny},
		{"scope that matches is not an unscoped holding", bind("base", "  resources: { kinds: [component] }\n"), access(entry("base", read)), read, g, defaultDeny},
		{"identity lacks role", bind("base", ""), access(entry("wide", read)), read, g, defaultDeny},
		{"subject mismatch", strings.Replace(bind("base", ""), "group:default/dev", "group:default/ops", 1), access(entry("base", read)), read, g, defaultDeny},
		{"entry without permissions ignored", bind("base", ""), access(entry("base")), read, g, defaultDeny},
		{"entry with empty permissions ignored", bind("base", ""), access(entry("base", []any{}...)), read, g, defaultDeny},
		{"resource-side grant allowed (role with empty permissions)", bind("handle", ""), access(entry("handle", read)), read, g, Result{true, "resource-access#0"}},
		{"entry permissions must match permission", bind("base", ""), access(entry("base", "catalog.entity.update")), read, g, defaultDeny},
		{"entry permission pattern", bind("base", ""), access(entry("base", "catalog.entity.*")), read, g, Result{true, "resource-access#0"}},
		{"malformed permissions ignored", bind("base", ""), access(map[string]any{"role": "base", "permissions": read}), read, g, defaultDeny},
		{"malformed permission item ignored", bind("base", ""), access(entry("base", 5)), read, g, defaultDeny},
		{"malformed role ignored", bind("base", ""), access(map[string]any{"role": 3}), read, g, defaultDeny},
		{"access not a list", bind("base", ""), entity("component:default/x", map[string]any{"metadata": map[string]any{"access": "x"}}), read, g, defaultDeny},
		{"no resource", bind("base", ""), nil, read, g, defaultDeny},
		{"when false on binding blocks", bind("base", "  when: 'false'\n"), access(entry("base", read)), read, g, defaultDeny},
		{"when true on binding allows", bind("base", "  when: 'resourceType == \"catalog-entity\"'\n"), access(entry("base", read)), read, g, Result{true, "resource-access#0"}},
		{"when error on binding blocks", bind("base", "  when: 'resource.nope == 1'\n"), access(entry("base", read)), read, g, defaultDeny},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ps := mustSet(t, baseDocs+"---\n"+roles+"---\n"+tc.docs)
			got := ps.Decide(alice, Check{Permission: tc.perm, Resource: tc.res}, tc.grants)
			if got != tc.want {
				t.Fatalf("got %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestNormalizeRef(t *testing.T) {
	cases := []struct{ in, kind, want string }{
		{"team-a", "group", "group:default/team-a"},
		{"group:team-a", "user", "group:default/team-a"},
		{"Group:Prod/team-a", "user", "group:Prod/team-a"},
		{"prod/team-a", "group", "group:prod/team-a"},
		{"USER:default/alice", "group", "user:default/alice"},
		{"", "group", ""},
		{":x", "group", "group:default/x"},
		{"group:", "user", ""},
		{"group:ns/", "user", ""},
	}
	for _, tc := range cases {
		if got := celx.NormalizeRef(tc.in, tc.kind); got != tc.want {
			t.Errorf("celx.NormalizeRef(%q,%q)=%q, want %q", tc.in, tc.kind, got, tc.want)
		}
	}
}

func TestRefFunctionInCEL(t *testing.T) {
	for _, tc := range []struct{ expr, want string }{
		{`ref("team-a", "group")`, "group:default/team-a"},
		{`ref("group:team-a", "user")`, "group:default/team-a"},
		{`ref("Group:x/y", "user")`, "group:x/y"},
		{`ref("", "group")`, ""},
		{`ref(":x", "group")`, "group:default/x"},
		{`ref("group:", "user")`, ""},
		{`ref("group:ns/", "user")`, ""},
	} {
		prog, _, err := compileWhen(tc.expr + ` == "` + tc.want + `"`)
		if err != nil {
			t.Fatal(err)
		}
		if ok, err := (*PolicySet)(nil).evalWhen(prog, Identity{}, Check{}); err != nil || !ok {
			t.Errorf("%s: ok=%v err=%v", tc.expr, ok, err)
		}
	}
}

func TestBuildReportsCompileErrors(t *testing.T) {
	src := `apiVersion: rbac.kigumi/v1
kind: RoleBinding
metadata: { name: b }
spec:
  role: editor
  subjects: ['*']
  when: user.sub ==
---
apiVersion: rbac.kigumi/v1
kind: Policy
metadata: { name: p }
spec:
  rules:
    - effect: allow
      subjects: ["*"]
      permissions: [catalog.entity.read]
      when: '1 + 1'
    - effect: deny
      subjects: ["*"]
      permissions: [catalog.entity.read]
      when: unknown.var
`
	docs, probs := ParseDocuments("pol.yaml", []byte(baseDocs+"---\n"+src))
	if len(probs) > 0 {
		t.Fatal(probs)
	}
	_, probs = Build(docs)
	if len(probs) != 3 {
		t.Fatalf("want 3 problems, got %v", probs)
	}
	base := strings.Count(baseDocs, "\n") + 2
	wantLines := []int{base + 6, base + 16, base + 20}
	for i, p := range probs {
		if p.Source != "pol.yaml" || p.Line != wantLines[i] {
			t.Errorf("problem %d: %+v, want line %d", i, p, wantLines[i])
		}
	}
}

func TestDecideConcurrent(t *testing.T) {
	ps := mustSet(t, baseDocs+"---\napiVersion: rbac.kigumi/v1\nkind: RoleBinding\nmetadata: { name: b }\nspec: { role: editor, subjects: ['*'], when: 'user.sub != \"\"' }\n")
	done := make(chan Result, 16)
	for range 16 {
		go func() { done <- ps.Decide(alice, read, nil) }()
	}
	for range 16 {
		if r := <-done; !r.Allow {
			t.Fatalf("got %+v", r)
		}
	}
}

// A plugin's calls made for no user are plugin:default/<name>: granted
// only what a binding or rule names it for, never by "*".
func TestPluginSubjects(t *testing.T) {
	ps := mustSet(t, `apiVersion: rbac.kigumi/v1
kind: Role
metadata: {name: reader}
spec: {permissions: [catalog.entity.read]}
---
apiVersion: rbac.kigumi/v1
kind: RoleBinding
metadata: {name: docs-reads}
spec: {role: reader, plugins: [docs]}
---
apiVersion: rbac.kigumi/v1
kind: RoleBinding
metadata: {name: everyone}
spec: {role: reader, subjects: ["*"]}
---
apiVersion: rbac.kigumi/v1
kind: Policy
metadata: {name: p}
spec:
  rules:
    - {effect: allow, plugins: [calendar], permissions: [catalog.entity.discover]}
    - {effect: deny, subjects: ["*"], permissions: [catalog.entity.delete]}
    - {effect: allow, plugins: [docs, calendar], permissions: [catalog.entity.delete]}
    - {effect: deny, plugins: [calendar], permissions: [catalog.entity.delete]}
`)
	read := Check{Permission: "catalog.entity.read"}
	for sub, want := range map[string]string{
		"plugin:default/docs":     "true rolebinding/docs-reads",
		"plugin:default/calendar": "false default-deny",
		"user:default/alice":      "true rolebinding/everyone",
	} {
		d := ps.Decide(Identity{Sub: sub}, read, nil)
		if got := fmt.Sprintf("%v %s", d.Allow, d.Reason); got != want {
			t.Errorf("%s: %s, want %s", sub, got, want)
		}
	}
	if d := ps.Decide(Identity{Sub: "plugin:default/calendar"}, Check{Permission: "catalog.entity.discover"}, nil); !d.Allow {
		t.Errorf("rule: %+v", d)
	}
	// A deny for everyone ("*") is a deny for people: it neither stops a
	// plugin nor a service account it does not name, but one that names the
	// plugin does.
	del := Check{Permission: "catalog.entity.delete"}
	if d := ps.Decide(Identity{Sub: "plugin:default/docs"}, del, nil); !d.Allow {
		t.Errorf("a deny with * stopped a plugin: %+v", d)
	}
	if d := ps.Decide(Identity{Sub: "plugin:default/calendar"}, del, nil); d.Allow || d.Reason != "policy/p#3" {
		t.Errorf("a deny naming the plugin: %+v", d)
	}
	if d := ps.Decide(Identity{Sub: "serviceaccount:default/bot"}, del, nil); d.Allow || d.Reason != "policy/p#1" {
		t.Errorf("a deny with * misses a service account: %+v", d)
	}
	for doc, want := range map[string]string{
		"kind: RoleBinding\nmetadata: {name: b}\nspec: {role: reader}":                   "missing subjects",
		"kind: RoleBinding\nmetadata: {name: b}\nspec: {role: reader, plugins: [Docs!]}": `invalid plugin "Docs!"`,
		"kind: RoleBinding\nmetadata: {name: b}\nspec: {role: reader, plugins: []}":      "plugins must not be empty",
	} {
		_, probs := ParseDocuments("t.yaml", []byte("apiVersion: rbac.kigumi/v1\n"+doc))
		if !strings.Contains(fmt.Sprint(probs), want) {
			t.Errorf("%s: %v, want %s", doc, probs, want)
		}
	}
}

// plugins: ["*"] is every plugin, never a person.
func TestEveryPlugin(t *testing.T) {
	ps := mustSet(t, `apiVersion: rbac.kigumi/v1
kind: Role
metadata: {name: admin}
spec: {permissions: ["*"]}
---
apiVersion: rbac.kigumi/v1
kind: RoleBinding
metadata: {name: plugins}
spec: {role: admin, plugins: ["*"]}
`)
	for sub, want := range map[string]bool{"plugin:default/docs": true, "user:default/alice": false, "serviceaccount:default/bot": false} {
		if d := ps.Decide(Identity{Sub: sub}, Check{Permission: "catalog.entity.read"}, nil); d.Allow != want {
			t.Errorf("%s: %+v", sub, d)
		}
	}
}
