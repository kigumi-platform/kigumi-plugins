package main

import (
	"slices"
	"testing"
)

// A page links a problem's entity and rule only when the user may read
// them, and names a rule it cannot link as its kind and name all the same,
// or by its ref when the catalog has no such entity.
func TestProblemRows(t *testing.T) {
	ent := &Entity{APIVersion: "kigumi/v1", Kind: "Component", Metadata: Metadata{Name: "c", Namespace: "default"}, Spec: map[string]any{}}
	rule := &Entity{APIVersion: "kigumi/v1", Kind: "Group", Metadata: Metadata{Name: "r", Namespace: "ops"}, Spec: map[string]any{}}
	x := buildIndex([]*Entity{ent, rule}, nil)
	ps := []Problem{
		{Severity: "warning", Message: "m", Entity: "component:default/c", Rule: "group:ops/r"},
		{Severity: "error", Message: "m", Entity: "component:default/c", Rule: "group:ops/gone"},
		{Severity: "warning", Message: "m"},
	}
	type got struct{ entity, ruleHref, ruleName string }
	for name, c := range map[string]struct {
		rs   *readSet
		want []got
	}{
		"all readable": {&readSet{}, []got{
			{"/catalog/component/default/c", "/catalog/group/ops/r", "Group ops/r"},
			{"/catalog/component/default/c", "", "group:ops/gone"},
			{"", "", ""},
		}},
		"rule not readable": {&readSet{enforced: true, ok: map[string]bool{"component:default/c": true}}, []got{
			{"/catalog/component/default/c", "", "Group ops/r"},
			{"/catalog/component/default/c", "", "group:ops/gone"},
			{"", "", ""},
		}},
		"entity not readable": {&readSet{enforced: true, ok: map[string]bool{"group:ops/r": true}}, []got{
			{"", "/catalog/group/ops/r", "Group ops/r"},
			{"", "", "group:ops/gone"},
			{"", "", ""},
		}},
	} {
		rows := rowsOf("/catalog", x, c.rs, ps)
		var g []got
		for _, r := range rows {
			g = append(g, got{r.EntityHref, r.RuleHref, r.RuleName})
		}
		if !slices.Equal(g, c.want) {
			t.Errorf("%s: %v, want %v", name, g, c.want)
		}
	}
}

// The banner counts errors first, and is a danger with any error.
func TestProblemRowsSummary(t *testing.T) {
	row := func(sev string) problemRow { return problemRow{Problem: Problem{Severity: sev}} }
	for _, c := range []struct {
		rows      problemRows
		sum, tone string
	}{
		{problemRows{row("warning")}, "1 warning", "warning"},
		{problemRows{row("warning"), row("error"), row("warning")}, "1 error, 2 warnings", "danger"},
		{problemRows{row("error"), row("error")}, "2 errors", "danger"},
	} {
		if s, tone := c.rows.Summary(), c.rows.Tone(); s != c.sum || tone != c.tone {
			t.Errorf("%v: %q %q, want %q %q", c.rows, s, tone, c.sum, c.tone)
		}
	}
}
