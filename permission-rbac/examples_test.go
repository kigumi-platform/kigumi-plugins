package main

import (
	"bytes"
	"context"
	"io"
	"os"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

// examplesLoader loads dirs with the example catalog's groups: engineering
// above admins and dev.
func examplesLoader(t *testing.T, dirs ...string) *PolicySet {
	t.Helper()
	f := newFakeCatalog(t)
	f.set(groupEnt("default", "engineering"), groupEnt("default", "admins", "group:default/engineering"),
		groupEnt("default", "dev", "group:default/engineering"))
	l := newLoader(dirs...)
	l.core = f.client()
	l.Reload(context.Background())
	if probs := l.Problems(); len(probs) != 0 {
		t.Fatalf("problems: %v", probs)
	}
	if l.Current() == nil {
		t.Fatal("no snapshot")
	}
	return l.Current()
}

// entityCheck is a check of permission on a catalog entity with metadata md
// and spec.
func entityCheck(permission, ref string, md, spec map[string]any) Check {
	return Check{Permission: permission, Resource: &Resource{Type: "catalog-entity", Ref: ref,
		Attributes: map[string]any{"metadata": md, "spec": spec}}}
}

// The starter policy set in examples/policies must load cleanly and behave as
// its comments say: closed, with the directory, owners and departments
// reading, and the rest found only; with examples/policies-open as well,
// everyone reads.
func TestExamplesLoad(t *testing.T) {
	closed := examplesLoader(t, "examples/policies")
	open := examplesLoader(t, "examples/policies", "examples/policies-open")
	admin := Identity{Sub: "user:default/root", Groups: []string{"group:default/admins"}}
	dev := Identity{Sub: "user:default/bob", Groups: []string{"group:default/dev"}}
	eng := Identity{Sub: "user:default/head", Groups: []string{"group:default/engineering"}}
	bot := Identity{Sub: "serviceaccount:default/bot", Groups: []string{"group:default/dev"}}
	owned := func(permission, name, owner string) Check {
		return entityCheck(permission, "component:default/"+name, map[string]any{"name": name}, map[string]any{"owner": owner})
	}
	shared := entityCheck("catalog.entity.read", "api:default/shared", map[string]any{"name": "shared",
		"access": []any{map[string]any{"role": "everyone", "permissions": []any{"catalog.entity.read"}}}}, map[string]any{"owner": "group:default/admins"})
	policyFor := func(group string) Check {
		return entityCheck("catalog.entity.read", "notificationpolicy.notify.kigumi:default/"+group, map[string]any{}, map[string]any{"group": "group:default/" + group})
	}
	ref := func(permission, ref string) Check {
		return Check{Permission: permission, Resource: &Resource{Type: "catalog-entity", Ref: ref, Attributes: map[string]any{}}}
	}
	read, discover := "catalog.entity.read", "catalog.entity.discover"
	reads := []string{"catalog.entity.read"}
	cases := []struct {
		name   string
		id     Identity
		check  Check
		grants []string
		closed bool
		open   bool
	}{
		{"admin anything", admin, Check{Permission: "anything.goes"}, nil, true, true},
		{"admin reads policy entities", admin, ref(read, "rolebinding.rbac.kigumi:kigumi-system/dev"), nil, true, true},
		{"admin reads what dev owns", admin, owned(read, "payments", "dev"), nil, true, true},
		{"dev opens plugins", dev, Check{Permission: "plugin.access"}, nil, true, true},
		{"dev makes tokens", dev, Check{Permission: "auth-token.tokens.create"}, nil, true, true},
		{"dev signs command-line tools in", dev, Check{Permission: "auth-token.cli-tokens.create"}, nil, true, true},
		{"dev reads what dev owns", dev, owned(read, "payments", "group:default/dev"), nil, true, true},
		{"dev reads what dev owns, short ref", dev, owned(read, "payments", "dev"), nil, true, true},
		{"dev reads what they own", dev, owned(read, "mine", "user:default/bob"), nil, true, true},
		{"dev reads what admins own", dev, owned(read, "ledger", "admins"), nil, false, true},
		{"dev finds what admins own", dev, owned(discover, "ledger", "admins"), nil, true, true},
		{"dev reads what nobody owns", dev, owned(read, "orphan", ""), nil, false, true},
		{"dev reads a shared entity", dev, shared, reads, true, true},
		{"sharing needs allowedPermissions", dev, shared, nil, false, true},
		{"dev updates what dev owns", dev, owned("catalog.entity.update", "payments", "dev"), nil, false, false},
		{"dev reads a user", dev, ref(read, "user:default/alice"), nil, true, true},
		{"dev reads a group", dev, ref(read, "group:default/dev"), nil, true, true},
		{"dev reads the admins group", dev, ref(read, "group:default/admins"), nil, false, false},
		{"dev finds the admins group", dev, ref(discover, "group:default/admins"), nil, false, false},
		{"dev reads dev's notification policy", dev, policyFor("dev"), nil, true, true},
		{"dev reads another notification policy", dev, policyFor("ops"), nil, false, true},
		{"dev reads kigumi's docs", dev, ref(read, "documentation:kigumi-system/kigumi"), nil, true, true},
		{"dev reads other kigumi-system docs kinds", dev, ref(read, "component:kigumi-system/x"), nil, false, true},
		{"dev reads policy entities", dev, ref(read, "rolebinding.rbac.kigumi:kigumi-system/dev"), nil, false, false},
		{"dev finds policy entities", dev, ref(discover, "policy.rbac.kigumi:kigumi-system/p"), nil, false, false},
		{"dev reads policies", dev, Check{Permission: "permission-rbac.policy.read"}, nil, false, false},
		{"a department reads what its teams own", eng, owned(read, "payments", "dev"), nil, true, true},
		{"a team does not read what its department owns", dev, owned(read, "roadmap", "engineering"), nil, false, true},
		{"a service account gets nothing from *", bot, owned(read, "payments", "dev"), nil, false, false},
		{"a service account opens no plugin", bot, Check{Permission: "plugin.access"}, nil, false, false},
	}
	for _, tc := range cases {
		if got := closed.Decide(tc.id, tc.check, tc.grants); got.Allow != tc.closed {
			t.Errorf("closed: %s: %+v, want allow=%v", tc.name, got, tc.closed)
		}
		if got := open.Decide(tc.id, tc.check, tc.grants); got.Allow != tc.open {
			t.Errorf("open: %s: %+v, want allow=%v", tc.name, got, tc.open)
		}
	}
	// Non-admins must not see (or open) this plugin; other plugins stay open.
	self := Check{Permission: "plugin.access", Resource: &Resource{Type: "plugin", Ref: "permission-rbac"}}
	other := Check{Permission: "plugin.access", Resource: &Resource{Type: "plugin", Ref: "catalog-fs"}}
	if got := closed.Decide(dev, self, nil); got.Allow {
		t.Errorf("user opens the permission-rbac plugin: %+v", got)
	}
	if got := closed.Decide(dev, other, nil); !got.Allow {
		t.Errorf("user cannot open catalog-fs: %+v", got)
	}
	if got := closed.Decide(admin, self, nil); !got.Allow {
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
	// The catalog's hierarchy, as the loader gives it: the ledger is in
	// the restricted accounting subsystem.
	ps.feedData = map[*feed]feedSet{hierarchyFeed: {
		"component:default/ledger":  {v: []string{"system:default/accounting", "system:default/billing"}},
		"system:default/accounting": {v: []string{"system:default/billing"}},
		"system:default/billing":    {v: []string{}},
	}}

	alice := Identity{Sub: "user:default/alice", Groups: []string{"group:default/admins"}}
	bob := Identity{Sub: "user:default/bob", Groups: []string{"group:default/dev"}}
	accounting := &Resource{Type: "catalog-entity", Ref: "system:default/accounting", Attributes: map[string]any{
		"metadata": map[string]any{"name": "accounting", "labels": map[string]any{"tier": "restricted"}},
	}}
	// No label of its own: within the accounting subsystem.
	ledger := &Resource{Type: "catalog-entity", Ref: "component:default/ledger", Attributes: map[string]any{
		"metadata":  map[string]any{"name": "ledger"},
		"relations": []any{map[string]any{"type": "partOf", "targetRef": "system:default/accounting"}},
	}}
	payments := &Resource{Type: "catalog-entity", Ref: "component:default/payments", Attributes: map[string]any{
		"spec": map[string]any{"owner": "group:default/dev"},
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
		{"admin reads restricted", alice, Check{Permission: "catalog.entity.read", Resource: accounting}, nil, true},
		{"dev reads restricted", bob, Check{Permission: "catalog.entity.read", Resource: accounting}, nil, false},
		{"admin reads what is inside it", alice, Check{Permission: "catalog.entity.read", Resource: ledger}, nil, true},
		{"dev reads what is inside it", bob, Check{Permission: "catalog.entity.read", Resource: ledger}, nil, false},
		{"dev reads what dev owns", bob, Check{Permission: "catalog.entity.read", Resource: payments}, nil, true},
		{"dev updates through metadata.access", bob, Check{Permission: "catalog.entity.update", Resource: payments}, update, true},
		{"grant outside allowedPermissions", bob, Check{Permission: "catalog.entity.update", Resource: payments}, nil, false},
		{"anyone makes API tokens", bob, Check{Permission: "auth-token.tokens.create"}, nil, true},
		{"anyone signs command-line tools in", bob, Check{Permission: "auth-token.cli-tokens.create"}, nil, true},
		{"anyone makes their service accounts' tokens", bob, Check{Permission: "auth-token.service-account-tokens.create"}, nil, true},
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
	for _, f := range []string{"examples/policies/starter.yaml", "../examples/demo/policies/guests.yaml"} {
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
		return Check{Permission: "catalog.entity.read", Resource: &Resource{Type: "catalog-entity", Ref: ref,
			Attributes: map[string]any{"spec": map[string]any{"owner": "group:default/dev"}}}}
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
		{"dev reads every problem", bob, Check{Permission: "catalog.problems.read"}, false}, // only their entities'

	}
	for _, tc := range cases {
		if got := ps.Decide(tc.id, tc.check, nil); got.Allow != tc.allow {
			t.Errorf("%s: %+v, want allow=%v", tc.name, got, tc.allow)
		}
	}
}

// demoEntity reads the entity name from a file of the demo's catalog.
func demoEntity(t *testing.T, file, name string) map[string]any {
	t.Helper()
	data, err := os.ReadFile("../examples/demo/git-catalog/" + file)
	if err != nil {
		t.Fatal(err)
	}
	dec := yaml.NewDecoder(bytes.NewReader(data))
	for {
		var e map[string]any
		if err := dec.Decode(&e); err == io.EOF {
			t.Fatalf("%s has no %s", file, name)
		} else if err != nil {
			t.Fatal(err)
		}
		if md, _ := e["metadata"].(map[string]any); md["name"] == name {
			return e
		}
	}
}

// The demo's change freeze stops dev from production runs from December 20
// to January 5, Tokyo time: restarting receipts, which is in production, or
// creating a service in prod; never admins, nor other runs.
func TestDemoChangeFreeze(t *testing.T) {
	f := newFakeCatalog(t)
	f.set(groupEnt("default", "engineering"), groupEnt("default", "admins", "group:default/engineering"),
		groupEnt("default", "dev", "group:default/engineering"), demoEntity(t, "schedules.yaml", "change-freeze"),
		demoEntity(t, "environments.yaml", "prod"), demoEntity(t, "environments.yaml", "staging"), demoEntity(t, "environments.yaml", "dev"))
	l := newLoader("examples/policies", "../examples/demo/policies")
	l.core = f.client()
	l.Reload(context.Background())
	if probs := l.Problems(); len(probs) != 0 || l.Current() == nil {
		t.Fatalf("problems: %v", probs)
	}
	ps := l.Current()
	workflow := func(name string) *Resource {
		return &Resource{Type: "catalog-entity", Ref: "workflow:default/" + name, Attributes: demoEntity(t, "workflows.yaml", name)}
	}
	restart := func(target string) Check {
		return Check{Permission: "workflow.run.start", Resource: workflow("restart-service"),
			Context: map[string]any{"entities": []any{demoEntity(t, "environments.yaml", target)}, "labels": map[string]any{"service": target}}}
	}
	create := func(env string) Check {
		return Check{Permission: "workflow.run.start", Resource: workflow("new-service"),
			Context: map[string]any{"labels": map[string]any{"service": "x", "environment": "kigumi-system/" + env}}}
	}
	bob := Identity{Sub: "user:default/bob", Groups: []string{"group:default/dev"}}
	alice := Identity{Sub: "user:default/alice", Groups: []string{"group:default/admins"}}
	tokyo, _ := time.LoadLocation("Asia/Tokyo")
	nov, xmas := time.Date(2026, 11, 17, 12, 0, 0, 0, tokyo), time.Date(2026, 12, 25, 12, 0, 0, 0, tokyo)
	for _, c := range []struct {
		name  string
		at    time.Time
		id    Identity
		check Check
		allow bool
	}{
		{"dev restarts receipts in November", nov, bob, restart("receipts-prod"), true},
		{"dev restarts receipts on December 25", xmas, bob, restart("receipts-prod"), false},
		{"dev restarts receipts as the freeze starts", time.Date(2026, 12, 20, 0, 0, 0, 0, tokyo), bob, restart("receipts-prod"), false},
		{"dev restarts receipts on January 5", time.Date(2027, 1, 5, 23, 59, 0, 0, tokyo), bob, restart("receipts-prod"), false},
		{"dev restarts receipts on January 6", time.Date(2027, 1, 6, 0, 0, 0, 0, tokyo), bob, restart("receipts-prod"), true},
		{"dev restarts receipts-dev on December 25", xmas, bob, restart("receipts-dev"), true},
		{"dev creates a prod service on December 25", xmas, bob, create("prod"), false},
		{"dev creates a dev service on December 25", xmas, bob, create("dev"), true},
		{"dev creates a staging service on December 25", xmas, bob, create("staging"), true},
		{"dev may start restarts at all on December 25", xmas, bob, Check{Permission: "workflow.run.start", Resource: workflow("restart-service")}, true},
		{"admin restarts receipts on December 25", xmas, alice, restart("receipts-prod"), true},
	} {
		ps.clock = clockAt(c.at)
		if r := ps.Decide(c.id, c.check, nil); r.Allow != c.allow {
			t.Errorf("%s: %+v", c.name, r)
		}
	}
}

// The demo lets dev use any Environment but a production one for a Workflow's
// entity field that requires workflows.field.use, with the Workflow, field and
// target as context; admins may use every one; and nothing else is granted
// by it: not that permission on a user, nor another permission on an
// Environment.
func TestDemoFieldUse(t *testing.T) {
	f := newFakeCatalog(t)
	f.set(groupEnt("default", "engineering"), groupEnt("default", "admins", "group:default/engineering"),
		groupEnt("default", "dev", "group:default/engineering"), demoEntity(t, "schedules.yaml", "change-freeze"),
		demoEntity(t, "environments.yaml", "prod"), demoEntity(t, "environments.yaml", "staging"), demoEntity(t, "environments.yaml", "dev"))
	l := newLoader("examples/policies", "../examples/demo/policies")
	l.core = f.client()
	l.Reload(context.Background())
	if probs := l.Problems(); len(probs) != 0 || l.Current() == nil {
		t.Fatalf("problems: %v", probs)
	}
	ps := l.Current()
	use := func(permission, env string) Check {
		return Check{Permission: permission,
			Resource: &Resource{Type: "catalog-entity", Ref: "environment:kigumi-system/" + env, Attributes: demoEntity(t, "environments.yaml", env)},
			Context: map[string]any{"workflow": demoEntity(t, "workflows.yaml", "restart-service"), "field": "ENVIRONMENT",
				"target": demoEntity(t, "environments.yaml", "dev")}}
	}
	bob := Identity{Sub: "user:default/bob", Groups: []string{"group:default/dev"}}
	alice := Identity{Sub: "user:default/alice", Groups: []string{"group:default/admins"}}
	for _, c := range []struct {
		name  string
		id    Identity
		check Check
		allow bool
	}{
		{"dev uses development", bob, use("workflows.field.use", "dev"), true},
		{"dev uses staging", bob, use("workflows.field.use", "staging"), true},
		{"dev uses production", bob, use("workflows.field.use", "prod"), false},
		{"dev updates development", bob, use("catalog.entity.update", "dev"), false},
		{"dev deletes runs on development", bob, use("workflow.run.delete", "dev"), false},
		{"dev uses a user", bob, Check{Permission: "workflows.field.use", Resource: &Resource{Type: "catalog-entity", Ref: "user:default/alice",
			Attributes: map[string]any{"apiVersion": "kigumi/v1", "kind": "User", "metadata": map[string]any{"name": "alice"}}}}, false},
		{"admin uses production", alice, use("workflows.field.use", "prod"), true},
		{"admin uses development", alice, use("workflows.field.use", "dev"), true},
	} {
		if r := ps.Decide(c.id, c.check, nil); r.Allow != c.allow {
			t.Errorf("%s: %+v", c.name, r)
		}
	}
}

// The demo's four-eyes policy keeps people from approving runs they
// started; a run a trigger started, with no starter, anyone who may
// approves.
func TestDemoFourEyes(t *testing.T) {
	f := newFakeCatalog(t)
	f.set(groupEnt("default", "engineering"), groupEnt("default", "admins", "group:default/engineering"),
		groupEnt("default", "dev", "group:default/engineering"), demoEntity(t, "schedules.yaml", "change-freeze"),
		demoEntity(t, "environments.yaml", "prod"), demoEntity(t, "environments.yaml", "staging"), demoEntity(t, "environments.yaml", "dev"))
	l := newLoader("examples/policies", "../examples/demo/policies")
	l.core = f.client()
	l.Reload(context.Background())
	if probs := l.Problems(); len(probs) != 0 || l.Current() == nil {
		t.Fatalf("problems: %v", probs)
	}
	ps := l.Current()
	alice := Identity{Sub: "user:default/alice", Groups: []string{"group:default/admins"}}
	approve := func(startedBy string) Check {
		return Check{Permission: "workflow.wait.use", Resource: &Resource{Type: "catalog-entity", Ref: "workflow:default/receipts-deploy-dev"},
			Context: map[string]any{"decision": "approve", "startedBy": startedBy}}
	}
	for name, c := range map[string]struct {
		check Check
		allow bool
	}{
		"their own run":     {approve("user:default/alice"), false},
		"someone else's":    {approve("user:default/bob"), true},
		"a trigger's run":   {approve(""), true},
		"an engine without": {Check{Permission: "workflow.wait.use", Resource: &Resource{Type: "catalog-entity", Ref: "workflow:default/receipts-deploy-dev"}}, true},
	} {
		if got := ps.Decide(alice, c.check, nil); got.Allow != c.allow {
			t.Errorf("%s: %+v, want allowed %v", name, got, c.allow)
		}
	}
}
