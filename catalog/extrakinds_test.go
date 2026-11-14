package main

import (
	"encoding/json"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

const queueSchema = `x-kind: Queue
type: object
properties:
  owner:
    $ref: "https://kigumi.sadman.xyz/schemas/catalog/entity.yml#/$defs/ref"
    x-default-kind: group
    x-allowed-kinds: [group, user]
    x-relation: ownedBy
    x-inverse-relation: ownerOf
  feeds:
    $ref: "https://kigumi.sadman.xyz/schemas/catalog/entity.yml#/$defs/refs"
    x-default-kind: queue
    x-relation: feeds
    x-inverse-relation: fedBy
  size: { type: integer }
`

const queueCatalog = `apiVersion: kigumi/v1
kind: Group
metadata: {name: dev}
---
apiVersion: kigumi/v1
kind: Group
metadata: {name: secret}
---
apiVersion: kigumi/v1
kind: Queue
metadata: {name: q1}
spec: {owner: dev, feeds: [q2]}
---
apiVersion: kigumi/v1
kind: Queue
metadata: {name: q2}
spec: {owner: secret, size: 3}
---
apiVersion: kigumi/v1
kind: Documentation
metadata: {name: d}
spec: {documents: [queue:q1]}
`

// queueConfig writes the Queue schema and answers the config fields that
// load it.
func queueConfig(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	writeFile(t, dir, "queue.yml", queueSchema)
	writeFile(t, dir, "README.md", "not a schema")
	return `,"extraKindSchemas":[` + jsonString(dir) + `]`
}

func relationsOf(e Entity) []string {
	var out []string
	for _, r := range e.Relations {
		out = append(out, r.Type+"="+r.TargetRef)
	}
	return out
}

// A kind from extraKindSchemas loads without extraKinds, and its ref fields
// make relations both ways, as a built-in kind's do.
func TestExtraKindSchemas(t *testing.T) {
	s, _ := authzServer(t, queueCatalog, queueConfig(t))
	if rec := call(s, "GET", "/_kigumi/cap/catalog.v1/problems", "", testToken); strings.Contains(rec.Body.String(), "message") {
		t.Fatalf("problems: %s", rec.Body)
	}
	get := func(ref string) Entity {
		t.Helper()
		rec := call(s, "GET", "/_kigumi/cap/catalog.v1/entities/"+strings.Replace(ref, ":", "/", 1), "", testToken)
		var e Entity
		if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &e) != nil {
			t.Fatalf("%s: %d %s", ref, rec.Code, rec.Body)
		}
		return e
	}
	for ref, want := range map[string][]string{
		"queue:default/q1":  {"documentedBy=documentation:default/d", "feeds=queue:default/q2", "ownedBy=group:default/dev"},
		"queue:default/q2":  {"fedBy=queue:default/q1", "ownedBy=group:default/secret"},
		"group:default/dev": {"ownerOf=queue:default/q1"},
	} {
		got := relationsOf(get(ref))
		slices.Sort(got)
		if !slices.Equal(got, want) {
			t.Errorf("%s: relations %v, want %v", ref, got, want)
		}
	}
	if e := get("queue:default/q1"); e.Spec["owner"] != "group:default/dev" {
		t.Errorf("spec.owner = %v, want the full ref", e.Spec["owner"])
	}
}

// An extra kind's ref fields are redacted as a built-in kind's: a user who
// may not read the owner sees neither the relation nor the ref in spec.
func TestExtraKindRefsRedacted(t *testing.T) {
	s, f := authzServer(t, queueCatalog, queueConfig(t))
	f.deny = denyRefs("group:default/secret")
	rec := userCall(s, "/_kigumi/cap/catalog.v1/entities/queue/default/q2")
	var e Entity
	if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &e) != nil {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if _, ok := e.Spec["owner"]; ok || strings.Contains(rec.Body.String(), "secret") {
		t.Errorf("the hidden owner shows: %s", rec.Body)
	}
	if e.Spec["size"] != float64(3) {
		t.Errorf("spec.size = %v, want it kept", e.Spec["size"])
	}
}

// The check operation checks an extra kind's entities against its schema
// and its refs against the catalog.
func TestCheckExtraKindSchemas(t *testing.T) {
	s, _ := authzServer(t, queueCatalog, queueConfig(t))
	_, out := checkCall(t, s, map[string]string{"a.yaml": "apiVersion: kigumi/v1\nkind: Queue\nmetadata: {name: q3}\nspec: {owner: dev, feeds: [q1, gone], size: big}\n"})
	var got []string
	for _, p := range out.Problems {
		got = append(got, p.Severity+": "+p.Message)
	}
	slices.Sort(got)
	if len(got) != 2 || !strings.HasPrefix(got[0], "error: spec.feeds of queue:default/q3 refers to missing entity queue:default/gone") || !strings.HasPrefix(got[1], "warning: spec.size:") {
		t.Errorf("problems %q", got)
	}
}

func TestExtraKindSchemasConfig(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "queue.yml", queueSchema)
	writeFile(t, dir, "bad/x.yml", "type: object\n")
	writeFile(t, dir, "other/feeds-tickets.yml", "x-kind: Feed\nproperties:\n  to: {x-default-kind: ticket, x-relation: feeds, x-inverse-relation: fedBy}\n")
	for name, tt := range map[string]struct{ cfg, want string }{
		"missing":         {`{"extraKindSchemas":[` + jsonString(filepath.Join(dir, "nope")) + `]}`, "no such file"},
		"no x-kind":       {`{"extraKindSchemas":[` + jsonString(filepath.Join(dir, "bad")) + `]}`, "no x-kind"},
		"kind not loaded": {`{"extraKindSchemas":[` + jsonString(filepath.Join(dir, "other")) + `]}`, `spec.to names kind "ticket"`},
		"two schemas":     {`{"extraKindSchemas":[` + jsonString(filepath.Join(dir, "queue.yml")) + `,` + jsonString(filepath.Join(dir, "queue.yml")) + `]}`, "kind Queue has two schemas"},
		"not a list":      {`{"extraKindSchemas":"x"}`, "invalid config"},
	} {
		if _, err := parseConfig([]byte(tt.cfg)); err == nil || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("%s: %v, want %q", name, err, tt.want)
		}
	}
	// A kind both listed and with a schema loads once, with the schema; the
	// kind it refers to may be listed.
	c, err := parseConfig([]byte(`{"extraKinds":["Queue","Ticket"],"extraKindSchemas":[` + jsonString(filepath.Join(dir, "queue.yml")) + `,` + jsonString(filepath.Join(dir, "other")) + `]}`))
	if err != nil || len(c.Kinds) != 3 || len(c.Kinds[0].Fields) != 2 {
		t.Fatalf("%v %+v", err, c)
	}
}

// listKinds names every kind the catalog loads, with its ref fields.
func TestListKinds(t *testing.T) {
	s, _ := newTestServer(t)
	if rec := call(s, "GET", "/_kigumi/cap/catalog.v1/kinds", "", testToken); rec.Code != 503 {
		t.Fatalf("before config: %d", rec.Code)
	}
	root := t.TempDir()
	writeFile(t, root, "all.yaml", queueCatalog)
	configure(t, s, root, queueConfig(t)+`,"extraKinds":["Ticket"]`)
	rec := call(s, "GET", "/_kigumi/cap/catalog.v1/kinds", "", testToken)
	var out struct{ Items []kindView }
	if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &out) != nil {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	byName := map[string]kindView{}
	var names []string
	for _, k := range out.Items {
		byName[k.Name] = k
		names = append(names, k.Name)
	}
	if len(names) != 11 || names[0] != "Component" || names[9] != "Queue" || names[10] != "Ticket" {
		t.Errorf("kinds %v", names)
	}
	if c := byName["Component"]; !c.BuiltIn || !c.Schema || !slices.ContainsFunc(c.RefFields, func(f refFieldView) bool {
		return f.Name == "owner" && f.DefaultKind == "group" && f.Relation == "ownedBy" && f.InverseRelation == "ownerOf"
	}) {
		t.Errorf("Component %+v", c)
	}
	if q := byName["Queue"]; q.BuiltIn || !q.Schema || len(q.RefFields) != 2 || !q.RefFields[1].List || q.RefFields[1].AllowedKinds != nil {
		t.Errorf("Queue %+v", q)
	}
	if tk := byName["Ticket"]; tk.Schema || len(tk.RefFields) != 0 || !strings.Contains(rec.Body.String(), `"refFields":[]`) {
		t.Errorf("Ticket %+v", tk)
	}
}

// getSchema answers the contract as the catalog applies it.
func TestGetSchema(t *testing.T) {
	s, _ := newTestServer(t)
	if rec := call(s, "GET", "/_kigumi/cap/catalog.v1/schema", "", testToken); rec.Code != 503 {
		t.Fatalf("before config: %d", rec.Code)
	}
	root := t.TempDir()
	writeFile(t, root, "all.yaml", queueCatalog)
	configure(t, s, root, queueConfig(t)+`,"extraKinds":["Ticket"]`)
	for q, want := range map[string]string{"": `"Queue":`, "?kind=queue": `"const": "Queue"`, "?kind=Component": `"const": "Component"`, "?kind=Ticket": `"const": "Ticket"`} {
		rec := call(s, "GET", "/_kigumi/cap/catalog.v1/schema"+q, "", testToken)
		var doc map[string]any
		if rec.Code != 200 || rec.Header().Get("Content-Type") != "application/schema+json" || json.Unmarshal(rec.Body.Bytes(), &doc) != nil || !strings.Contains(rec.Body.String(), want) {
			t.Errorf("%q: %d %s %.200s", q, rec.Code, rec.Header().Get("Content-Type"), rec.Body)
		}
	}
	rec := call(s, "GET", "/_kigumi/cap/catalog.v1/schema?kind=Widget", "", testToken)
	if rec.Code != 404 || !strings.Contains(rec.Body.String(), "unknown_kind") {
		t.Errorf("Widget: %d %s", rec.Code, rec.Body)
	}
}

// permission-rbac's RoleBinding subjects are ref fields with "*" as a
// literal: refs make relations, "*" stays as written.
func TestRoleBindingSubjects(t *testing.T) {
	doc := `apiVersion: kigumi/v1
kind: Group
metadata: {name: dev}
---
apiVersion: kigumi/v1
kind: RoleBinding
metadata: {name: b, namespace: kigumi-system}
spec: {role: viewer, subjects: [dev, "*"]}
`
	s, _ := authzServer(t, doc, `,"extraKindSchemas":[`+jsonString("../permission-rbac/schemas")+`]`)
	if rec := call(s, "GET", "/_kigumi/cap/catalog.v1/problems", "", testToken); strings.Contains(rec.Body.String(), "message") {
		t.Fatalf("problems: %s", rec.Body)
	}
	var b, g Entity
	json.Unmarshal(call(s, "GET", "/_kigumi/cap/catalog.v1/entities/rolebinding/kigumi-system/b", "", testToken).Body.Bytes(), &b)
	json.Unmarshal(call(s, "GET", "/_kigumi/cap/catalog.v1/entities/group/default/dev", "", testToken).Body.Bytes(), &g)
	if !slices.Equal(relationsOf(b), []string{"grantsTo=group:default/dev"}) || !slices.Equal(relationsOf(g), []string{"grantedBy=rolebinding:kigumi-system/b"}) {
		t.Errorf("relations %v / %v", relationsOf(b), relationsOf(g))
	}
	if !reflect.DeepEqual(b.Spec["subjects"], []any{"group:default/dev", "*"}) {
		t.Errorf("subjects %v", b.Spec["subjects"])
	}
	var kinds struct{ Items []kindView }
	json.Unmarshal(call(s, "GET", "/_kigumi/cap/catalog.v1/kinds", "", testToken).Body.Bytes(), &kinds)
	i := slices.IndexFunc(kinds.Items, func(k kindView) bool { return k.Name == "RoleBinding" })
	if i < 0 || len(kinds.Items[i].RefFields) != 1 || !slices.Equal(kinds.Items[i].RefFields[0].Literals, []string{"*"}) {
		t.Errorf("listKinds RoleBinding: %+v", kinds.Items)
	}
}
