package main

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

const evilPolicies = `apiVersion: rbac.kigumi/v1
kind: Role
metadata: {name: reader, description: "<script>alert(1)</script>"}
spec: {permissions: [permission-rbac.policy.read, "catalog.entity.*"]}
---
apiVersion: rbac.kigumi/v1
kind: RoleBinding
metadata: {name: readers}
spec:
  role: reader
  subjects: [group:default/ops]
  resources: {types: [catalog-entity], kinds: [component]}
  when: 'resource.spec.tier < "<img src=x onerror=alert(2)>"'
---
apiVersion: rbac.kigumi/v1
kind: RoleBinding
metadata: {name: ops-read}
spec: {role: reader, subjects: [group:default/ops]}
---
apiVersion: rbac.kigumi/v1
kind: Policy
metadata: {name: guard}
spec:
  rules:
    - effect: deny
      subjects: ["*"]
      permissions: [catalog.entity.delete]
`

func uiRig(t *testing.T) *rig {
	t.Helper()
	r := newRig(t)
	r.configure(t, map[string]string{"p.yaml": evilPolicies}, "")
	return r
}

func TestUI(t *testing.T) {
	r := uiRig(t)
	ops := r.token(t, "user:default/olga", "group:default/ops")
	nobody := r.token(t, "user:default/bob")

	page := func(path, tok string, hdr ...string) (int, string) {
		hdr = append(hdr, "X-Kigumi-Identity", tok)
		rec := call(r.s, "GET", path, "", testToken, hdr...)
		return rec.Code, rec.Body.String()
	}

	t.Run("allowed", func(t *testing.T) {
		code, body := page("/permissions/", ops)
		if code != 200 {
			t.Fatalf("%d %s", code, body)
		}
		for _, want := range []string{
			"Last loaded at", "Roles", "Role bindings", "Problems", "No problems.",
			"<code>permission-rbac.policy.read</code>", "<code>group:default/ops</code>",
			"types: catalog-entity; kinds: component", "deny", "catalog.entity.delete", "guard", "readers",
		} {
			if !strings.Contains(body, want) {
				t.Errorf("missing %q", want)
			}
		}
		for _, want := range []string{`href="/_kigumi/ui/kit.css"`, `<script type="module" blocking="render" src="/_kigumi/ui/shell.js"></script>`, "<kigumi-shell>", "</kigumi-shell>"} {
			if !strings.Contains(body, want) {
				t.Errorf("shell: missing %q", want)
			}
		}
		if strings.Contains(body, "<header") || strings.Contains(body, "--accent") {
			t.Error("own header or token CSS still present")
		}
		// Template output is escaped.
		for _, bad := range []string{"<script>alert", "<img src=x"} {
			if strings.Contains(body, bad) {
				t.Errorf("unescaped %q", bad)
			}
		}
	})
	t.Run("forbidden without permission-rbac.policy.read", func(t *testing.T) {
		if code, body := page("/permissions/", nobody); code != 403 || strings.Contains(body, "readers") {
			t.Errorf("%d %s", code, body)
		}
	})
	t.Run("no identity forbidden", func(t *testing.T) {
		if rec := call(r.s, "GET", "/permissions/", "", testToken); rec.Code != 403 {
			t.Errorf("%d", rec.Code)
		}
	})
	t.Run("invalid identity", func(t *testing.T) {
		if code, _ := page("/permissions/", "junk"); code != 401 {
			t.Errorf("%d", code)
		}
	})
	t.Run("redirect and not found", func(t *testing.T) {
		if rec := call(r.s, "GET", "/permissions", "", testToken); rec.Code != 302 || rec.Header().Get("Location") != "/permissions/" {
			t.Errorf("%d %s", rec.Code, rec.Header().Get("Location"))
		}
		if code, _ := page("/permissions/nope", ops); code != 404 {
			t.Errorf("%d", code)
		}
		if code, _ := page("/elsewhere", ops); code != 404 {
			t.Errorf("%d", code)
		}
		if rec := call(r.s, "POST", "/permissions/", "", testToken); rec.Code != 405 {
			t.Errorf("%d", rec.Code)
		}
	})
}

func TestUIPolicyProblemsShown(t *testing.T) {
	r := uiRig(t)
	dir := r.s.current().cfg.Dirs[0]
	write(t, dir+"/bad.yaml", "kind: Nope\n")
	r.s.current().loader.Reload(context.Background())
	rec := call(r.s, "GET", "/permissions/", "", testToken, "X-Kigumi-Identity", r.token(t, "user:default/olga", "group:default/ops"))
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "bad.yaml") {
		t.Errorf("%d %s", rec.Code, rec.Body)
	}
}

func TestAPIPolicies(t *testing.T) {
	r := uiRig(t)
	ops := r.token(t, "user:default/olga", "group:default/ops")
	get := func(path, tok string, hdr ...string) (int, string) {
		if tok != "" {
			hdr = append(hdr, "X-Kigumi-Identity", tok)
		}
		rec := call(r.s, "GET", path, "", testToken, hdr...)
		return rec.Code, rec.Body.String()
	}

	code, body := get("/api/permissions/policies", ops)
	if code != 200 {
		t.Fatalf("%d %s", code, body)
	}
	var v struct {
		Roles    []map[string]any
		Bindings []map[string]any
		Policies []struct {
			Name  string
			Rules []map[string]any
		}
		Problems []any
		LoadedAt string
	}
	if err := json.Unmarshal([]byte(body), &v); err != nil {
		t.Fatal(err)
	}
	if len(v.Roles) != 1 || v.Roles[0]["name"] != "reader" || len(v.Bindings) != 2 || v.Bindings[0]["role"] != "reader" ||
		len(v.Policies) != 1 || v.Policies[0].Name != "guard" || v.Policies[0].Rules[0]["effect"] != "deny" ||
		v.Problems == nil || len(v.Problems) != 0 || v.LoadedAt == "" {
		t.Errorf("view = %s", body)
	}
	// Sorted by name: ops-read (unscoped), then readers.
	sc, _ := v.Bindings[1]["scope"].(map[string]any)
	if v.Bindings[0]["scope"] != nil || sc == nil || sc["types"] == nil || sc["kinds"] == nil || v.Bindings[1]["when"] == "" {
		t.Errorf("bindings = %v", v.Bindings)
	}
	if s := v.Policies[0].Rules[0]["subjects"]; strings.Join(toStrings(s), ",") != "*" {
		t.Errorf("rule subjects = %v", s)
	}

	cases := []struct {
		name   string
		path   string
		tok    string
		status int
		code   string
	}{
		{"forbidden", "/api/permissions/policies", r.token(t, "user:default/bob"), 403, "forbidden"},
		{"no identity", "/api/permissions/policies", "", 403, "forbidden"},
		{"bad identity", "/api/permissions/policies", "junk", 401, "invalid_identity"},
		{"wrong path", "/api/permissions/other", ops, 404, "not_found"},
		{"default mount path under another mount", "/api/permissions/policies", ops, 404, "not_found"},
	}
	for _, tc := range cases {
		hdr := []string{}
		if tc.name == "default mount path under another mount" {
			hdr = []string{"X-Forwarded-Prefix", "/iam"}
		}
		code, body := get(tc.path, tc.tok, hdr...)
		var e struct{ Error struct{ Code string } }
		json.Unmarshal([]byte(body), &e)
		if code != tc.status || e.Error.Code != tc.code {
			t.Errorf("%s: %d %s", tc.name, code, body)
		}
	}
	if rec := call(r.s, "POST", "/api/permissions/policies", "", testToken, "X-Kigumi-Identity", ops); rec.Code != 405 {
		t.Errorf("POST: %d", rec.Code)
	}
}

func toStrings(v any) []string {
	var out []string
	for _, x := range v.([]any) {
		out = append(out, x.(string))
	}
	return out
}

func TestNonDefaultMount(t *testing.T) {
	r := uiRig(t)
	ops := r.token(t, "user:default/olga", "group:default/ops")
	h := []string{"X-Forwarded-Prefix", "/iam", "X-Kigumi-Identity", ops}

	rec := call(r.s, "GET", "/iam/", "", testToken, h...)
	if strings.Contains(rec.Body.String(), "<main") {
		t.Error("nested <main> inside the shell")
	}
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "<kigumi-shell>") || strings.Contains(rec.Body.String(), "/permissions") {
		t.Errorf("ui: %d %s", rec.Code, rec.Body)
	}
	// The only prefixed link the page emits is on the not-found page.
	if rec := call(r.s, "GET", "/iam/nope", "", testToken, h...); rec.Code != 404 || !strings.Contains(rec.Body.String(), `href="/iam/"`) {
		t.Errorf("prefixed link: %d %s", rec.Code, rec.Body)
	}
	if rec := call(r.s, "GET", "/iam", "", testToken, h...); rec.Code != 302 || rec.Header().Get("Location") != "/iam/" {
		t.Errorf("redirect: %d %s", rec.Code, rec.Header().Get("Location"))
	}
	if rec := call(r.s, "GET", "/api/iam/policies", "", testToken, h...); rec.Code != 200 {
		t.Errorf("api: %d %s", rec.Code, rec.Body)
	}
	// The default path is not served under another mount.
	if rec := call(r.s, "GET", "/permissions/", "", testToken, h...); rec.Code != 404 {
		t.Errorf("default path: %d", rec.Code)
	}
	// A hostile prefix falls back to the default mount.
	for _, p := range []string{"//evil.com", "/a b", "http://x"} {
		rec := call(r.s, "GET", "/permissions/", "", testToken, "X-Forwarded-Prefix", p, "X-Kigumi-Identity", ops)
		if rec.Code != 200 || strings.Contains(rec.Body.String(), "evil.com") {
			t.Errorf("prefix %q: %d", p, rec.Code)
		}
	}
}
