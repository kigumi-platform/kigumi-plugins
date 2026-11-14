package main

import (
	"bytes"
	"context"
	"io"
	"os"
	"testing"

	"gopkg.in/yaml.v3"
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
	policy := &Resource{Type: "catalog-entity", Ref: "rolebinding.rbac.kigumi:kigumi-system/dev"}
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
	// Non-admins must not see (or open) this plugin; other plugins stay open.
	self := Check{Permission: "plugin.access", Resource: &Resource{Type: "plugin", Ref: "permission-rbac"}}
	other := Check{Permission: "plugin.access", Resource: &Resource{Type: "plugin", Ref: "catalog-fs"}}
	if got := ps.Decide(user, self, nil); got.Allow {
		t.Errorf("user opens the permission-rbac plugin: %+v", got)
	}
	if got := ps.Decide(user, other, nil); !got.Allow {
		t.Errorf("user cannot open catalog-fs: %+v", got)
	}
	if got := ps.Decide(admin, self, nil); !got.Allow {
		t.Errorf("admin cannot open the permission-rbac plugin: %+v", got)
	}
}

// The policy entities in catalog-source-fs's example catalog must convert cleanly
// through the catalog source and, together with the starter set, decide as
// their comments say.
func TestCatalogExampleLoads(t *testing.T) {
	data, err := os.ReadFile("../catalog-source-fs/examples/catalog/kigumi-system/policies.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var es []catalogEntity
	dec := yaml.NewDecoder(bytes.NewReader(data))
	for {
		var e catalogEntity
		if err := dec.Decode(&e); err == io.EOF {
			break
		} else if err != nil {
			t.Fatal(err)
		}
		es = append(es, e)
	}
	docs, probs := catalogDocuments(es)
	starter, err := os.ReadFile("examples/policies/starter.yaml")
	if err != nil {
		t.Fatal(err)
	}
	d, p := ParseDocuments("starter.yaml", starter)
	docs, probs = append(docs, d...), append(probs, p...)
	ps, p := Build(docs)
	if probs = append(probs, p...); len(probs) != 0 {
		t.Fatalf("problems: %v", probs)
	}

	alice := Identity{Sub: "user:default/alice", Groups: []string{"group:default/admins"}}
	bob := Identity{Sub: "user:default/bob", Groups: []string{"group:default/dev"}}
	ledger := &Resource{Type: "catalog-entity", Ref: "component:default/ledger", Attributes: map[string]any{
		"metadata": map[string]any{"name": "ledger", "labels": map[string]any{"tier": "restricted"}},
	}}
	payments := &Resource{Type: "catalog-entity", Ref: "component:default/payments", Attributes: map[string]any{
		"metadata": map[string]any{"name": "payments", "access": []any{
			map[string]any{"role": "payments-maintainer", "permissions": []any{"catalog.entity.update"}},
		}},
	}}
	update := []string{"catalog.entity.update"}
	cases := []struct {
		name   string
		id     Identity
		check  Check
		grants []string
		allow  bool
	}{
		{"admin reads restricted", alice, Check{"catalog.entity.read", ledger}, nil, true},
		{"dev reads restricted", bob, Check{"catalog.entity.read", ledger}, nil, false},
		{"dev reads unlabelled", bob, Check{"catalog.entity.read", payments}, nil, true},
		{"dev updates through metadata.access", bob, Check{"catalog.entity.update", payments}, update, true},
		{"grant outside allowedPermissions", bob, Check{"catalog.entity.update", payments}, nil, false},
		{"anyone makes API tokens", bob, Check{"auth-token.create", nil}, nil, true},
		{"anyone makes their service accounts' tokens", bob, Check{"auth-token.service-accounts.tokens", nil}, nil, true},
	}
	for _, tc := range cases {
		if got := ps.Decide(tc.id, tc.check, tc.grants); got.Allow != tc.allow {
			t.Errorf("%s: %+v, want allow=%v", tc.name, got, tc.allow)
		}
	}
}

// The demo's guest policies, on top of the starter set: guests may open the
// home page and sign in, nothing else; signed-in users are unaffected.
func TestDemoGuestPolicies(t *testing.T) {
	var docs []any
	var probs []Problem
	for _, f := range []string{"examples/policies/starter.yaml", "../examples/demo/policies/guests.yaml", "../examples/demo/policies/problems.yaml"} {
		data, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		d, p := ParseDocuments(f, data)
		docs, probs = append(docs, d...), append(probs, p...)
	}
	ps, p := Build(docs)
	if probs = append(probs, p...); len(probs) != 0 {
		t.Fatalf("problems: %v", probs)
	}
	guest := Identity{Sub: "user:default/guest", Groups: []string{"group:default/guest"}, Guest: true}
	bob := Identity{Sub: "user:default/bob", Groups: []string{"group:default/dev"}}
	entity := func(ref string) Check {
		return Check{Permission: "catalog.entity.read", Resource: &Resource{Type: "catalog-entity", Ref: ref}}
	}
	plugin := func(name string) Check {
		return Check{Permission: "plugin.access", Resource: &Resource{Type: "plugin", Ref: name}}
	}
	cases := []struct {
		name  string
		id    Identity
		check Check
		allow bool
	}{
		{"guest reads a component", guest, entity("component:default/payments"), false},
		{"guest reads an API", guest, entity("api:default/payments-api"), false},
		{"guest reads a resource", guest, entity("resource:default/payments-db"), false},
		{"guest reads a user", guest, entity("user:default/alice"), false},
		{"guest reads problems", guest, Check{Permission: "catalog.problems.read"}, false},
		{"guest opens the catalog", guest, plugin("catalog"), false},
		{"guest opens the API docs", guest, plugin("api-docs"), true}, // kigumi's own docs and APIs
		{"guest opens the docs", guest, plugin("docs"), true},
		{"guest reads kigumi's docs", guest, entity("documentation:kigumi-system/kigumi"), true},
		{"guest reads a team's docs", guest, entity("documentation:default/receipts-runbook"), false},
		{"guest reads another kigumi-system entity", guest, entity("component:kigumi-system/x"), false},
		{"guest opens the workflows", guest, plugin("workflows"), false},
		{"guest opens permission-rbac", guest, plugin("permission-rbac"), false},
		{"guest opens the home page", guest, plugin("ui-shell"), true},
		{"guest opens a sign-in plugin", guest, plugin("auth-basic"), true},
		{"dev opens the catalog", bob, plugin("catalog"), true},
		{"dev reads a resource", bob, entity("resource:default/payments-db"), true},
		{"dev reads a user", bob, entity("user:default/alice"), true},
		{"dev reads problems", bob, Check{Permission: "catalog.problems.read"}, true},
	}
	for _, tc := range cases {
		if got := ps.Decide(tc.id, tc.check, nil); got.Allow != tc.allow {
			t.Errorf("%s: %+v, want allow=%v", tc.name, got, tc.allow)
		}
	}
}
