package main

import (
	"encoding/json"
	"strings"
	"testing"
)

// validate runs the catalog's call for the Workflows, spec being the part of
// each after "spec": and answers "severity field: message" by name.
func validate(t *testing.T, wd *world, specs map[string]string) map[string][]string {
	t.Helper()
	var ents []string
	for name, spec := range specs {
		ents = append(ents, `{"apiVersion": "kigumi/v1", "kind": "Workflow", "metadata": {"name": "`+name+`", "namespace": "default"}, "spec": {"engine": "e", "workflow": "w", `+spec+`}}`)
	}
	rec := wd.call("POST", "/_kigumi/cap/entity-validator.v1/validate", `{"mode": "check", "entities": [`+strings.Join(ents, ",")+`]}`, "application/json")
	var ans struct {
		Items []struct {
			Ref      string
			Problems []validationProblem
		}
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &ans); err != nil || rec.Code != 200 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	got := map[string][]string{}
	for _, it := range ans.Items {
		name := strings.TrimPrefix(it.Ref, "workflow:default/")
		for _, p := range it.Problems {
			got[name] = append(got[name], p.Severity+" "+p.Field+": "+p.Message)
		}
	}
	return got
}

func TestValidatedKinds(t *testing.T) {
	rec := newWorld(t).call("GET", "/_kigumi/cap/entity-validator.v1/kinds", "", "")
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"items":["workflow"]`) {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
}

// TestValidate: what the form would refuse or ignore of a Workflow shows
// on it, one problem for each field, at its path; a good Workflow has none.
func TestValidate(t *testing.T) {
	wd := newWorld(t)
	wd.permsAns = `{"items": [{"name": "workflow.field.use", "description": "d", "plugin": "workflows"}]}`
	got := validate(t, wd, map[string]string{
		"fine": `"fields": {"SERVICE": {"entity": {"kinds": ["component"]}, "requires": "workflow.field.use"}, "TEAM": {"entity": {"kinds": ["group"]}, "where": {"namespaces": ["{values.SERVICE.namespace}"]}}},
			"targets": [{"kinds": ["component"]}], "prefill": {"SERVICE": "{kind}:{namespace}/{name}"}`,
		"fields":   `"fields": {"A": {"entity": {"kinds": ["component"]}, "maxItems": 99}, "B": {"entity": {"kinds": ["Not A Kind"]}}, "C": {"entity": {"kinds": ["component"]}, "requires": "no.such"}, "D": {}}`,
		"circle":   `"fields": {"A": {"entity": {"kinds": ["component"]}, "where": {"names": ["{values.B}"]}}, "B": {"entity": {"kinds": ["component"]}, "where": {"names": ["{values.A}"]}}}`,
		"others":   `"targets": [{"kinds": ["component"]}, {"not": [{}]}, {"kinds": ["component"], "colour": "red"}], "prefill": {"X": "{nope}", "Y": "{name"}`,
		"shape":    `"fields": ["a"], "targets": {"kinds": "x"}, "prefill": []`,
		"unlisted": `"fields": {"A": {"entity": {"kinds": ["component"]}, "requires": "workflow.field.use"}}`,
	})
	want := map[string][]string{
		"fields": {
			"error spec.fields.A.maxItems: 1 to 50",
			`error spec.fields.B.entity.kinds: "Not A Kind" is not a kind`,
			`warning spec.fields.C.requires: no plugin declares the permission no.such`,
			"error spec.fields.D.entity: required",
		},
		"circle": {"error spec.fields: where goes in a circle, A -> B -> A"},
		"others": {"error spec.targets[1]: ", "error spec.targets[2]: ", "error spec.prefill.X: ", "error spec.prefill.Y: "},
		"shape":  {"error spec.fields: must be an object", "error spec.targets: must be a list", "error spec.prefill: must be an object"},
	}
	for name, ws := range want {
		gs := got[name]
		if len(gs) != len(ws) {
			t.Errorf("%s: %q", name, gs)
			continue
		}
		for i, w := range ws {
			if !strings.Contains(gs[i], w) {
				t.Errorf("%s[%d]: %q, want %q", name, i, gs[i], w)
			}
		}
	}
	// C's requires is no problem of C when it parses: only warned, as above;
	// "fine" and a declared permission have none.
	for _, name := range []string{"fine", "unlisted"} {
		if len(got[name]) != 0 {
			t.Errorf("%s: %q", name, got[name])
		}
	}
}

// TestValidateRequiresUnknown: when core cannot say which permissions are
// declared, a requires is not judged.
func TestValidateRequiresUnknown(t *testing.T) {
	wd := newWorld(t) // permsAns is empty: core answers 503
	got := validate(t, wd, map[string]string{"a": `"fields": {"C": {"entity": {"kinds": ["component"]}, "requires": "no.such"}}`})
	if len(got) != 0 {
		t.Errorf("%q", got)
	}
}

func TestValidateBadRequest(t *testing.T) {
	if rec := newWorld(t).call("POST", "/_kigumi/cap/entity-validator.v1/validate", `{"mode": "later", "entities": []}`, "application/json"); rec.Code != 400 {
		t.Errorf("%d", rec.Code)
	}
}

// TestValidateLimits: an entity has at most 50 problems and each message at
// most 500 characters, as entity-validator.v1 says.
func TestValidateLimits(t *testing.T) {
	var prefill []string
	for i := range 60 {
		prefill = append(prefill, `"F`+strings.Repeat("x", i)+`": "{nope}"`)
	}
	got := validate(t, newWorld(t), map[string]string{"many": `"prefill": {` + strings.Join(prefill, ",") + `}`})
	if len(got["many"]) != 50 {
		t.Errorf("%d problems", len(got["many"]))
	}
	got = validate(t, newWorld(t), map[string]string{"long": `"prefill": {"X": "{` + strings.Repeat("y", 900) + `}"}`})
	if len(got["long"]) != 1 || len(got["long"][0]) > 500+len("error spec.prefill.X: ") {
		t.Errorf("%q", got["long"])
	}
}
