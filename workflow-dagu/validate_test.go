package main

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

// validateCall runs the catalog's call for Workflows of create-service, spec
// being the part of each after its engine and workflow, and answers
// "severity field: message" by name.
func validateCall(t *testing.T, wd *world, mode string, specs map[string]string) map[string][]string {
	t.Helper()
	var ents []string
	for name, spec := range specs {
		ents = append(ents, `{"apiVersion": "kigumi/v1", "kind": "Workflow", "metadata": {"name": "`+name+`", "namespace": "default"}, "spec": {`+spec+`}}`)
	}
	rec := wd.call("POST", "/_kigumi/cap/entity-validator.v1/validate", `{"mode": "`+mode+`", "entities": [`+strings.Join(ents, ",")+`]}`)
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

const ours = `"engine": "workflow-dagu", "workflow": "create-service", `

// TestValidateWorkflows: what the engine refuses or leaves out of a Workflow it
// runs shows on it, at its path; a good one, and another engine's, have
// none.
func TestValidateWorkflows(t *testing.T) {
	wd := newWorld(t)
	if rec := wd.call("GET", "/_kigumi/cap/entity-validator.v1/kinds", ""); rec.Code != 200 || !strings.Contains(rec.Body.String(), `"items":["component","workflow"]`) {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	specs := map[string]string{
		"fine": ours + `"labels": {"service": "{values.NAME|name}", "env": "{labels.env}", "team": "T-{spec.owner|name}", "o": "{spec.owner|after:/}", "sys": "{entities.NAME.spec.system|slug}"}, "fields": {"NAME": {"entity": {"kinds": ["component"]}, "where": {"owners": ["{values.ENV}"]}}},
			"prefill": {"ENV": "{name}"}, "steps": [{"title": "One", "fields": ["NAME", "ENV"]}]`,
		"names": ours + `"labels": {"service": "{values.NOPE}"}, "fields": {"NAME": {"entity": {"kinds": ["component"]}, "where": {"names": ["{values.GONE|name}"]}}},
			"prefill": {"LATER": "{name}"}, "steps": [{"fields": ["NAME", "MISSING"]}]`,
		"not text":  ours + `"fields": {"REPLICAS": {"entity": {"kinds": ["component"]}}}`,
		"picker":    ours + `"fields": {"ENV": {"picker": {"name": "region", "depends": ["GONE"]}}}`,
		"picker ok": ours + `"fields": {"ENV": {"picker": {"source": "regions/regions", "depends": ["NAME"]}}}`,
		"refs":      ours + `"labels": {"a": "{values.NAME}", "b": "{entities.NAME.spec.system|uppercase}", "c": "{spec.owner}", "d": "{values.NAME|name}-{values.NAME}", "e": "{values.ENV}", "f": "{entities.NAME.spec.type}", "g": "{spec.owner|before:/}"}, "fields": {"NAME": {"entity": {"kinds": ["component"]}}}`,
		"reads":     ours + `"labels": {"a": "{entities.NAME.spec.x}", "b": "{entities.ENV.name}", "c": "{entities.GONE.name}"}, "fields": {"NAME": {"entity": {"kinds": ["component"]}}, "ENV": {"entity": {"kinds": ["environment"]}, "multiple": true}}`,
		"labels":    ours + `"labels": {"Bad Key": "{name}"}`,
		"no dag":    `"engine": "workflow-dagu", "workflow": "nope"`,
		"bad dag":   `"engine": "workflow-dagu", "workflow": "a/b"`,
		"elsewhere": `"engine": "other", "workflow": "nope", "labels": {"Bad Key": "{name}"}`,
		"unparsed":  ours + `"fields": {"NAME": {"entity": {}}}`, // the workflows plugin's to report
	}
	want := map[string][]string{
		"names": {
			"error spec.fields.NAME.where: takes the value of GONE, which the DAG has no param for, so the field waits for it and takes nothing",
			"warning spec.labels.service: takes the value of NOPE, which the DAG has no param for, so no run has the label",
			"warning spec.prefill.LATER: the DAG has no param LATER, so nothing is filled in",
			"warning spec.steps[0].fields[1]: the DAG has no param MISSING, so the page does not show it",
		},
		"not text": {"error spec.fields.REPLICAS: the DAG's param REPLICAS is integer, not text"},
		"picker":   {"error spec.fields.ENV.picker.depends: the DAG has no param GONE"},
		"refs": {
			"error spec.labels.a: {values.NAME} holds an entity ref, such as component:default/x, and Dagu labels take no ':'; take a part of it with a pipe, such as {values.NAME|name}; no run of it starts until it is fixed",
			"error spec.labels.b: {entities.NAME.spec.system} holds an entity ref, such as system:default/x, and Dagu labels take no ':'; take a part of it with a pipe, such as {entities.NAME.spec.system|name}; no run of it starts until it is fixed",
			"error spec.labels.c: {spec.owner} holds an entity ref, such as group:default/x, and Dagu labels take no ':'; take a part of it with a pipe, such as {spec.owner|name}; no run of it starts until it is fixed",
			"error spec.labels.d: {values.NAME} holds an entity ref, such as component:default/x, and Dagu labels take no ':'; take a part of it with a pipe, such as {values.NAME|name}; no run of it starts until it is fixed",
			"error spec.labels.g: {spec.owner} holds an entity ref, such as group:default/x, and Dagu labels take no ':'; take a part of it with a pipe, such as {spec.owner|name}; no run of it starts until it is fixed",
		},
		"reads": {
			"warning spec.labels.b: reads the entity in ENV, which is not an entity field that takes one entity and does not discover, so no run has the label",
			"warning spec.labels.c: takes the value of GONE, which the DAG has no param for, so no run has the label",
			"warning spec.labels.c: reads the entity in GONE, which is not an entity field that takes one entity and does not discover, so no run has the label",
		},
		"labels":  {`error spec.labels: "Bad Key" is not a Dagu label key`},
		"no dag":  {"error spec.workflow: Dagu has no workflow nope, so the workflow can be neither described nor started"},
		"bad dag": {"error spec.workflow: not a DAG name"},
	}
	got := validateCall(t, wd, "load", specs)
	for _, name := range []string{"fine", "names", "not text", "picker", "picker ok", "reads", "refs", "labels", "no dag", "bad dag", "elsewhere", "unparsed"} {
		gs, ws := got[name], want[name]
		if len(gs) != len(ws) {
			t.Errorf("%s: %q, want %q", name, gs, ws)
			continue
		}
		for i, w := range ws {
			if !strings.HasPrefix(gs[i], w) {
				t.Errorf("%s[%d]: %q, want %q", name, i, gs[i], w)
			}
		}
	}
	// In a check the DAG may come with the change; Dagu down is a warning
	// either way, and nothing about its params.
	if got := validateCall(t, wd, "check", map[string]string{"no dag": specs["no dag"]}); len(got["no dag"]) != 1 || !strings.HasPrefix(got["no dag"][0], "warning spec.workflow: Dagu has no workflow nope") {
		t.Errorf("check: %q", got)
	}
	wd.hook = func(w http.ResponseWriter, r *http.Request) bool { w.WriteHeader(http.StatusBadGateway); return true }
	if got := validateCall(t, wd, "load", map[string]string{"names": specs["names"]}); len(got["names"]) != 1 || !strings.HasPrefix(got["names"][0], "warning spec.workflow: Dagu answered Bad Gateway, so the form fields") {
		t.Errorf("Dagu down: %q", got)
	}
}

// The problems name exactly what the engine refuses at run start: a
// where waiting for a field the DAG has not leaves its field refused
// whatever the form gives, and a label key Dagu would not take fails the
// run.
func TestValidateTiesStart(t *testing.T) {
	for _, tt := range []struct {
		spec, values string
		refused      bool
	}{
		{`"fields": {"NAME": {"entity": {"kinds": ["component"]}, "where": {"names": ["{values.GONE}"]}}}`, `{"NAME": "component:default/a", "ENV": "dev"}`, true},
		{`"labels": {"Bad Key": "{name}"}`, `{"NAME": "abc", "ENV": "dev"}`, true},
		{`"labels": {"service": "{values.NAME}"}`, `{"NAME": "abc", "ENV": "dev"}`, false},
	} {
		wd := newWorld(t)
		wd.entity = `{"kind": "Workflow", "metadata": {"name": "new-service", "namespace": "default"}, "spec": {` + ours + tt.spec + `}}`
		var errs int
		for _, p := range validateCall(t, wd, "load", map[string]string{"w": ours + tt.spec})["w"] {
			if strings.HasPrefix(p, "error ") {
				errs++
			}
		}
		rec := wd.call("POST", startPath, `{"id": "run-1", "values": `+tt.values+`}`)
		if refused := rec.Code >= 300; refused != tt.refused || (errs > 0) != refused {
			t.Errorf("%s: %d errors, start %d %s", tt.spec, errs, rec.Code, rec.Body)
		}
	}
}

// TestValidateLabelsAnnotation: of the kinds whose runs are shown, a labels
// annotation that cannot be used shows on the entity at its path, an error
// in a check and a warning when the catalog loads, which keeps the entity;
// a good one, another kind's and another plugin's have none.
func TestValidateLabelsAnnotation(t *testing.T) {
	wd := newWorld(t)
	wd.configure(t, map[string]any{"match": map[string]any{"kinds": []string{"Component", "workflow"}}, "kindLabels": map[string]any{"group": map[string]string{"team": "{name}"}}})
	if rec := wd.call("GET", "/_kigumi/cap/entity-validator.v1/kinds", ""); !strings.Contains(rec.Body.String(), `"items":["component","group","workflow"]`) {
		t.Fatalf("kinds: %s", rec.Body)
	}
	ent := func(kind, name, key, v string) string {
		return `{"kind": "` + kind + `", "metadata": {"name": "` + name + `", "namespace": "default", "annotations": {"` + key + `": "` + v + `"}}}`
	}
	const key = "kigumi/labels.workflow-dagu"
	body := `{"mode": "%s", "entities": [` + strings.Join([]string{
		ent("Component", "good", key, "service=legacy"),
		ent("Component", "bad", key, "nope=x"),
		ent("Group", "team", key, "team=a:b"),
		ent("System", "other-kind", key, "nope=x"),
		ent("Component", "other-plugin", "kigumi/labels.argo", "nope=x"),
	}, ",") + `]}`
	for mode, sev := range map[string]string{"load": "warning", "check": "error"} {
		rec := wd.call("POST", "/_kigumi/cap/entity-validator.v1/validate", strings.Replace(body, "%s", mode, 1))
		var ans struct {
			Items []struct {
				Ref      string
				Problems []validationProblem
			}
		}
		json.Unmarshal(rec.Body.Bytes(), &ans)
		got := map[string]string{}
		for _, it := range ans.Items {
			for _, p := range it.Problems {
				got[it.Ref] += p.Severity + " " + p.Field + ": " + p.Message
			}
		}
		want := map[string]string{
			"component:default/bad": sev + " metadata.annotations." + key + `: "nope" is not a label the runs of a component are found by (env, service); the entity's runs couldn't be listed`,
			"group:default/team":    sev + " metadata.annotations." + key + `: team: "a:b" is not a Dagu label value`,
		}
		if len(got) != len(want) {
			t.Errorf("%s: %q", mode, got)
		}
		for ref, w := range want {
			if !strings.HasPrefix(got[ref], w) {
				t.Errorf("%s %s: %q, want %q", mode, ref, got[ref], w)
			}
		}
	}
}
