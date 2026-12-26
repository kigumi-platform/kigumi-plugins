package main

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

// legacy is a component whose labels annotation says v.
func legacy(v string) string {
	b, _ := json.Marshal(v)
	return `{"kind": "Component", "metadata": {"name": "legacy", "namespace": "default", "annotations": {"kigumi/labels.workflow-dagu": ` + string(b) + `}}}`
}

// The labels annotation replaces the values of the keys it names, and only
// those, in what finds the entity's runs; one that is wrong is an error, so
// nothing is asked of Dagu.
func TestRunsLabelsAnnotation(t *testing.T) {
	rw := newRunWorld(t)
	rw.configure(t, map[string]any{"entityLabels": map[string]string{"service": "{name}", "team": "{spec.team}"}})
	for v, want := range map[string]string{
		"service=legacy-receipts":              "service=legacy-receipts",
		" service = Legacy-Receipts ":          "service=legacy-receipts",
		"service=legacy-receipts,team=billing": "service=legacy-receipts,team=billing",
		// A label the entity has no field for, given by the annotation.
		"team=billing": "service=legacy,team=billing",
	} {
		rw.catalog["component/default/legacy"] = legacy(v)
		n := len(rw.d.seen)
		if code, body := rw.get(runsPath + "?entity=component:default/legacy"); code != 200 {
			t.Fatalf("%q: %d %s", v, code, body)
		}
		if len(rw.d.seen) == n {
			t.Fatalf("%q: Dagu not asked", v)
		}
		if got := rw.d.seen[len(rw.d.seen)-1].URL.Query().Get("labels"); got != want {
			t.Errorf("%q: asked labels %q, want %q", v, got, want)
		}
	}
	for v, why := range map[string]string{
		"service":                             "is not key=value",
		"nope=x":                              "is not a label the runs of a component are found by (service, team)",
		"service=not ok":                      "is not a Dagu label value",
		"service=a:b":                         "is not a Dagu label value",
		"service=a,service=b":                 "service is given twice",
		"service=legacy-receipts,,":           "is not key=value",
		"service=" + strings.Repeat("x", 256): "is not a Dagu label value",
	} {
		rw.catalog["component/default/legacy"] = legacy(v)
		n := len(rw.d.seen)
		code, body := rw.get(runsPath + "?entity=component:default/legacy")
		if code != 422 || !strings.Contains(body, "bad_label") || !strings.Contains(body, "metadata.annotations.kigumi/labels.workflow-dagu") || !strings.Contains(body, why) || len(rw.d.seen) != n {
			t.Errorf("%q: %d %s, Dagu asked %d times", v, code, body, len(rw.d.seen)-n)
		}
	}
	// Another plugin's annotation is not this one's.
	rw.catalog["component/default/legacy"] = strings.Replace(legacy("service=x"), "labels.workflow-dagu", "labels.argo", 1)
	if _, body := rw.get(runsPath + "?entity=component:default/legacy"); strings.Contains(body, "bad_label") || rw.d.seen[len(rw.d.seen)-1].URL.Query().Get("labels") != "service=legacy" {
		t.Errorf("another plugin's annotation was read: %s", body)
	}
	// labelsAnnotation names another key.
	rw.configure(t, map[string]any{"labelsAnnotation": "acme.com/dagu-labels"})
	rw.catalog["component/default/legacy"] = strings.Replace(legacy("service=acme"), "kigumi/labels.workflow-dagu", "acme.com/dagu-labels", 1)
	rw.get(runsPath + "?entity=component:default/legacy")
	if got := rw.d.seen[len(rw.d.seen)-1].URL.Query().Get("labels"); got != "service=acme" {
		t.Errorf("labelsAnnotation: asked %q", got)
	}
}

func TestLabelsAnnotationConfig(t *testing.T) {
	for v, ok := range map[string]bool{
		"kigumi/labels.workflow-dagu": true, "acme.com/dagu-labels": true, "dagu-labels": true,
		"kigumi/workflow-dagu-labels": false, "kigumi/labels.": false, "a b": false, "acme.com/": false, "/x": false,
	} {
		raw, _ := json.Marshal(map[string]any{"url": "http://x", "labelsAnnotation": v})
		if _, err := readConfig(raw); (err == nil) != ok {
			t.Errorf("%q: %v", v, err)
		}
	}
	s := newServer(testToken, testDB(t, t.TempDir()))
	if err := s.applyConfig([]byte(`{"url": "http://x"}`)); err != nil || s.cfg.Load().labelsAnnotation != "kigumi/labels.workflow-dagu" {
		t.Errorf("default: %v %q", err, s.cfg.Load().labelsAnnotation)
	}
}

// A run started for an entity gets the labels its runs are found by, and
// for an instance those of what it is an instance of, so it shows on both
// pages without the Workflow saying so; the Workflow's own labels and the
// configured ones still win.
func TestStartStampsLabels(t *testing.T) {
	const (
		instance  = `{"kind": "Instance", "metadata": {"name": "abc-prod", "namespace": "default"%s}, "spec": {"instanceOf": "component:default/abc"}}`
		component = `{"kind": "Component", "metadata": {"name": "abc", "namespace": "default"}}`
	)
	annotated := func(v string) string {
		return strings.Replace(instance, "%s", `, "annotations": {"kigumi/labels.workflow-dagu": "`+v+`"}`, 1)
	}
	plain := strings.Replace(instance, "%s", "", 1)
	for _, c := range []struct {
		what, instance, component, own string
		want                           []string
		code                           int
	}{
		{"instance and component", plain, component, "", []string{"comp=abc", "service=abc-prod"}, 201},
		{"annotation", annotated("service=legacy"), component, "", []string{"comp=abc", "service=legacy"}, 201},
		{"component not readable", plain, "403", "", []string{"service=abc-prod"}, 201},
		{"Workflow's own win", plain, component, `{"service": "{values.NAME}"}`, []string{"comp=abc", "service=abc"}, 201},
		{"bad annotation", annotated("nope=x"), component, "", nil, 422},
	} {
		wd := newWorld(t)
		wd.catalog = map[string]string{"instance/default/abc-prod": c.instance, "component/default/abc": c.component}
		if c.own != "" {
			wd.entity = strings.Replace(workflowEntity, `"engine":`, `"labels": `+c.own+`, "engine":`, 1)
		}
		wd.configure(t, map[string]any{"labels": nil, "entityLabels": map[string]string{"service": "{name}"},
			"kindLabels": map[string]any{"component": map[string]string{"comp": "{name}"}},
			"match":      map[string]any{"kinds": []string{"component", "instance"}}})
		rec := wd.call("POST", startPath, `{"id": "run-1", "values": {"NAME": "abc"}, "entity": "instance:default/abc-prod"}`)
		if rec.Code != c.code {
			t.Errorf("%s: %d %s", c.what, rec.Code, rec.Body)
			continue
		}
		if c.code != 201 {
			if !strings.Contains(rec.Body.String(), "bad_label") || len(wd.started) != 0 {
				t.Errorf("%s: %s, started %d", c.what, rec.Body, len(wd.started))
			}
			continue
		}
		var labels []string
		for _, l := range wd.started[0]["labels"].([]any) {
			if s := l.(string); !strings.HasPrefix(s, "started-by=") && !strings.HasPrefix(s, "kigumi-") {
				labels = append(labels, s)
			}
		}
		if !slices.Equal(labels, c.want) {
			t.Errorf("%s: labels %q, want %q", c.what, labels, c.want)
		}
	}
	// An entity match does not select gets none: its runs are not shown.
	wd := newWorld(t)
	wd.catalog = map[string]string{"instance/default/abc-prod": plain, "component/default/abc": component}
	wd.configure(t, map[string]any{"labels": nil, "entityLabels": map[string]string{"service": "{name}"}, "match": map[string]any{"kinds": []string{"workflow"}}})
	if rec := wd.call("POST", startPath, `{"id": "run-1", "values": {"NAME": "abc"}, "entity": "instance:default/abc-prod"}`); rec.Code != 201 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if got, _ := json.Marshal(wd.started[0]["labels"]); strings.Contains(string(got), "service=") {
		t.Errorf("outside match: %s", got)
	}
}
