package main

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestParseRef(t *testing.T) {
	cases := []struct {
		in, def, want string
		wantErr       bool
	}{
		{"team-a", "group", "group:default/team-a", false},
		{"ns1/team-a", "group", "group:ns1/team-a", false},
		{"user:alice", "group", "user:default/alice", false},
		{"user:default/alice", "group", "user:default/alice", false},
		{"Group:Default/Team-A", "group", "group:default/team-a", false},
		{"component:default/x", "api", "component:default/x", false},
		{"", "group", "", true},
		{"widget:default/x", "group", "", true},
		{"group:default/", "group", "", true},
		{"a/b/c", "group", "", true},
		{"-bad", "group", "", true},
		{"has space", "group", "", true},
	}
	for _, c := range cases {
		got, err := parseRef(c.in, c.def)
		if (err != nil) != c.wantErr || got != c.want {
			t.Errorf("parseRef(%q,%q) = %q, %v; want %q (err %v)", c.in, c.def, got, err, c.want, c.wantErr)
		}
	}
}

func decode(t *testing.T, src string) (*Entity, []string) {
	t.Helper()
	var n yaml.Node
	if err := yaml.Unmarshal([]byte(src), &n); err != nil {
		t.Fatal(err)
	}
	return decodeEntity(n.Content[0], nil)
}

func TestDecodeEntityDefaultsAndCanonicalKind(t *testing.T) {
	e, probs := decode(t, "apiVersion: backstage.io/v1alpha1\nkind: component\nmetadata:\n  name: payments\n  title: Payments\n  labels: {tier: gold}\nspec:\n  type: service\n")
	if len(probs) != 0 {
		t.Fatalf("problems: %v", probs)
	}
	if e.Kind != "Component" || e.Metadata.Namespace != "default" || e.Metadata.Name != "payments" || e.Ref() != "component:default/payments" {
		t.Fatalf("%+v", e)
	}
	if e.Metadata.Labels["tier"] != "gold" || e.Metadata.Annotations == nil || e.Metadata.Tags == nil || e.Spec["type"] != "service" {
		t.Fatalf("%+v", e)
	}
}

func TestDecodeEntityKeepsMetadataAccess(t *testing.T) {
	e, probs := decode(t, "apiVersion: kigumi/v1\nkind: Component\nmetadata:\n  name: payments\n  access:\n    - role: handle\n      permissions: [catalog.entity.read]\nspec: {}\n")
	if len(probs) != 0 {
		t.Fatalf("problems: %v", probs)
	}
	want := []any{map[string]any{"role": "handle", "permissions": []any{"catalog.entity.read"}}}
	if !reflect.DeepEqual(e.Metadata.Access, want) {
		t.Fatalf("access = %#v", e.Metadata.Access)
	}
	b, _ := json.Marshal(e)
	if !strings.Contains(string(b), `"access":[{"permissions":["catalog.entity.read"],"role":"handle"}]`) {
		t.Fatalf("not served: %s", b)
	}
	e, _ = decode(t, "apiVersion: kigumi/v1\nkind: Component\nmetadata:\n  name: plain\nspec: {}\n")
	if b, _ := json.Marshal(e); strings.Contains(string(b), "access") {
		t.Fatalf("unexpected access: %s", b)
	}
}

func TestDecodeEntityShortRefsPerField(t *testing.T) {
	src := `apiVersion: kigumi/v1
kind: Component
metadata: {name: svc}
spec:
  owner: team-a
  system: shop
  dependsOn: [db, "resource:default/pg", other/lib]
  providesApis: [orders]
  consumesApis: [api:ns/billing]
`
	e, probs := decode(t, src)
	if len(probs) != 0 {
		t.Fatal(probs)
	}
	want := map[string]any{
		"owner":        "group:default/team-a",
		"system":       "system:default/shop",
		"dependsOn":    []any{"component:default/db", "resource:default/pg", "component:other/lib"},
		"providesApis": []any{"api:default/orders"},
		"consumesApis": []any{"api:ns/billing"},
	}
	for k, v := range want {
		if !reflect.DeepEqual(e.Spec[k], v) {
			t.Errorf("spec.%s = %#v, want %#v", k, e.Spec[k], v)
		}
	}
	if len(e.links) != 7 {
		t.Errorf("links: %+v", e.links)
	}

	cases := map[string]map[string]any{
		"System": {"domain": "payments", "owner": "t"},
		"User":   {"memberOf": []string{"dev", "group:x/ops"}},
		"Group":  {"parent": "org", "members": []string{"alice", "user:y/bob"}},
		// Documentation documents any kind; short refs are components.
		"Documentation": {"owner": "t", "documents": []string{"receipts", "api:x/pay", "system:shop"}, "source": "fs:kigumi/docs"},
	}
	wantSpec := map[string]map[string]any{
		"System": {"domain": "domain:default/payments", "owner": "group:default/t"},
		"User":   {"memberOf": []any{"group:default/dev", "group:x/ops"}},
		"Group":  {"parent": "group:default/org", "members": []any{"user:default/alice", "user:y/bob"}},
		"Documentation": {"owner": "group:default/t", "documents": []any{"component:default/receipts", "api:x/pay", "system:default/shop"},
			"source": "fs:kigumi/docs"},
	}
	for kind, spec := range cases {
		b, _ := yaml.Marshal(map[string]any{"apiVersion": "kigumi/v1", "kind": kind, "metadata": map[string]any{"name": "e"}, "spec": spec})
		e, probs := decode(t, string(b))
		if len(probs) != 0 {
			t.Fatal(kind, probs)
		}
		for k, v := range wantSpec[kind] {
			if !reflect.DeepEqual(e.Spec[k], v) {
				t.Errorf("%s spec.%s = %#v, want %#v", kind, k, e.Spec[k], v)
			}
		}
	}
}

func TestDecodeEntityProblems(t *testing.T) {
	cases := []struct {
		name, src, want string
		kept            bool // entity still loaded
	}{
		{"not a mapping", "- a\n- b\n", "mapping", false},
		{"missing apiVersion", "kind: Component\nmetadata: {name: x}\n", "apiVersion", false},
		{"bad apiVersion", "apiVersion: v9\nkind: Component\nmetadata: {name: x}\n", "unsupported apiVersion", false},
		{"missing kind", "apiVersion: kigumi/v1\nmetadata: {name: x}\n", "kind", false},
		{"unknown kind", "apiVersion: kigumi/v1\nkind: Widget\nmetadata: {name: x}\n", "unknown kind", false},
		{"missing name", "apiVersion: kigumi/v1\nkind: Component\nmetadata: {}\n", "metadata.name", false},
		{"no metadata", "apiVersion: kigumi/v1\nkind: Component\n", "metadata.name", false},
		{"bad name", "apiVersion: kigumi/v1\nkind: Component\nmetadata: {name: -x}\n", "invalid metadata.name", false},
		{"long name", "apiVersion: kigumi/v1\nkind: Component\nmetadata: {name: " + strings.Repeat("a", 65) + "}\n", "invalid metadata.name", false},
		{"bad namespace", "apiVersion: kigumi/v1\nkind: Component\nmetadata: {name: x, namespace: 'bad ns'}\n", "invalid metadata.namespace", false},
		{"uppercase name", "apiVersion: kigumi/v1\nkind: Component\nmetadata: {name: Payments}\n", "must be lowercase", true},
		{"labels wrong type", "apiVersion: kigumi/v1\nkind: Component\nmetadata: {name: x, labels: [a]}\n", "invalid entity", false},
		{"spec not mapping", "apiVersion: kigumi/v1\nkind: Component\nmetadata: {name: x}\nspec: [a]\n", "spec", false},
		{"owner not string", "apiVersion: kigumi/v1\nkind: Component\nmetadata: {name: x}\nspec: {owner: [a]}\n", "spec.owner", true},
		{"dependsOn not list", "apiVersion: kigumi/v1\nkind: Component\nmetadata: {name: x}\nspec: {dependsOn: a}\n", "spec.dependsOn", true},
		{"bad ref", "apiVersion: kigumi/v1\nkind: Component\nmetadata: {name: x}\nspec: {owner: 'a b'}\n", "spec.owner", true},
		{"unknown ref kind", "apiVersion: kigumi/v1\nkind: Component\nmetadata: {name: x}\nspec: {owner: 'widget:w'}\n", "spec.owner", true},
	}
	for _, c := range cases {
		e, probs := decode(t, c.src)
		if len(probs) == 0 || !strings.Contains(strings.Join(probs, "|"), c.want) {
			t.Errorf("%s: problems %v, want one containing %q", c.name, probs, c.want)
		}
		if (e != nil) != c.kept {
			t.Errorf("%s: entity kept = %v, want %v", c.name, e != nil, c.kept)
		}
	}
}

func TestDecodeEntityUppercaseNameIsLowercased(t *testing.T) {
	e, _ := decode(t, "apiVersion: kigumi/v1\nkind: Component\nmetadata: {name: Payments}\n")
	if e.Metadata.Name != "payments" {
		t.Fatalf("name %q", e.Metadata.Name)
	}
}
