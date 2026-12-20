package main

import (
	"io/fs"
	"strings"
	"testing"
)

// The pages know no engine: what an engine is called, links to and says comes
// from the engines' answers, so nothing in the pages may name one.
func TestWebNamesNoEngine(t *testing.T) {
	n := 0
	err := fs.WalkDir(webFS, "web", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		n++
		b, err := webFS.ReadFile(p)
		if err != nil {
			return err
		}
		if strings.Contains(strings.ToLower(string(b)), "dagu") {
			t.Errorf("%s names an engine", p)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if n < 8 {
		t.Errorf("only %d files read", n)
	}
	for _, name := range []string{"runs.js", "run.js", "logs.js"} {
		if _, ok := assets[name]; !ok {
			t.Errorf("%s is not served", name)
		}
	}
}

// An entity field is a <kigumi-picker> of the field picker, a picker field
// one of its picker; the control and the options endpoint it replaced are
// gone.
func TestFormUsesPicker(t *testing.T) {
	form := string(assets["form.js"].body)
	for _, want := range []string{`"kigumi-picker"`, `"kigumi:pick"`, "source: f.entity.source", "workflow:", `depends: f.entity.depends?.length ? f.entity.depends.join(" ")`, `type: "hidden", name: n`,
		// A picker field's picker is a source child, its parameters on it.
		`createElement("kigumi-picker-source")`, "Object.entries(p.params ?? {})", "f.picker?.unfilled", "f.picker?.depends"} {
		if !strings.Contains(form, want) {
			t.Errorf("form.js has no %s", want)
		}
	}
	// The dialog's frame draws the picker as the page does: no page to send the user to.
	if strings.Contains(form, "openPage") || strings.Contains(form, "Open the workflow") || strings.Contains(string(assets["tab.js"].body), "openPage") {
		t.Error("the form still has a way to open its page for an entity field")
	}
	if strings.Contains(form, "/options") || strings.Contains(form, "entityfield") {
		t.Error("form.js still uses the options endpoint or entityfield.js")
	}
	if _, ok := assets["entityfield.js"]; ok {
		t.Error("entityfield.js is served")
	}
	if strings.Contains(string(assets["workflows.css"].body), "wf-chip") {
		t.Error("workflows.css styles chips")
	}
}

// The run page shows its entity refs, who started it, the Workflow and the
// parameters that are refs, as <kigumi-entity-ref>s, the kit's one preview
// card, linking to their catalog pages.
func TestRunShowsEntityRefs(t *testing.T) {
	run := string(assets["run.js"].body)
	for _, want := range []string{
		`el("kigumi-entity-ref", null, { ref })`, "k.entityPath(ref)",
		"entityRef(this.kigumi, r.startedBy)", "entityRef(this.kigumi, r.workflow)", "refs(this.kigumi, v) ?? el(\"pre\", v)",
	} {
		if !strings.Contains(run, want) {
			t.Errorf("run.js has no %s", want)
		}
	}
	if strings.Contains(run, "by ${r.startedBy}") {
		t.Error("run.js still shows who started a run as text")
	}
}
