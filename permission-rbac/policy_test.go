package main

import (
	"reflect"
	"strings"
	"testing"
)

const validDocs = `apiVersion: rbac.kigumi/v1
kind: Role
metadata: { name: catalog-editor, description: edits }
spec:
  permissions: [catalog.entity.read, catalog.entity.update]
---
apiVersion: rbac.kigumi/v1
kind: RoleBinding
metadata: { name: dev-editors }
spec:
  role: catalog-editor
  subjects: [Group:default/dev, user:default/alice]
  resources:
    types: [catalog-entity]
    refs: [component:default/payments]
    kinds: [Component, api]
    namespaces: [default]
  when: resource.spec.lifecycle != "production"
---
apiVersion: rbac.kigumi/v1
kind: Policy
metadata: { name: prod-protection }
spec:
  rules:
    - effect: deny
      subjects: ["*"]
      permissions: [catalog.entity.delete]
      resources: { types: [catalog-entity] }
      when: 'resource.metadata.labels["tier"] == "prod"'
    - effect: allow
      subjects: ["*"]
      permissions: ["*"]
`

func TestParseValid(t *testing.T) {
	docs, probs := ParseDocuments("a.yaml", []byte(validDocs))
	if len(probs) != 0 {
		t.Fatalf("problems: %v", probs)
	}
	if len(docs) != 3 {
		t.Fatalf("docs = %d", len(docs))
	}
	role := docs[0].(*Role)
	if role.Name != "catalog-editor" || role.Description != "edits" || role.Source != "a.yaml" || role.Line != 1 {
		t.Errorf("role = %+v", role)
	}
	b := docs[1].(*RoleBinding)
	if b.Line != 7 || b.When == "" || b.Role != "catalog-editor" {
		t.Errorf("binding = %+v", b)
	}
	if want := []string{"group:default/dev", "user:default/alice"}; !reflect.DeepEqual(b.Subjects, want) {
		t.Errorf("subjects = %v", b.Subjects)
	}
	if want := []string{"component", "api"}; !reflect.DeepEqual(b.Resources.Kinds, want) {
		t.Errorf("kinds = %v", b.Resources.Kinds)
	}
	p := docs[2].(*Policy)
	if len(p.Rules) != 2 || p.Rules[0].Effect != "deny" || !reflect.DeepEqual(p.Rules[1].Subjects, []string{"*"}) {
		t.Errorf("policy = %+v", p)
	}
	set, probs := Build(docs)
	if len(probs) != 0 || len(set.Roles) != 1 || len(set.Bindings) != 1 || len(set.Policies) != 1 {
		t.Errorf("set = %+v probs = %v", set, probs)
	}
}

// problemDoc is a document of kind with spec, for parseProblemTests.
func problemDoc(kind, spec string) string {
	return "apiVersion: rbac.kigumi/v1\nkind: " + kind + "\nmetadata: {name: x}\nspec:\n" + spec
}

// parseProblemTests are documents ParseDocuments rejects, each with the
// line and message of its problem; schema_test.go checks the schemas reject
// those whose problem is in spec.
var parseProblemTests = []struct {
	name string
	doc  string
	line int // 0 = don't check
	msg  string
}{
	{"unknown kind", "apiVersion: rbac.kigumi/v1\nkind: Thing\nmetadata: {name: x}\nspec: {}\n", 2, `unknown kind "Thing"`},
	{"missing kind", "apiVersion: rbac.kigumi/v1\nmetadata: {name: x}\nspec: {}\n", 1, "missing kind"},
	{"bad apiVersion", "apiVersion: kigumi/v2\nkind: Role\nmetadata: {name: x}\nspec:\n  permissions: [a.b]\n", 1, "unsupported apiVersion"},
	{"missing apiVersion", "kind: Role\nmetadata: {name: x}\nspec:\n  permissions: [a.b]\n", 1, "missing apiVersion"},
	{"bad name upper", "apiVersion: rbac.kigumi/v1\nkind: Role\nmetadata: {name: Bad}\nspec:\n  permissions: [a.b]\n", 3, "invalid metadata.name"},
	{"bad name leading dash", "apiVersion: rbac.kigumi/v1\nkind: Role\nmetadata: {name: -x}\nspec:\n  permissions: [a.b]\n", 3, "invalid metadata.name"},
	{"bad name too long", "apiVersion: rbac.kigumi/v1\nkind: Role\nmetadata: {name: " + strings.Repeat("a", 64) + "}\nspec:\n  permissions: [a.b]\n", 3, "invalid metadata.name"},
	{"missing name", "apiVersion: rbac.kigumi/v1\nkind: Role\nmetadata: {}\nspec:\n  permissions: [a.b]\n", 0, "missing metadata.name"},
	{"missing spec", "apiVersion: rbac.kigumi/v1\nkind: Role\nmetadata: {name: x}\n", 0, "missing spec"},
	{"role invalid pattern item line", problemDoc("Role", "  permissions:\n    - a.b\n    - 'a..b'\n"), 7, `invalid permission pattern "a..b"`},
	{"binding invalid subject item line", problemDoc("RoleBinding", "  role: r\n  subjects:\n    - 'user:default/a'\n    - 'bob smith'\n"), 8, `invalid subject "bob smith"`},
	{"role invalid pattern", problemDoc("Role", "  permissions: [a.b, 'a..b']\n"), 5, `invalid permission pattern "a..b"`},
	{"role partial wildcard", problemDoc("Role", "  permissions: ['a.*b']\n"), 5, "invalid permission pattern"},
	{"role single segment", problemDoc("Role", "  permissions: [catalog]\n"), 5, "invalid permission pattern"},
	{"unknown field top", problemDoc("Role", "  permissions: [a.b]\n") + "extra: 1\n", 6, `unknown field "extra"`},
	{"unknown field spec", problemDoc("Role", "  permissions: [a.b]\n  nope: 1\n"), 6, `unknown field "nope"`},
	{"unknown field metadata", "apiVersion: rbac.kigumi/v1\nkind: Role\nmetadata:\n  name: x\n  labels: {}\nspec:\n  permissions: [a.b]\n", 5, `unknown field "labels"`},
	{"unknown field selector", problemDoc("RoleBinding", "  role: r\n  subjects: ['*']\n  resources:\n    colour: red\n"), 8, `unknown field "colour"`},
	{"binding missing role", problemDoc("RoleBinding", "  subjects: ['*']\n"), 0, "missing role"},
	{"binding empty subjects", problemDoc("RoleBinding", "  role: r\n  subjects: []\n"), 6, "subjects must not be empty"},
	{"binding missing subjects", problemDoc("RoleBinding", "  role: r\n"), 0, "missing subjects"},
	{"bad subject", problemDoc("RoleBinding", "  role: r\n  subjects: ['a b']\n"), 6, `invalid subject "a b"`},
	{"literal-looking subject", problemDoc("RoleBinding", "  role: r\n  subjects: ['**']\n"), 6, "invalid subject"},
	{"bad subject kind", problemDoc("RoleBinding", "  role: r\n  subjects: ['component:default/x']\n"), 6, "invalid subject"},
	{"selector bare extra kind", problemDoc("RoleBinding", "  role: r\n  subjects: ['*']\n  resources:\n    kinds: [component, policy]\n"), 8, `kinds: "policy" is not a built-in kind: name it with its group`},
	{"empty selector list", problemDoc("RoleBinding", "  role: r\n  subjects: ['*']\n  resources:\n    types: []\n"), 8, "types must not be empty"},
	{"selector not mapping", problemDoc("RoleBinding", "  role: r\n  subjects: ['*']\n  resources: [a]\n"), 7, "must be a mapping"},
	{"when not string", problemDoc("RoleBinding", "  role: r\n  subjects: ['*']\n  when: 5\n"), 7, "when must be a string"},
	{"policy empty rules", problemDoc("Policy", "  rules: []\n"), 5, "rules must not be empty"},
	{"policy missing rules", problemDoc("Policy", "  {}\n"), 0, "missing rules"},
	{"rule invalid effect", problemDoc("Policy", "  rules:\n    - effect: permit\n      permissions: [a.b]\n"), 6, `invalid effect "permit"`},
	{"rule missing effect", problemDoc("Policy", "  rules:\n    - permissions: [a.b]\n"), 0, "missing effect"},
	{"rule empty permissions", problemDoc("Policy", "  rules:\n    - effect: allow\n      subjects: ['*']\n      permissions: []\n"), 8, "must not be empty"},
	{"rule missing permissions", problemDoc("Policy", "  rules:\n    - effect: allow\n"), 0, "missing permissions"},
	{"rule invalid pattern", problemDoc("Policy", "  rules:\n    - effect: allow\n      subjects: ['*']\n      permissions: ['Bad.x']\n"), 8, "invalid permission pattern"},
	{"rule bad subject", problemDoc("Policy", "  rules:\n    - effect: allow\n      subjects: ['user:']\n      permissions: [a.b]\n"), 7, "invalid subject"},
	{"rule missing subjects", problemDoc("Policy", "  rules:\n    - effect: allow\n      permissions: [a.b]\n"), 6, "missing subjects"},
	{"rule empty subjects", problemDoc("Policy", "  rules:\n    - effect: allow\n      subjects: []\n      permissions: [a.b]\n"), 7, "subjects must not be empty"},
	{"rule unknown field", problemDoc("Policy", "  rules:\n    - effect: allow\n      subjects: ['*']\n      permissions: [a.b]\n      why: no\n"), 9, `unknown field "why"`},
	{"invalid yaml", "kind: [\n", 0, "invalid YAML"},
	{"not a mapping", "- a\n- b\n", 1, "document must be a mapping"},
}

func TestParseProblems(t *testing.T) {
	for _, tt := range parseProblemTests {
		t.Run(tt.name, func(t *testing.T) {
			docs, probs := ParseDocuments("f.yaml", []byte(tt.doc))
			if len(docs) != 0 {
				t.Errorf("docs returned despite problems: %v", docs)
			}
			var hit *Problem
			for i := range probs {
				if strings.Contains(probs[i].Message, tt.msg) {
					hit = &probs[i]
					break
				}
			}
			if hit == nil {
				t.Fatalf("no problem containing %q in %v", tt.msg, probs)
			}
			if hit.Source != "f.yaml" {
				t.Errorf("source = %q", hit.Source)
			}
			if tt.line != 0 && hit.Line != tt.line {
				t.Errorf("line = %d, want %d (%s)", hit.Line, tt.line, hit.Message)
			}
		})
	}
}

func TestParseLineInSecondDocument(t *testing.T) {
	src := "apiVersion: rbac.kigumi/v1\nkind: Role\nmetadata: {name: ok}\nspec:\n  permissions: [a.b]\n---\napiVersion: rbac.kigumi/v1\nkind: Nope\nmetadata: {name: x}\nspec: {}\n"
	docs, probs := ParseDocuments("f.yaml", []byte(src))
	if len(docs) != 1 || len(probs) != 1 || probs[0].Line != 8 {
		t.Errorf("docs=%d probs=%v", len(docs), probs)
	}
}

func TestBuildProblems(t *testing.T) {
	role := func(name string, line int) *Role {
		return &Role{Meta: Meta{Name: name, Source: "r.yaml", Line: line}, Permissions: []string{"a.b"}}
	}
	tests := []struct {
		name string
		docs []any
		line int
		msg  string
	}{
		{"duplicate role", []any{role("x", 1), role("x", 9)}, 9, `duplicate Role name "x"`},
		{"duplicate binding", []any{role("r", 1),
			&RoleBinding{Meta: Meta{Name: "b", Source: "b.yaml", Line: 2}, Role: "r"},
			&RoleBinding{Meta: Meta{Name: "b", Source: "b.yaml", Line: 12}, Role: "r"}}, 12, "duplicate RoleBinding"},
		{"duplicate policy", []any{
			&Policy{Meta: Meta{Name: "p", Source: "p.yaml", Line: 1}},
			&Policy{Meta: Meta{Name: "p", Source: "p.yaml", Line: 4}}}, 4, "duplicate Policy"},
		{"missing role", []any{&RoleBinding{Meta: Meta{Name: "b", Source: "b.yaml", Line: 3}, Role: "ghost"}}, 3, `missing role "ghost"`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, probs := Build(tt.docs)
			if len(probs) != 1 || !strings.Contains(probs[0].Message, tt.msg) || probs[0].Line != tt.line {
				t.Errorf("probs = %v", probs)
			}
		})
	}
	// Same name across different kinds is fine.
	_, probs := Build([]any{role("x", 1), &Policy{Meta: Meta{Name: "x", Source: "p", Line: 1}}})
	if len(probs) != 0 {
		t.Errorf("cross-kind name flagged: %v", probs)
	}
}

func TestParseEmptyPermissionRole(t *testing.T) {
	for _, spec := range []string{"  permissions: []\n", "  {}\n"} {
		docs, probs := ParseDocuments("a.yaml", []byte("apiVersion: rbac.kigumi/v1\nkind: Role\nmetadata: { name: handle }\nspec:\n"+spec))
		if len(probs) != 0 || len(docs) != 1 || len(docs[0].(*Role).Permissions) != 0 {
			t.Errorf("spec %q: docs=%v problems=%v", spec, docs, probs)
		}
	}
}

// Subjects expand as the catalog expands a ref field: a ref without a
// kind is a group's, without a namespace in default.
func TestSubjectsExpand(t *testing.T) {
	docs, probs := ParseDocuments("a.yaml", []byte("apiVersion: rbac.kigumi/v1\nkind: RoleBinding\nmetadata: {name: b}\nspec: {role: r, subjects: [dev, 'User:alice', 'group:ops/sre', 'ServiceAccount:deploy-bot', '*']}\n"))
	if len(probs) > 0 {
		t.Fatal(probs)
	}
	if got, want := docs[0].(*RoleBinding).Subjects, []string{"group:default/dev", "user:default/alice", "group:ops/sre", "serviceaccount:default/deploy-bot", "*"}; !reflect.DeepEqual(got, want) {
		t.Errorf("subjects %v, want %v", got, want)
	}
}
