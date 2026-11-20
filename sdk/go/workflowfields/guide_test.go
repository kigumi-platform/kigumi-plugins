package workflowfields

import (
	"testing"

	"gopkg.in/yaml.v3"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/internal/guide"
	catalogspec "kigumi.sadman.xyz/kigumi/spec/catalog"
)

const guidePath = "../../../guides/pickers.md"

// The Workflow guides/pickers.md shows is a valid Workflow of the catalog's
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
	if len(fields) != 2 || fields["ENVIRONMENT"].Requires != "workflow.field.use" || fields["NOTIFY"].Requires != "" {
		t.Errorf("the fields are %+v", fields)
	}
}
