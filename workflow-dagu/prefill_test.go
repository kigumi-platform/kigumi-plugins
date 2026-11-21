package main

import (
	"testing"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/workflowfields"
)

// A prefilled entity field holds the run to the same entities, however
// their refs are written; any other field to the same text.
func TestSamePrefill(t *testing.T) {
	fields, err := workflowfields.Parse(map[string]any{"fields": map[string]any{
		"SERVICE": map[string]any{"entity": map[string]any{"kinds": []any{"component"}}},
		"NOTIFY":  map[string]any{"entity": map[string]any{"kinds": []any{"user", "group"}}, "multiple": true},
	}})
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name, got, want string
		same            bool
	}{
		{"SERVICE", "receipts-dev", "component:default/receipts-dev", true},
		{"SERVICE", "default/receipts-dev", "component:default/receipts-dev", true},
		{"SERVICE", "Component:default/receipts-dev", "component:default/receipts-dev", true},
		{"SERVICE", "receipts", "component:default/receipts-dev", false},
		{"SERVICE", "group:default/receipts-dev", "component:default/receipts-dev", false},
		{"SERVICE", "not a ref!", "component:default/receipts-dev", false},
		{"NOTIFY", "bob, group:default/dev", "group:default/dev,user:default/bob", true},
		{"NOTIFY", "group:default/dev, bob", "user:default/bob,group:default/dev", true},
		{"NOTIFY", "bob", "user:default/bob,group:default/dev", false},
		{"REASON", "receipts-dev", "component:default/receipts-dev", false},
		{"REASON", "x", "x", true},
	} {
		if got := samePrefill(fields, c.name, c.got, c.want); got != c.same {
			t.Errorf("%s %q against %q: same = %v, want %v", c.name, c.got, c.want, got, c.same)
		}
	}
}
