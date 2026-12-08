package workflowruns_test

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/workflowruns"
	"kigumi.sadman.xyz/kigumi/spec"
)

type doc struct {
	Components struct {
		Schemas map[string]struct {
			Enum       []string `yaml:"enum"`
			Properties struct {
				Trigger struct {
					Enum []string `yaml:"enum"`
				} `yaml:"trigger"`
				Lines struct {
					MaxItems int `yaml:"maxItems"`
					Items    struct {
						MaxLength int `yaml:"maxLength"`
					} `yaml:"items"`
				} `yaml:"lines"`
			} `yaml:"properties"`
		} `yaml:"schemas"`
	} `yaml:"components"`
}

func contract(t *testing.T) doc {
	t.Helper()
	b, err := spec.FS.ReadFile("capabilities/workflow.v1/openapi.yml")
	if err != nil {
		t.Fatal(err)
	}
	var d doc
	if err := yaml.Unmarshal(b, &d); err != nil {
		t.Fatal(err)
	}
	return d
}

// TestTiedToContract fails when a constant or limit drifts from workflow.v1.
func TestTiedToContract(t *testing.T) {
	s := contract(t).Components.Schemas
	for name, got := range map[string][]string{
		"RunStatus":  workflowruns.Statuses,
		"StepStatus": workflowruns.StepStatuses,
		"RunAction":  workflowruns.Actions,
	} {
		if len(s[name].Enum) == 0 || !slices.Equal(s[name].Enum, got) {
			t.Errorf("%s: spec %v, sdk %v", name, s[name].Enum, got)
		}
	}
	if got, want := workflowruns.Triggers, s["RunInfo"].Properties.Trigger.Enum; len(want) == 0 || !slices.Equal(got, want) {
		t.Errorf("RunInfo.trigger: spec %v, sdk %v", want, got)
	}
	lp := s["LogPage"].Properties.Lines
	if lp.MaxItems != workflowruns.MaxLogLines {
		t.Errorf("MaxLogLines %d, spec %d", workflowruns.MaxLogLines, lp.MaxItems)
	}
	if lp.Items.MaxLength != workflowruns.MaxLineBytes {
		t.Errorf("MaxLineBytes %d, spec %d", workflowruns.MaxLineBytes, lp.Items.MaxLength)
	}
}

func TestPermissions(t *testing.T) {
	want := map[string]string{
		"stop": "workflow.run.stop", "cancel": "workflow.run.stop",
		"retry": "workflow.run.start", "rerun": "workflow.run.start",
		"delete": "workflow.run.delete",
	}
	for _, a := range workflowruns.Actions {
		p, ok := workflowruns.Permission(a)
		if !ok || p != want[a] {
			t.Errorf("Permission(%s) = %q, %v; want %q", a, p, ok, want[a])
		}
	}
	if p, ok := workflowruns.Permission("explode"); ok || p != "" {
		t.Errorf("unknown action got %q, %v", p, ok)
	}
	for _, p := range []string{workflowruns.PermRunRead, workflowruns.PermLogRead, workflowruns.PermRunStart, workflowruns.PermRunStop, workflowruns.PermRunDelete} {
		verb := p[strings.LastIndex(p, ".")+1:]
		if !strings.HasPrefix(p, "workflow.") || !slices.Contains(spec.PermissionVerbs, verb) {
			t.Errorf("%s is not workflow.<noun>.<verb> with a spec verb", p)
		}
	}
}

func TestEntitiesDedupeOrder(t *testing.T) {
	var e workflowruns.Entities
	e.Add("component:default/a")
	e.Add("component:default/b")
	e.Add("component:default/a")
	cx := workflowruns.Context(nil, "", &e, nil)
	got, _ := json.Marshal(cx["entities"])
	if string(got) != `[{"ref":"component:default/a"},{"ref":"component:default/b"}]` {
		t.Errorf("entities = %s", got)
	}
}

func TestContext(t *testing.T) {
	cx := workflowruns.Context([]string{"a=b", "c=d=e", "bare"}, "", nil, nil)
	if len(cx) != 1 {
		t.Errorf("keys %v, want labels only", cx)
	}
	lm := cx["labels"].(map[string]string)
	if lm["a"] != "b" || lm["c"] != "d=e" || lm["bare"] != "" || len(lm) != 3 {
		t.Errorf("labels %v", lm)
	}
	if cx := workflowruns.Context(nil, "", &workflowruns.Entities{}, map[string]any{}); len(cx) != 1 {
		t.Errorf("empty parts present: %v", cx)
	}
	var e workflowruns.Entities
	e.Add("component:default/x")
	cx = workflowruns.Context(nil, "component:default/t", &e, map[string]any{"f": 1})
	if got, _ := json.Marshal(cx["target"]); string(got) != `{"ref":"component:default/t"}` {
		t.Errorf("target %s", got)
	}
	for _, k := range []string{"labels", "target", "entities", "fields"} {
		if _, ok := cx[k]; !ok {
			t.Errorf("missing %s", k)
		}
	}
}

func lines(n int) []string {
	l := make([]string, n)
	for i := range l {
		l[i] = "l"
	}
	l[0], l[n-1] = "first", "last"
	return l
}

func ptr(i int) *int { return &i }

func TestPage(t *testing.T) {
	all := lines(2500)
	p := workflowruns.Page(all, nil)
	if p.From != 1500 || len(p.Lines) != 1000 || p.Total != 2500 || p.Lines[999] != "last" {
		t.Errorf("tail: from %d n %d total %d", p.From, len(p.Lines), p.Total)
	}
	p = workflowruns.Page(all, ptr(0))
	if p.From != 0 || len(p.Lines) != 1000 || p.Lines[0] != "first" {
		t.Errorf("offset 0: from %d n %d", p.From, len(p.Lines))
	}
	p = workflowruns.Page(all, ptr(2400))
	if p.From != 2400 || len(p.Lines) != 100 || p.Lines[99] != "last" {
		t.Errorf("offset 2400: from %d n %d", p.From, len(p.Lines))
	}
	p = workflowruns.Page(all, ptr(9999))
	if p.From != 2500 || len(p.Lines) != 0 || p.Total != 2500 || p.Lines == nil {
		t.Errorf("past end: %+v", p)
	}
	if p = workflowruns.Page(all, ptr(-3)); p.From != 0 {
		t.Errorf("negative offset: from %d", p.From)
	}
	p = workflowruns.Page(lines(3), nil)
	if p.From != 0 || len(p.Lines) != 3 {
		t.Errorf("short log: %+v", p)
	}
	if p = workflowruns.Page(nil, nil); p.Lines == nil || p.Total != 0 || p.From != 0 {
		t.Errorf("empty: %+v", p)
	}
	b, _ := json.Marshal(workflowruns.Page([]string{"x"}, nil))
	if string(b) != `{"from":0,"lines":["x"],"total":1}` {
		t.Errorf("json %s", b)
	}
}

func TestPageCutsLines(t *testing.T) {
	max := workflowruns.MaxLineBytes
	// "é" is two bytes; one ASCII byte first puts the cut inside a character.
	long := "a" + strings.Repeat("é", max)
	got := workflowruns.Page([]string{long, "short", strings.Repeat("b", max)}, nil).Lines
	if len(got[0]) != max-1 || strings.Contains(got[0], "�") || !strings.HasSuffix(got[0], "é") {
		t.Errorf("multibyte cut gave %d bytes", len(got[0]))
	}
	if got[1] != "short" || len(got[2]) != max {
		t.Errorf("lines within the limit changed: %d", len(got[2]))
	}
	if got := workflowruns.Page([]string{strings.Repeat("b", max+5)}, nil).Lines[0]; len(got) != max {
		t.Errorf("ascii cut gave %d", len(got))
	}
}

func TestLines(t *testing.T) {
	for in, want := range map[string][]string{
		"":         {},
		"a\nb\n":   {"a", "b"},
		"a\r\nb":   {"a", "b"},
		"a\n\nb\n": {"a", "", "b"},
	} {
		if got := workflowruns.Lines(in); !slices.Equal(got, want) {
			t.Errorf("Lines(%q) = %q, want %q", in, got, want)
		}
	}
}
