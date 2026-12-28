package main

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

// BenchmarkAuthorize decides, for a member of one team, the batch a catalog
// list asks for: 1,000 entities under the starter policies, a quarter of
// them APIs with a definition.
func BenchmarkAuthorize(b *testing.B) {
	starter, err := os.ReadFile("examples/policies/starter.yaml")
	if err != nil {
		b.Fatal(err)
	}
	t := &testing.T{}
	r := newRig(t)
	r.configure(t, map[string]string{"p.yaml": string(starter)}, "")
	var checks []map[string]any
	for i := range 1000 {
		spec := map[string]any{"type": "service", "owner": fmt.Sprintf("team-%d", i%20), "lifecycle": "production"}
		kind := "Component"
		if i%4 == 0 {
			kind, spec["definition"] = "API", strings.Repeat("openapi: 3.1.0\n", 350)
		}
		ref := fmt.Sprintf("%s:default/e-%d", strings.ToLower(kind), i)
		checks = append(checks, map[string]any{"permission": "catalog.entity.read", "resource": map[string]any{"type": "catalog-entity", "ref": ref,
			"attributes": map[string]any{"apiVersion": "kigumi/v1", "kind": kind, "metadata": map[string]any{"name": fmt.Sprint("e-", i), "namespace": "default", "labels": map[string]any{"a": "b"}}, "spec": spec}}})
	}
	body, _ := json.Marshal(map[string]any{"checks": checks})
	tok := mint(t, tokenSpec{sub: "user:default/bob", groups: []string{"group:default/team-3"}, key: r.key})
	b.Run("request", func(b *testing.B) {
		b.SetBytes(int64(len(body)))
		for b.Loop() {
			req := httptest.NewRequest("POST", "/_kigumi/cap/permission.v1/authorize", strings.NewReader(string(body)))
			req.Header.Set("Authorization", "Bearer "+testToken)
			req.Header.Set(trustRootHeader, "true")
			req.Header.Set("X-Kigumi-Identity", tok)
			rec := httptest.NewRecorder()
			r.s.ServeHTTP(rec, req)
			if rec.Code != 200 {
				b.Fatal(rec.Code, rec.Body)
			}
		}
	})
	b.Run("decide", func(b *testing.B) {
		var in authorizeRequest
		if err := json.Unmarshal(body, &in); err != nil {
			b.Fatal(err)
		}
		snap, _ := r.s.policies()
		id := Identity{Sub: "user:default/bob", Groups: []string{"group:default/team-3"}}
		for b.Loop() {
			p := snap.set.plan(id, "catalog.entity.read", nil, nil)
			for _, c := range in.Checks {
				p.decide(Check{Permission: c.Permission, Resource: &Resource{Type: c.Resource.Type, Ref: c.Resource.Ref, Attributes: c.Resource.Attributes}})
			}
		}
	})
}
