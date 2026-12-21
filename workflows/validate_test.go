package main

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/entitymatch"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/entitytemplate"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/workflowfields"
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
	wd.permsAns = `{"items": [{"name": "workflows.field.use", "description": "d", "plugin": "workflows"}]}`
	got := validate(t, wd, map[string]string{
		"fine": `"fields": {"SERVICE": {"entity": {"kinds": ["component"]}, "requires": "workflows.field.use"}, "TEAM": {"entity": {"kinds": ["group"]}, "where": {"namespaces": ["{values.SERVICE.namespace}"]}}},
			"targets": [{"kinds": ["component"]}], "prefill": {"SERVICE": "{kind}:{namespace}/{name}"}`,
		"fields":   `"fields": {"A": {"entity": {"kinds": ["component"]}, "maxItems": 99}, "B": {"entity": {"kinds": ["Not A Kind"]}}, "C": {"entity": {"kinds": ["component"]}, "requires": "no.such"}, "D": {}}`,
		"circle":   `"fields": {"A": {"entity": {"kinds": ["component"]}, "where": {"names": ["{values.B}"]}}, "B": {"entity": {"kinds": ["component"]}, "where": {"names": ["{values.A}"]}}}`,
		"others":   `"targets": [{"kinds": ["component"]}, {"not": [{}]}, {"kinds": ["component"], "colour": "red"}], "prefill": {"X": "{nope}", "Y": "{name"}`,
		"shape":    `"fields": ["a"], "targets": {"kinds": "x"}, "prefill": []`,
		"triggers": `"triggers": [{"name": "a", "with": {"OK": "{trigger.ref|slug}-{name}", "BAD": "{trigger.ref"}}, {"name": "b", "with": {"X": "{values.A}"}}]`,
		"unlisted": `"fields": {"A": {"entity": {"kinds": ["component"]}, "requires": "workflows.field.use"}}`,
		"no entity": `"fields": {"A": {"entity": {"kinds": ["component"]}, "where": {"systems": ["{spec.system}"], "names": ["{name}-*", "{values.B}"]}}, "B": {"entity": {"kinds": ["component"]}}},
			"prefill": {"A": "{name}"}`,
		"pickers": `"fields": {"A": {"picker": {"source": "regions/regions", "params": {"cloud": "aws"}}}, "B": {"picker": {"name": "region"}},
			"C": {"picker": {"name": "nope"}}, "D": {"picker": {"source": "regions/zones"}}, "E": {"picker": {"source": "regions/regions", "params": {"tier": "x"}}},
			"F": {"picker": {"source": "ghost/x"}}, "G": {"picker": {"source": "workflows/field"}}, "H": {"picker": {"source": "down/x"}},
			"I": {"picker": {"source": "regions/regions", "params": {"cloud": "{spec.cloud}"}}}, "J": {"picker": {"source": "regions/regions", "params": {"q": "x"}}}}`,
		"catalog tells": `"targets": [{"kinds": ["component"], "owners": ["me"]}, {"kinds": ["component"], "not": [{"tiers": ["production"]}]}, {"kinds": ["component"], "problems": "none"}, {"kinds": ["component"], "filter": "tier(entity) == 'production'"}, {"kinds": ["policy"]}]`,
	})
	want := map[string][]string{
		"fields": {
			"error spec.fields.A.maxItems: 1 to 50",
			`error spec.fields.B.entity.kinds: "Not A Kind" is not a kind`,
			`warning spec.fields.C.requires: no plugin declares the permission no.such`,
			"error spec.fields.D: entity or picker: required",
		},
		"circle":   {"error spec.fields: where goes in a circle, A -> B -> A"},
		"others":   {"error spec.targets[1]: ", "error spec.targets[2]: ", "error spec.prefill.X: ", "error spec.prefill.Y: "},
		"shape":    {"error spec.fields: must be an object", "error spec.targets: must be a list", "error spec.prefill: must be an object"},
		"triggers": {"error spec.triggers[0].with.BAD: ", "error spec.triggers[1].with.X: "},
		"no entity": {
			"error spec.fields.A.where: reads {name}, {spec.system} of the entity the run is for, but the Workflow has no spec.targets",
			"warning spec.prefill: fills the form from the entity the run is for, but the Workflow has no spec.targets",
		},
		// The picker must be there and take the parameters; one that cannot
		// be asked now is not judged.
		"pickers": {
			"warning spec.fields.C.picker.name: nope isn't a named picker of kigumi.yml",
			"error spec.fields.D.picker.source: regions has no picker zones",
			"error spec.fields.E.picker.params.tier: picker regions/regions takes no parameter tier",
			"error spec.fields.F.picker.source: no plugin ghost provides pickers",
			"error spec.fields.G.picker.source: workflows/field is the picker of entity fields",
			"error spec.fields.I.picker.params: reads {spec.cloud} of the entity the run is for, but the Workflow has no spec.targets",
			"error spec.fields.J.picker.params.q: q is the caller's",
		},
		// The catalog tells me, tiers, problems and filters: only the kind
		// the tab never takes as written is wrong.
		"catalog tells": {
			`error spec.targets[4]: kinds[0]: "policy" is not a built-in kind`,
		},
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
	got = validate(t, newWorld(t), map[string]string{"long": `"targets": [{"kinds": ["component"]}], "prefill": {"X": "{` + strings.Repeat("y", 900) + `}"}`})
	if len(got["long"]) != 1 || len(got["long"][0]) > 500+len("error spec.prefill.X: ") {
		t.Errorf("%q", got["long"])
	}
}

// The Workflow's problems name exactly the targets the tab takes as
// selecting nothing, though the entity has all they ask of its own fields
// and the catalog says yes to all it is asked.
func TestValidateTargetsTieTab(t *testing.T) {
	svc := &target{entitytemplate.Entity{APIVersion: "kigumi/v1", Kind: "Component", Spec: map[string]any{"type": "service"}}}
	pol := &target{entitytemplate.Entity{APIVersion: "rbac.kigumi/v1", Kind: "Policy"}}
	for _, tt := range []struct {
		entry string
		t     *target
	}{
		{`{"kinds": ["component"], "types": ["service"]}`, svc},
		{`{"kinds": ["component"], "not": [{"types": ["library"]}]}`, svc},
		{`{"kinds": ["component"], "nmes": ["x"]}`, svc},
		{`{"kinds": ["component"], "not": [{}]}`, svc},
		{`{"kinds": ["component"], "filter": "true"}`, svc},
		{`{"kinds": ["component"], "owners": ["my-groups"]}`, svc},
		{`{"kinds": ["component"], "not": [{"relations": [{"type": "ownedBy", "targets": ["me"]}]}]}`, svc},
		{`{"kinds": ["component"], "tiers": ["production"]}`, svc},
		{`{"kinds": ["component"], "not": [{"problems": "none"}]}`, svc},
		{`{"kinds": ["component.kigumi"]}`, svc},
		{`{"kinds": ["policy"]}`, pol},
		{`{"kinds": ["policy.rbac.kigumi"]}`, pol},
	} {
		var e entity
		if err := json.Unmarshal([]byte(`{"spec": {"targets": [`+tt.entry+`]}}`), &e); err != nil {
			t.Fatal(err)
		}
		ps := validateWorkflow(&e, func() map[string]bool { return nil }, nil)
		if reported := len(ps) > 0; reported == e.appliesTo(tt.t, yes{}) {
			t.Errorf("%s: problems %v, but the tab takes it: %v", tt.entry, ps, e.appliesTo(tt.t, yes{}))
		}
	}
}

// The Workflow's problems refuse exactly the entity fields the engine's
// workflowfields.Parse refuses, whatever is wrong with them.
func TestValidateFieldsTieParse(t *testing.T) {
	for _, fields := range []string{
		`{"A": {"entity": {"kinds": ["component"]}}}`,
		`{"A": {"entity": {"kinds": ["component"]}, "multple": true}}`,
		`{"A": {"entity": {"kinds": ["component"], "nmes": ["x"]}}}`,
		`{"A": {"entity": {"kinds": ["component"], "filter": "entity.metadata.name.startsWith("}}}`,
		`{"A": {"entity": {"kinds": ["component"], "filter": "entity.metadata.name"}}}`,
		`{"A": {"entity": {"kinds": ["component"], "filter": "user != null && entity.metadata.name in user.groups"}}}`,
		`{"A": {"entity": {"kinds": ["component"]}, "where": {"names": ["{values.B|nope}"]}}, "B": {"entity": {"kinds": ["group"]}}}`,
		`{"A": {"entity": {"kinds": ["component"]}, "where": {"names": ["{values.B|name}"]}}, "B": {"entity": {"kinds": ["group"]}}}`,
		`{"A": {"entity": {"kinds": ["component"]}, "where": {"names": ["{target.name}"]}}}`,
		`{"A": {"entity": {"kinds": ["component"]}, "where": {"kinds": ["group"]}}}`,
		`{"A": {"entity": {"kinds": ["component"]}, "where": {"owners": ["{values.A}"]}}}`,
		`{"A": {"entity": {"kinds": ["component"], "owners": ["x"]}, "where": {"owners": ["{values.B}"]}}, "B": {"entity": {"kinds": ["group"]}}}`,
		`{"A": {"entity": {"kinds": []}}}`,
	} {
		var spec map[string]any
		if err := json.Unmarshal([]byte(`{"fields": `+fields+`}`), &spec); err != nil {
			t.Fatal(err)
		}
		_, err := workflowfields.Parse(spec)
		var e entity
		if err := json.Unmarshal([]byte(`{"spec": {"targets": [{"kinds": ["component"]}], "fields": `+fields+`}}`), &e); err != nil {
			t.Fatal(err)
		}
		ps := validateWorkflow(&e, func() map[string]bool { return nil }, nil)
		if (len(ps) > 0) != (err != nil) {
			t.Errorf("%s: problems %v, Parse %v", fields, ps, err)
		}
	}
}

// yes is a catalog that takes every entry it is asked about.
type yes struct{}

func (yes) takes(entitymatch.Match) bool { return true }

// TestValidateSuspend: a suspend whose until is ignored or passed warns;
// one in force, or kept as a note, does not.
func TestValidateSuspend(t *testing.T) {
	wd := newWorld(t)
	wd.s.now = func() time.Time { return time.Date(2026, 11, 23, 1, 0, 0, 0, time.UTC) }
	got := validate(t, wd, map[string]string{
		"holds":   `"suspend": {"enabled": true, "reason": "migration", "until": "2026-11-24T09:00:00+09:00"}`,
		"no end":  `"suspend": {"enabled": true}`,
		"note":    `"suspend": {"enabled": false, "reason": "was paused for INC-1"}`,
		"ignored": `"suspend": {"enabled": false, "until": "2026-11-24T09:00:00+09:00"}`,
		"passed":  `"suspend": {"enabled": true, "until": "2026-11-23T09:30:00+09:00"}`,
	})
	want := map[string][]string{
		"ignored": {"warning spec.suspend.until: is ignored while enabled is false"},
		"passed":  {"warning spec.suspend.until: passed at Nov 23, 2026, 00:30 UTC: the gate no longer skips its scheduled runs; remove spec.suspend"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %v", got)
	}
}
