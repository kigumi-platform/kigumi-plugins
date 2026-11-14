package main

import (
	"encoding/json"
	"path/filepath"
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
