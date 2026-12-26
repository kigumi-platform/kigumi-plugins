package main

import (
	"encoding/json"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	catalogspec "kigumi.sadman.xyz/kigumi/spec/catalog"
)

const queueSchema = `x-kigumi-kind: Queue
x-kigumi-api-version: queues.acme.com/v1
type: object
properties:
  owner:
    $ref: "https://kigumi.sadman.xyz/schemas/catalog/entity.yml#/$defs/ref"
    x-kigumi-default-kind: group
    x-kigumi-allowed-kinds: [group, user]
    x-kigumi-relation: ownedBy
    x-kigumi-inverse-relation: ownerOf
  feeds:
    $ref: "https://kigumi.sadman.xyz/schemas/catalog/entity.yml#/$defs/refs"
    x-kigumi-default-kind: queue
    x-kigumi-relation: feeds
    x-kigumi-inverse-relation: fedBy
  size: { type: integer }
  consumers:
    type: array
    items:
      type: object
      properties:
        by:
          $ref: "https://kigumi.sadman.xyz/schemas/catalog/entity.yml#/$defs/ref"
          x-kigumi-default-kind: group
          x-kigumi-relation: consumedBy
          x-kigumi-inverse-relation: consumes
`

const queueCatalog = `apiVersion: kigumi/v1
kind: Group
metadata: {name: dev}
---
apiVersion: kigumi/v1
kind: Group
metadata: {name: secret}
---
apiVersion: queues.acme.com/v1
kind: Queue
metadata: {name: q1}
spec: {owner: dev, feeds: [q2]}
---
apiVersion: queues.acme.com/v1
kind: Queue
metadata: {name: q2}
spec: {owner: secret, size: 3, consumers: [{by: dev}, {by: secret}]}
---
apiVersion: kigumi/v1
kind: Documentation
metadata: {name: d}
spec: {source: "fs:docs/d", documents: [queue:q1]}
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

// A kind from extraKindSchemas loads, its entities answer to refs with the
// group, and its ref fields make relations both ways, as a built-in kind's
// do.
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
		"queue.queues.acme.com:default/q1": {"documentedBy=documentation:default/d", "feeds=queue.queues.acme.com:default/q2", "ownedBy=group:default/dev"},
		"queue.queues.acme.com:default/q2": {"consumedBy=group:default/dev", "consumedBy=group:default/secret", "fedBy=queue.queues.acme.com:default/q1", "ownedBy=group:default/secret"},
		"group:default/dev":                {"consumes=queue.queues.acme.com:default/q2", "ownerOf=queue.queues.acme.com:default/q1"},
	} {
		got := relationsOf(get(ref))
		slices.Sort(got)
		if !slices.Equal(got, want) {
			t.Errorf("%s: relations %v, want %v", ref, got, want)
		}
	}
	if e := get("queue.queues.acme.com:default/q1"); e.Spec["owner"] != "group:default/dev" {
		t.Errorf("spec.owner = %v, want the full ref", e.Spec["owner"])
	}
	// The path may name the kind without its group while one group has it.
	if e := get("queue:default/q1"); e.Metadata.Name != "q1" {
		t.Errorf("by bare kind: %+v", e)
	}
	for q, want := range map[string]int{"queue": 2, "Queue": 2, "queue.queues.acme.com": 2, "component": 0} {
		rec := call(s, "GET", "/_kigumi/cap/catalog.v1/entities?kind="+q, "", testToken)
		var l struct{ Total int }
		if json.Unmarshal(rec.Body.Bytes(), &l) != nil || l.Total != want {
			t.Errorf("kind=%s: %s", q, rec.Body)
		}
	}
	if rec := call(s, "GET", "/_kigumi/cap/catalog.v1/entities?kind=Widget", "", testToken); rec.Code != 400 || !strings.Contains(rec.Body.String(), `unknown kind \"Widget\"`) {
		t.Errorf("kind=Widget: %d %s", rec.Code, rec.Body)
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
	// Ref fields at depth too: each item keeps the refs the user may read.
	if c, _ := json.Marshal(e.Spec["consumers"]); string(c) != `[{"by":"group:default/dev"},{}]` {
		t.Errorf("spec.consumers = %s", c)
	}
	if !slices.Contains(e.Relations, Relation{"consumedBy", "group:default/dev"}) {
		t.Errorf("relations %v", e.Relations)
	}
	rec = userCall(s, "/_kigumi/cap/catalog.v1/entities/group/default/dev")
	if !strings.Contains(rec.Body.String(), `{"type":"consumes","targetRef":"queue.queues.acme.com:default/q2"}`) {
		t.Errorf("the inverse relation of a ref at depth: %s", rec.Body)
	}
}

// The check operation checks an extra kind's entities against its schema
// and its refs against the catalog.
func TestCheckExtraKindSchemas(t *testing.T) {
	s, _ := authzServer(t, queueCatalog, queueConfig(t))
	_, out := checkCall(t, s, map[string]string{"a.yaml": "apiVersion: queues.acme.com/v1\nkind: Queue\nmetadata: {name: q3}\nspec: {owner: dev, feeds: [q1, gone], size: big}\n"})
	var got []string
	for _, p := range out.Problems {
		got = append(got, p.Severity+": "+p.Message)
	}
	slices.Sort(got)
	if len(got) != 2 || !strings.HasPrefix(got[0], "error: spec.feeds of queue.queues.acme.com:default/q3 refers to missing entity queue.queues.acme.com:default/gone") || !strings.HasPrefix(got[1], "warning: spec.size:") {
		t.Errorf("problems %q", got)
	}
}

func TestExtraKindSchemasConfig(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "queue.yml", queueSchema)
	writeFile(t, dir, "bad/x.yml", "type: object\n")
	writeFile(t, dir, "nogroup/x.yml", "x-kigumi-kind: Feed\ntype: object\n")
	writeFile(t, dir, "other/feeds-tickets.yml", "x-kigumi-kind: Feed\nx-kigumi-api-version: feeds.acme.com/v1\nproperties:\n  to: {x-kigumi-default-kind: ticket, x-kigumi-relation: feeds, x-kigumi-inverse-relation: fedBy}\n")
	writeFile(t, dir, "tickets/ticket.yml", "x-kigumi-kind: Ticket\nx-kigumi-api-version: tickets.acme.com/v1\ntype: object\n")
	for name, tt := range map[string]struct{ cfg, want string }{
		"missing":          {`{"extraKindSchemas":[` + jsonString(filepath.Join(dir, "nope")) + `]}`, "no such file"},
		"no x-kigumi-kind": {`{"extraKindSchemas":[` + jsonString(filepath.Join(dir, "bad")) + `]}`, "no x-kigumi-kind"},
		"no group":         {`{"extraKindSchemas":[` + jsonString(filepath.Join(dir, "nogroup")) + `]}`, "x-kigumi-api-version"},
		"kind not loaded":  {`{"extraKindSchemas":[` + jsonString(filepath.Join(dir, "other")) + `]}`, `unknown kind "ticket"`},
		"two schemas":      {`{"extraKindSchemas":[` + jsonString(filepath.Join(dir, "queue.yml")) + `,` + jsonString(filepath.Join(dir, "queue.yml")) + `]}`, "two schemas for Queue queues.acme.com/v1"},
		"not a list":       {`{"extraKindSchemas":"x"}`, "invalid config"},
		"extraKinds gone":  {`{"extraKinds":["Queue"]}`, "invalid config"},
	} {
		if _, err := parseConfig([]byte(tt.cfg)); err == nil || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("%s: %v, want %q", name, err, tt.want)
		}
	}
	// A kind's ref field may name another group's kind, loaded as well.
	c, err := parseConfig([]byte(`{"extraKindSchemas":[` + jsonString(filepath.Join(dir, "queue.yml")) + `,` + jsonString(filepath.Join(dir, "other")) + `,` + jsonString(filepath.Join(dir, "tickets")) + `]}`))
	if err != nil || len(c.Kinds.Extra()) != 3 {
		t.Fatalf("%v %+v", err, c)
	}
	if f := c.Kinds.Fields("feeds.acme.com/v1", "Feed"); len(f) != 1 || f[0].DefaultKind != "ticket.tickets.acme.com" {
		t.Errorf("Feed fields %+v", f)
	}
	if k := c.Kinds.Extra()[0]; k.Source != filepath.Join(dir, "queue.yml") {
		t.Errorf("source %q", k.Source)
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
	configure(t, s, root, queueConfig(t))
	rec := call(s, "GET", "/_kigumi/cap/catalog.v1/kinds", "", testToken)
	var out struct{ Items []kindView }
	if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &out) != nil {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	byRef := map[string]kindView{}
	var refs []string
	for _, k := range out.Items {
		byRef[k.Ref] = k
		refs = append(refs, k.Ref)
	}
	if n := len(catalogspec.Kinds) + 1; len(refs) != n || refs[0] != "component" || refs[n-1] != "queue.queues.acme.com" {
		t.Errorf("kinds %v", refs)
	}
	c := byRef["component"]
	if !c.BuiltIn || c.Name != "Component" || c.Group != "kigumi" || len(c.Versions) != 3 || c.Versions[0].APIVersion != "kigumi/v1" ||
		!slices.ContainsFunc(c.Versions[0].RefFields, func(f refFieldView) bool {
			return f.Name == "owner" && f.DefaultKind == "group" && f.Relation == "ownedBy" && f.InverseRelation == "ownerOf"
		}) {
		t.Errorf("Component %+v", c)
	}
	if r := byRef["repository"].Versions[0].SecretRefs; !slices.Equal(r, []string{"credentials.read", "credentials.write", "credentials.webhook"}) {
		t.Errorf("Repository's secretRefs %q", r)
	}
	if r := byRef["component"].Versions[0].SecretRefs; r != nil {
		t.Errorf("Component's secretRefs %q", r)
	}
	q := byRef["queue.queues.acme.com"]
	if q.BuiltIn || q.Name != "Queue" || q.Group != "queues.acme.com" || len(q.Versions) != 1 || q.Versions[0].APIVersion != "queues.acme.com/v1" {
		t.Fatalf("Queue %+v", q)
	}
	if f := q.Versions[0].RefFields; len(f) != 3 || !f[1].List || f[1].AllowedKinds != nil || f[1].DefaultKind != "queue.queues.acme.com" || f[2].Name != "consumers[].by" || f[2].List {
		t.Errorf("Queue fields %+v", f)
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
	configure(t, s, root, queueConfig(t))
	for q, want := range map[string]string{"": `queues.acme.com/v1`, "?kind=queue": `"const": "Queue"`, "?kind=queue.queues.acme.com": `"const": "Queue"`, "?kind=Component": `"const": "Component"`} {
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
apiVersion: rbac.kigumi/v1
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
	if !slices.Equal(relationsOf(b), []string{"grantsTo=group:default/dev"}) || !slices.Equal(relationsOf(g), []string{"grantedBy=rolebinding.rbac.kigumi:kigumi-system/b"}) {
		t.Errorf("relations %v / %v", relationsOf(b), relationsOf(g))
	}
	if !reflect.DeepEqual(b.Spec["subjects"], []any{"group:default/dev", "*"}) {
		t.Errorf("subjects %v", b.Spec["subjects"])
	}
	var kinds struct{ Items []kindView }
	json.Unmarshal(call(s, "GET", "/_kigumi/cap/catalog.v1/kinds", "", testToken).Body.Bytes(), &kinds)
	i := slices.IndexFunc(kinds.Items, func(k kindView) bool { return k.Ref == "rolebinding.rbac.kigumi" })
	if i < 0 || len(kinds.Items[i].Versions) != 1 || len(kinds.Items[i].Versions[0].RefFields) != 1 || !slices.Equal(kinds.Items[i].Versions[0].RefFields[0].Literals, []string{"*"}) {
		t.Errorf("listKinds RoleBinding: %+v", kinds.Items)
	}
}

// Two groups may each have a Queue: both load, refs and the kind filter
// need the group, and a bare kind name stays ambiguous rather than picking
// one.
func TestKindGroups(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "acme/queue.yml", queueSchema)
	writeFile(t, dir, "other/queue.yml", "x-kigumi-kind: Queue\nx-kigumi-api-version: queues.other.org/v1\ntype: object\n")
	doc := queueCatalog + `---
apiVersion: queues.other.org/v1
kind: Queue
metadata: {name: q1}
spec: {}
`
	s, _ := authzServer(t, doc, `,"extraKindSchemas":[`+jsonString(dir)+`]`)
	// The Documentation, of the built-in group, names queue:q1: ambiguous.
	if rec := call(s, "GET", "/_kigumi/cap/catalog.v1/problems", "", testToken); strings.Count(rec.Body.String(), "message") != 1 ||
		!strings.Contains(rec.Body.String(), `kind \"queue\" is in 2 groups: write queue.queues.acme.com or queue.queues.other.org`) {
		t.Fatalf("problems: %s", rec.Body)
	}
	for path, want := range map[string]int{
		"entities/queue.queues.acme.com/default/q1":  200,
		"entities/queue.queues.other.org/default/q1": 200,
		"entities/queue/default/q1":                  404,
		"entities?kind=queue.queues.other.org":       200,
		"entities?kind=queue":                        400,
		"schema?kind=queue":                          404,
	} {
		if rec := call(s, "GET", "/_kigumi/cap/catalog.v1/"+path, "", testToken); rec.Code != want {
			t.Errorf("%s: %d %s", path, rec.Code, rec.Body)
		}
	}
	// A file of acme's group means acme's Queue without naming the group.
	var d Entity
	json.Unmarshal(call(s, "GET", "/_kigumi/cap/catalog.v1/entities/queue.queues.acme.com/default/q1", "", testToken).Body.Bytes(), &d)
	if !slices.Contains(relationsOf(d), "feeds=queue.queues.acme.com:default/q2") {
		t.Errorf("acme q1 relations %v", relationsOf(d))
	}
	body := get(s, "/catalog/").Body.String()
	for _, want := range []string{`<option value="queue.queues.acme.com">Queue (queues.acme.com) (2)</option>`, `<option value="queue.queues.other.org">Queue (queues.other.org) (1)</option>`} {
		if !strings.Contains(body, want) {
			t.Errorf("list missing %q", want)
		}
	}
}
