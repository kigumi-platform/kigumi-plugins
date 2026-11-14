package main

import (
	"encoding/json"
	"strings"
	"testing"
)

const declaredList = `{"items":[
{"name":"catalog.entity.delete","description":"Delete entities","resource":"catalog-entity","plugin":"catalog"},
{"name":"catalog.entity.read","description":"Read entities","resource":"catalog-entity","plugin":"catalog"},
{"name":"permission.policy.read","description":"Read policies","plugin":"permission-rbac"},
{"name":"plugin.access","description":"Open the plugin","resource":"plugin","plugin":"kigumi"}]}`

const typoPolicies = `apiVersion: rbac.kigumi/v1
kind: Role
metadata: {name: reader}
spec: {permissions: [permission.policy.read, "catalog.entity.*", catalog.entity.raed]}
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
	if v.DeclaredError != "" || len(v.Declared) != 4 {
		t.Fatalf("declared = %+v, error %q", v.Declared, v.DeclaredError)
	}
	byName := map[string]DeclaredView{}
	for _, d := range v.Declared {
		byName[d.Name] = d
	}
	if d := byName["catalog.entity.read"]; strings.Join(d.Roles, ",") != "reader" || len(d.Rules) != 0 || d.Plugin != "catalog" {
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
	for _, want := range []string{"Available permissions", "<code>catalog.entity.read</code>", "Read entities", "guard #0 (deny)", "Warnings", "catalog.entity.raed"} {
		if !strings.Contains(body, want) {
			t.Errorf("page lacks %q", want)
		}
	}
}
