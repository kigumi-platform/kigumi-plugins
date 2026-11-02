package main

import (
	"context"
	"testing"
)

// The starter policy set in examples/policies must load cleanly and behave as
// the README says.
func TestExamplesLoad(t *testing.T) {
	l := newLoader("examples/policies")
	l.Reload(context.Background())
	if probs := l.Problems(); len(probs) != 0 {
		t.Fatalf("problems: %v", probs)
	}
	ps := l.Current()
	if ps == nil {
		t.Fatal("no snapshot")
	}
	admin := Identity{Sub: "user:default/root", Groups: []string{"group:default/admins"}}
	user := Identity{Sub: "user:default/bob"}
	cases := []struct {
		id    Identity
		perm  string
		allow bool
	}{
		{admin, "anything.goes", true},
		{admin, "permission.policy.read", true},
		{user, "plugin.access", true},
		{user, "catalog.entity.read", true},
		{user, "catalog.entity.update", false},
		{user, "permission.policy.read", false},
	}
	policy := &Resource{Type: "catalog-entity", Ref: "rolebinding:kigumi-system/dev"}
	if got := ps.Decide(user, Check{Permission: "catalog.entity.read", Resource: policy}, nil); got.Allow {
		t.Errorf("user reads a rolebinding entity: %+v", got)
	}
	if got := ps.Decide(admin, Check{Permission: "catalog.entity.read", Resource: policy}, nil); !got.Allow {
		t.Errorf("admin cannot read a rolebinding entity: %+v", got)
	}
	for _, tc := range cases {
		if got := ps.Decide(tc.id, Check{Permission: tc.perm}, nil); got.Allow != tc.allow {
			t.Errorf("%s %s = %+v, want allow=%v", tc.id.Sub, tc.perm, got, tc.allow)
		}
	}
}
