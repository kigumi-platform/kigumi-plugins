package main

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"
)

const declaredList = `{"items":[
{"name":"catalog.entity.delete","description":"Delete entities","resource":"catalog-entity","plugin":"catalog"},
{"name":"catalog.entity.read","description":"Read entities","resource":"catalog-entity","capability":"catalog.v1"},
{"name":"notifications.admin.read","description":"See","plugin":"notifications"},
{"name":"notifications.admin.manage","description":"Change","implies":["notifications.admin.read"],"plugin":"notifications"},
{"name":"permission-rbac.policy.read","description":"Read policies","plugin":"permission-rbac"},
{"name":"plugin.access","description":"Open the plugin","resource":"plugin","plugin":"kigumi"}]}`

const typoPolicies = `apiVersion: rbac.kigumi/v1
kind: Role
metadata: {name: reader}
spec: {permissions: [permission-rbac.policy.read, "catalog.entity.*", catalog.entity.raed]}
---
apiVersion: rbac.kigumi/v1
kind: RoleBinding
metadata: {name: ops}
spec: {role: reader, subjects: [group:default/ops]}
---
apiVersion: rbac.kigumi/v1
kind: Policy
metadata: {name: guard}
spec:
  rules:
    - effect: deny
      subjects: ["*"]
      permissions: [catalog.entity.delete, workflow.run.stop]
`

func TestDeclaredPermissions(t *testing.T) {
	r := newRig(t)
	r.s.core = &coreClient{base: r.core.srv.URL, token: testToken}
	r.core.mu.Lock()
	r.core.perms = declaredList
	r.core.mu.Unlock()
	r.configure(t, map[string]string{"p.yaml": typoPolicies}, "")
	ops := r.token(t, "user:default/olga", "group:default/ops")

	get := func() PoliciesView {
		t.Helper()
		rec := call(r.s, "GET", "/api/permissions/policies", "", testToken, "X-Kigumi-Identity", ops)
		if rec.Code != 200 {
			t.Fatalf("%d %s", rec.Code, rec.Body)
		}
		var v PoliciesView
		if err := json.Unmarshal(rec.Body.Bytes(), &v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	v := get()
	if v.DeclaredError != "" || len(v.Declared) != 6 {
		t.Fatalf("declared = %+v, error %q", v.Declared, v.DeclaredError)
	}
	byName := map[string]DeclaredView{}
	for _, d := range v.Declared {
		byName[d.Name] = d
	}
	if d := byName["catalog.entity.read"]; strings.Join(d.Roles, ",") != "reader" || len(d.Rules) != 0 || d.Capability != "catalog.v1" || d.Plugin != "" {
		t.Errorf("catalog.entity.read = %+v", d)
	}
	if d := byName["catalog.entity.delete"]; strings.Join(d.Roles, ",") != "reader" || strings.Join(d.Rules, ",") != "guard #0 (deny)" {
		t.Errorf("catalog.entity.delete = %+v", d)
	}
	if d := byName["plugin.access"]; len(d.Roles) != 0 {
		t.Errorf("plugin.access = %+v", d)
	}
	// The typo and the undeclared rule permission are warned about; the
	// wildcard is not.
	var msgs []string
	for _, w := range v.Warnings {
		msgs = append(msgs, w.Message)
		if w.Source == "" || w.Line == 0 {
			t.Errorf("warning without place: %+v", w)
		}
	}
	if len(msgs) != 2 || !strings.Contains(msgs[0], `"catalog.entity.raed"`) || !strings.Contains(msgs[1], `"workflow.run.stop"`) {
		t.Errorf("warnings = %q", msgs)
	}

	// Asked again, core answers 304 and the cached list is used.
	get()
	r.core.mu.Lock()
	hits := r.core.permsHits
	r.core.mu.Unlock()
	if hits != 1 {
		t.Errorf("core sent the list %d times, want 1", hits)
	}

	// Core cannot answer: the policies still show, without warnings.
	r.core.setDown(true)
	r.s.decl = declaredCache{}
	if v := get(); v.DeclaredError == "" || len(v.Declared) != 0 || len(v.Warnings) != 0 || len(v.Roles) != 1 {
		t.Errorf("core down: %+v", v)
	}
}

func TestDeclaredInUI(t *testing.T) {
	r := newRig(t)
	r.s.core = &coreClient{base: r.core.srv.URL, token: testToken}
	r.core.mu.Lock()
	r.core.perms = declaredList
	r.core.mu.Unlock()
	r.configure(t, map[string]string{"p.yaml": typoPolicies}, "")
	rec := call(r.s, "GET", "/permissions/", "", testToken, "X-Kigumi-Identity", r.token(t, "user:default/olga", "group:default/ops"))
	body := rec.Body.String()
	for _, want := range []string{"Available permissions", "<code>catalog.entity.read</code>", "Read entities", "<code>catalog.v1</code> contract", "implies <code>notifications.admin.read</code>", "guard #0 (deny)", "Warnings", "catalog.entity.raed"} {
		if !strings.Contains(body, want) {
			t.Errorf("page lacks %q", want)
		}
	}
}

// The Role and Policy entities' undeclared permissions are problems: errors
// for a proposal, warnings for what the catalog loaded.
func TestValidateUndeclared(t *testing.T) {
	r := newRig(t)
	r.s.core = &coreClient{base: r.core.srv.URL, token: testToken}
	r.core.mu.Lock()
	r.core.perms = declaredList
	r.core.plugins = `[{"name":"docs"},{"name":"catalog"}]`
	r.core.mu.Unlock()
	if rec := call(r.s, "GET", "/_kigumi/cap/entity-validator.v1/kinds", "", testToken); rec.Code != 200 || !strings.Contains(rec.Body.String(), `["role.rbac.kigumi","rolebinding.rbac.kigumi","policy.rbac.kigumi"]`) {
		t.Fatalf("kinds: %d %s", rec.Code, rec.Body)
	}
	entities := `[
{"apiVersion":"rbac.kigumi/v1","kind":"Role","metadata":{"name":"reader","namespace":"default"},"spec":{"permissions":["permission-rbac.policy.read","catalog.entity.*","catalog.entity.raed"]}},
{"apiVersion":"rbac.kigumi/v1","kind":"Role","metadata":{"name":"fine","namespace":"default"},"spec":{"permissions":["catalog.entity.read"]}},
{"apiVersion":"rbac.kigumi/v1","kind":"Policy","metadata":{"name":"guard","namespace":"default"},"spec":{"rules":[
  {"effect":"deny","subjects":["*"],"permissions":["catalog.entity.delete"]},
  {"effect":"deny","subjects":["*"],"permissions":["workflow.run.stop","nope.thing.use"]},
  {"effect":"allow","plugins":["docs","dosc"],"permissions":["catalog.entity.read"]}]}},
{"apiVersion":"rbac.kigumi/v1","kind":"RoleBinding","metadata":{"name":"b","namespace":"default"},"spec":{"role":"fine","plugins":["catalog","ghost","gost"]}}]`
	for mode, severity := range map[string]string{"check": "error", "load": "warning"} {
		rec := call(r.s, "POST", "/_kigumi/cap/entity-validator.v1/validate", `{"mode":"`+mode+`","entities":`+entities+`}`, testToken)
		if rec.Code != 200 {
			t.Fatalf("%s: %d %s", mode, rec.Code, rec.Body)
		}
		var out struct {
			Items []struct {
				Ref      string
				Problems []validationProblem
			}
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, it := range out.Items {
			for _, p := range it.Problems {
				if p.Severity != severity {
					t.Errorf("%s: severity %q", mode, p.Severity)
				}
				got = append(got, it.Ref+" "+p.Field+" "+p.Message)
			}
		}
		want := []string{
			`role.rbac.kigumi:default/reader spec.permissions "catalog.entity.raed" is not declared by core, a contract or a plugin, so it grants nothing: a typo, or a plugin that is not running`,
			`policy.rbac.kigumi:default/guard spec.rules[1].permissions "nope.thing.use", "workflow.run.stop" are not declared by core, a contract or a plugin, so they grant nothing: a typo, or a plugin that is not running`,
			`policy.rbac.kigumi:default/guard spec.rules[2].plugins "dosc" is not a plugin kigumi.yml configures, so it grants nothing: use a plugin's name there`,
			`rolebinding.rbac.kigumi:default/b spec.plugins "ghost", "gost" are not plugins kigumi.yml configures, so they grant nothing: use plugins' names there`,
		}
		if strings.Join(got, "\n") != strings.Join(want, "\n") {
			t.Errorf("%s:\n%s\n%s", mode, strings.Join(got, "\n"), rec.Body)
		}
	}
	// Without core's list it cannot tell.
	r.core.setDown(true)
	r.s.decl = declaredCache{}
	if rec := call(r.s, "POST", "/_kigumi/cap/entity-validator.v1/validate", `{"mode":"check","entities":`+entities+`}`, testToken); rec.Code != 503 {
		t.Errorf("core down: %d %s", rec.Code, rec.Body)
	}
}

// A permission's implies are granted with it.
func TestGrantingImplies(t *testing.T) {
	g := grantingOf([]Declared{
		{Name: "n.silences.manage", Implies: []string{"n.silences.read"}},
		{Name: "n.silences.read", Implies: []string{"n.silences.list"}},
		{Name: "n.silences.list"},
		{Name: "n.other.read"},
	})
	if got := strings.Join(g["n.silences.list"], ","); got != "n.silences.manage,n.silences.read" {
		t.Errorf("list granted by %s", got)
	}
	if len(g["n.other.read"]) != 0 || len(g["n.silences.manage"]) != 0 {
		t.Errorf("granting = %v", g)
	}
	ps := mustSet(t, `apiVersion: rbac.kigumi/v1
kind: Role
metadata: {name: admin}
spec: {permissions: [n.silences.manage]}
---
apiVersion: rbac.kigumi/v1
kind: RoleBinding
metadata: {name: ops}
spec: {role: admin, subjects: [group:default/ops]}
---
apiVersion: rbac.kigumi/v1
kind: Policy
metadata: {name: guard}
spec:
  rules:
    - effect: deny
      subjects: [group:default/frozen]
      permissions: [n.silences.manage]
`)
	ops := Identity{Sub: "user:default/olga", Groups: []string{"group:default/ops"}}
	read := Check{Permission: "n.silences.read", GrantedBy: g["n.silences.read"]}
	if d := ps.Decide(ops, read, nil); !d.Allow || d.Reason != "rolebinding/ops" {
		t.Errorf("implied read: %+v", d)
	}
	if d := ps.Decide(ops, Check{Permission: "n.silences.read"}, nil); d.Allow {
		t.Errorf("without granting: %+v", d)
	}
	// A deny of the implying permission does not deny the implied one.
	frozen := Identity{Sub: "user:default/fred", Groups: []string{"group:default/ops", "group:default/frozen"}}
	if d := ps.Decide(frozen, read, nil); !d.Allow {
		t.Errorf("frozen read: %+v", d)
	}
}

// Core may still be starting when the plugin first asks what implies what: it
// asks again soon, not only with the next round.
func TestDeclaredAgainSoon(t *testing.T) {
	r := newRig(t)
	r.s.core = &coreClient{base: r.core.srv.URL, token: testToken}
	var every []time.Duration
	ticks := make(chan time.Time)
	r.s.newTicker = func(d time.Duration) (<-chan time.Time, func()) {
		every = append(every, d)
		return ticks, func() {}
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { r.s.watchDeclared(ctx); close(done) }()
	ticks <- time.Now() // it asked once, and waits
	ticks <- time.Now()
	if r.s.granting.Load() != nil {
		t.Fatal("it has a list that core did not give")
	}
	r.core.mu.Lock()
	r.core.perms = declaredList
	r.core.mu.Unlock()
	ticks <- time.Now()
	ticks <- time.Now() // of the second ticker
	cancel()
	<-done
	if r.s.granting.Load() == nil || !slices.Equal(every, []time.Duration{declaredAgain, declaredEvery}) {
		t.Errorf("tickers %v, list %v", every, r.s.granting.Load())
	}
}
