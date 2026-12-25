package workflowfields

import (
	"context"
	"reflect"
	"testing"

	"gopkg.in/yaml.v3"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/entitytemplate"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/internal/guide"
	catalogspec "kigumi.sadman.xyz/kigumi/spec/catalog"
)

const guidePath = "../../../guides/workflow-fields.md"

// The Workflow guides/workflow-fields.md shows is a valid Workflow of the catalog's
// contract, and its entity fields are what the guide says: one environment,
// and up to five users and groups.
func TestGuideWorkflow(t *testing.T) {
	blocks, err := guide.Read(guidePath)
	if err != nil {
		t.Fatal(err)
	}
	var mine []guide.Block
	for _, b := range guide.For(blocks, "sdk/go/workflowfields") {
		if b.Arg == "" {
			mine = append(mine, b)
		}
	}
	if len(mine) != 1 || mine[0].Lang != "yaml" {
		t.Fatalf("%d blocks marked for this package, want its one yaml", len(mine))
	}
	var doc map[string]any
	if err := yaml.Unmarshal([]byte(mine[0].Text), &doc); err != nil {
		t.Fatal(err)
	}
	set, err := catalogspec.NewKindSet()
	if err != nil {
		t.Fatal(err)
	}
	sch, err := set.Compile()
	if err != nil {
		t.Fatal(err)
	}
	if doc["kind"] != "Workflow" {
		t.Fatalf("kind %v", doc["kind"])
	}
	if probs := sch.Validate(doc); len(probs) > 0 {
		t.Errorf("not a valid Workflow: %v", probs)
	}
	fields, err := Parse(doc["spec"].(map[string]any))
	if err != nil {
		t.Fatal(err)
	}
	env, svc, notify := fields["ENVIRONMENT"], fields["SERVICE"], fields["NOTIFY"]
	switch {
	case len(fields) != 3,
		env.Multiple || env.MaxItems != 1 || len(env.Match.Tiers) != 2,
		svc.Multiple || len(svc.Match.Owners) != 1 || svc.Match.Problems != "no-errors",
		!notify.Multiple || notify.MaxItems != 5 || len(notify.Match.Kinds) != 2 || len(notify.Match.Not) != 1:
		t.Errorf("the fields are %+v", fields)
	}
}

// The Workflow the guide shows for requires is a valid Workflow of the
// catalog's contract, and what it says is what the package reads: a field with
// the permission and a field without, which has none.
func TestGuideRequires(t *testing.T) {
	blocks, err := guide.Read(guidePath)
	if err != nil {
		t.Fatal(err)
	}
	var mine []guide.Block
	for _, b := range guide.For(blocks, "sdk/go/workflowfields") {
		if b.Arg == "requires" {
			mine = append(mine, b)
		}
	}
	if len(mine) != 1 || mine[0].Lang != "yaml" {
		t.Fatalf("%d blocks marked requires, want the one yaml", len(mine))
	}
	var doc map[string]any
	if err := yaml.Unmarshal([]byte(mine[0].Text), &doc); err != nil {
		t.Fatal(err)
	}
	set, err := catalogspec.NewKindSet()
	if err != nil {
		t.Fatal(err)
	}
	sch, err := set.Compile()
	if err != nil {
		t.Fatal(err)
	}
	if probs := sch.Validate(doc); len(probs) > 0 {
		t.Errorf("not a valid Workflow: %v", probs)
	}
	fields, err := Parse(doc["spec"].(map[string]any))
	if err != nil {
		t.Fatal(err)
	}
	if len(fields) != 2 || fields["ENVIRONMENT"].Requires != "workflows.field.use" || fields["NOTIFY"].Requires != "" {
		t.Errorf("the fields are %+v", fields)
	}
}

// The Workflow the guide shows for where is a valid Workflow of the catalog's
// contract, and the package reads it as the guide says: SERVICE depends on
// TEAM, and filled in for a system and a team it selects that team's services
// of that system; with no team it waits. ENVIRONMENT reads SERVICE's entity:
// the Environment its spec.environment names, and it waits for one.
func TestGuideWhere(t *testing.T) {
	blocks, err := guide.Read(guidePath)
	if err != nil {
		t.Fatal(err)
	}
	var mine []guide.Block
	for _, b := range guide.For(blocks, "sdk/go/workflowfields") {
		if b.Arg == "where" {
			mine = append(mine, b)
		}
	}
	if len(mine) != 1 || mine[0].Lang != "yaml" {
		t.Fatalf("%d blocks marked where, want the one yaml", len(mine))
	}
	var doc map[string]any
	if err := yaml.Unmarshal([]byte(mine[0].Text), &doc); err != nil {
		t.Fatal(err)
	}
	set, err := catalogspec.NewKindSet()
	if err != nil {
		t.Fatal(err)
	}
	sch, err := set.Compile()
	if err != nil {
		t.Fatal(err)
	}
	if probs := sch.Validate(doc); len(probs) > 0 {
		t.Errorf("not a valid Workflow: %v", probs)
	}
	fields, err := Parse(doc["spec"].(map[string]any))
	if err != nil {
		t.Fatal(err)
	}
	svc := fields["SERVICE"]
	if len(fields) != 3 || fields["TEAM"].Where != nil || !reflect.DeepEqual(svc.DependsOn(), []string{"TEAM"}) || !reflect.DeepEqual(fields["ENVIRONMENT"].Reads(), []string{"SERVICE"}) {
		t.Fatalf("the fields are %+v", fields)
	}
	sys := &entitytemplate.Entity{Kind: "System"}
	sys.Metadata.Name = "billing"
	m, waiting, err := svc.Selector(sys, map[string]string{"TEAM": "group:default/dev"}, nil)
	if err != nil || len(waiting) > 0 || !reflect.DeepEqual(m.Owners, []string{"group:default/dev"}) || !reflect.DeepEqual(m.Systems, []string{"billing"}) || !reflect.DeepEqual(m.Kinds, []string{"component"}) {
		t.Errorf("filled: %+v %v %v", m, waiting, err)
	}
	if _, waiting, _ := svc.Selector(sys, nil, nil); !reflect.DeepEqual(waiting, []string{"TEAM"}) {
		t.Errorf("no team waits on %v", waiting)
	}
	env := fields["ENVIRONMENT"]
	pay := &entitytemplate.Entity{Kind: "Component", Spec: map[string]any{"environment": "kigumi-system/dev"}}
	m, waiting, err = env.Selector(sys, nil, map[string]*entitytemplate.Entity{"SERVICE": pay})
	if err != nil || len(waiting) > 0 || !reflect.DeepEqual(m.Names, []string{"dev"}) || !reflect.DeepEqual(m.Namespaces, []string{"kigumi-system"}) {
		t.Errorf("environment filled: %+v %v %v", m, waiting, err)
	}
	if _, waiting, _ := env.Selector(sys, nil, nil); !reflect.DeepEqual(waiting, []string{"SERVICE"}) {
		t.Errorf("no service waits on %v", waiting)
	}
}

// The Workflow the guide shows for filter is a valid Workflow of the
// catalog's contract, and the field takes what its filter says, as the
// catalog is asked: a service that depends on something.
func TestGuideFilter(t *testing.T) {
	blocks, err := guide.Read(guidePath)
	if err != nil {
		t.Fatal(err)
	}
	var mine []guide.Block
	for _, b := range guide.For(blocks, "sdk/go/workflowfields") {
		if b.Arg == "filter" {
			mine = append(mine, b)
		}
	}
	if len(mine) != 1 || mine[0].Lang != "yaml" {
		t.Fatalf("%d blocks marked filter, want the one yaml", len(mine))
	}
	var doc map[string]any
	if err := yaml.Unmarshal([]byte(mine[0].Text), &doc); err != nil {
		t.Fatal(err)
	}
	set, err := catalogspec.NewKindSet()
	if err != nil {
		t.Fatal(err)
	}
	sch, err := set.Compile()
	if err != nil {
		t.Fatal(err)
	}
	if probs := sch.Validate(doc); len(probs) > 0 {
		t.Errorf("not a valid Workflow: %v", probs)
	}
	fields, err := Parse(doc["spec"].(map[string]any))
	if err != nil {
		t.Fatal(err)
	}
	svc := fields["SERVICE"]
	if len(fields) != 1 || svc.Match.Filter == "" {
		t.Fatalf("the fields are %+v", fields)
	}
	cat := newCatalog(t)
	cat.entities["component:default/api"] = `{"apiVersion":"kigumi/v1","kind":"Component","metadata":{"name":"api"},"spec":{"type":"service"},"relations":[{"type":"dependsOn","targetRef":"resource:default/db"}]}`
	ctx := context.Background()
	for ref, want := range map[string]bool{"component:default/api": true, "component:team-b/api": false, "component:default/web": false} {
		_, ok, err := svc.Find(ctx, cat, "alice", ref, svc.Match)
		if err != nil || ok != want {
			t.Errorf("%s: %v %v, want %v", ref, ok, err, want)
		}
	}
	if q := cat.queries[0].Selector; q.Filter != svc.Match.Filter {
		t.Errorf("the catalog was asked %q, not the field's filter", q.Filter)
	}
}

// The Workflow the guide shows for picker fields is a valid Workflow of the
// catalog's contract, and its picker fields are what the guide says: a
// named picker taking up to three, and a picker whose parameter comes from
// the entity and that depends on the first.
func TestGuidePickers(t *testing.T) {
	blocks, err := guide.Read(guidePath)
	if err != nil {
		t.Fatal(err)
	}
	var mine []guide.Block
	for _, b := range guide.For(blocks, "sdk/go/workflowfields") {
		if b.Arg == "pickers" {
			mine = append(mine, b)
		}
	}
	if len(mine) != 1 || mine[0].Lang != "yaml" {
		t.Fatalf("%d blocks marked for picker fields, want one yaml", len(mine))
	}
	var doc map[string]any
	if err := yaml.Unmarshal([]byte(mine[0].Text), &doc); err != nil {
		t.Fatal(err)
	}
	set, err := catalogspec.NewKindSet()
	if err != nil {
		t.Fatal(err)
	}
	sch, err := set.Compile()
	if err != nil {
		t.Fatal(err)
	}
	if probs := sch.Validate(doc); len(probs) > 0 {
		t.Errorf("not a valid Workflow: %v", probs)
	}
	spec := doc["spec"].(map[string]any)
	if entities, err := Parse(spec); err != nil || len(entities) != 0 {
		t.Fatalf("entity fields %v, err %v", entities, err)
	}
	fields, err := ParsePickers(spec)
	if err != nil {
		t.Fatal(err)
	}
	region, size := fields["REGION"], fields["SIZE"]
	target := &entitytemplate.Entity{}
	target.Spec = map[string]any{"lifecycle": "production"}
	params, missing := size.Fill(target)
	switch {
	case len(fields) != 2,
		region.Named != "region" || !region.Multiple || region.MaxItems != 3,
		size.Source != "picker-static/sizes" || missing != "" || params.Get("lifecycle") != "production" || !reflect.DeepEqual(size.Depends, []string{"REGION"}):
		t.Errorf("the fields are %+v", fields)
	}
}
