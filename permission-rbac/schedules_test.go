package main

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"
)

// freezeEnt is a Schedule active on 2027-03-01 from 09:00 to 18:00 Tokyo time.
func freezeEnt(ns, name string) map[string]any {
	return ent("Schedule", ns, name, map[string]any{"owner": "platform", "timezone": "Asia/Tokyo",
		"periods": []any{map[string]any{"start": "2027-03-01T09:00", "end": "2027-03-01T18:00"}}})
}

var (
	inFreeze  = time.Date(2027, 3, 1, 1, 0, 0, 0, time.UTC) // 10:00 in Tokyo
	outFreeze = time.Date(2027, 3, 1, 10, 0, 0, 0, time.UTC)
)

func clockAt(t time.Time) func() time.Time { return func() time.Time { return t } }

func TestActiveDuring(t *testing.T) {
	f := newFakeCatalog(t)
	f.set(freezeEnt("default", "change-freeze"), freezeEnt("kigumi-system", "freeze"),
		ent("Schedule", "default", "broken", map[string]any{"owner": "platform", "timezone": "Nowhere/City"}))
	set, _, _, err := f.client().schedules(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	ps := &PolicySet{schedules: set}
	for _, c := range []struct {
		ref    string
		at     time.Time
		active bool
		err    string
	}{
		{"change-freeze", inFreeze, true, ""},
		{"change-freeze", outFreeze, false, ""},
		{"schedule:default/change-freeze", inFreeze, true, ""},
		{"Schedule:change-freeze", inFreeze, true, ""},
		{"kigumi-system/freeze", inFreeze, true, ""},
		{"freeze", inFreeze, false, "the catalog has no schedule:default/freeze"},
		{"group:change-freeze", inFreeze, false, "group:default/change-freeze is not a Schedule"},
		{"broken", inFreeze, false, "schedule:default/broken cannot be read"},
		{"", inFreeze, false, "not a Schedule ref"},
		{"a/b/c", inFreeze, false, "not a Schedule ref"},
	} {
		active, err := ps.activeDuring(c.ref, c.at)
		if active != c.active || (err == nil) != (c.err == "") || err != nil && !strings.Contains(err.Error(), c.err) {
			t.Errorf("%q at %v: %v %v, want %v %q", c.ref, c.at, active, err, c.active, c.err)
		}
	}
	if _, err := (&PolicySet{}).activeDuring("change-freeze", inFreeze); err == nil || !strings.Contains(err.Error(), "unavailable") {
		t.Errorf("without Schedules: %v", err)
	}
}

// The change-freeze example of docs/policies.md does what it says.
func TestActiveDuringDocExample(t *testing.T) {
	b, err := os.ReadFile("docs/policies.md")
	if err != nil {
		t.Fatal(err)
	}
	doc := string(b)
	i := strings.Index(doc, "kind: Policy\nmetadata: {name: change-freeze}")
	if i < 0 {
		t.Fatal("docs/policies.md has no change-freeze example")
	}
	start := strings.LastIndex(doc[:i], "```yaml\n") + len("```yaml\n")
	end := i + strings.Index(doc[i:], "```")
	allowAll := "apiVersion: rbac.kigumi/v1\nkind: Role\nmetadata: {name: r}\nspec: {permissions: [workflow.run.start]}\n---\n" +
		"apiVersion: rbac.kigumi/v1\nkind: RoleBinding\nmetadata: {name: b}\nspec: {role: r, subjects: [\"*\"]}\n---\n"
	docs, probs := ParseDocuments("t.yaml", []byte(allowAll+doc[start:end]))
	if len(probs) > 0 {
		t.Fatal(probs)
	}
	ps, probs := Build(docs)
	if len(probs) > 0 || !ps.needsSchedules() {
		t.Fatalf("problems %v, needs Schedules %v", probs, ps.needsSchedules())
	}
	f := newFakeCatalog(t)
	f.set(freezeEnt("kigumi-system", "change-freeze"))
	set, _, _, _ := f.client().schedules(context.Background())
	if p := ps.useSchedules(set); len(p) > 0 {
		t.Fatal(p)
	}
	// A run for an entity with env, or a run whose own labels have it.
	run := func(env string) Check {
		return Check{Permission: "workflow.run.start", Resource: &Resource{Type: "catalog-entity", Ref: "workflow:default/deploy"},
			Context: map[string]any{"target": map[string]any{"metadata": map[string]any{"labels": map[string]any{"env": env}}}}}
	}
	labelled := func(env string) Check {
		return Check{Permission: "workflow.run.start", Resource: &Resource{Type: "catalog-entity", Ref: "workflow:default/deploy"},
			Context: map[string]any{"labels": map[string]any{"env": env}}}
	}
	dev, rm := member("dev"), member("release-managers")
	for _, c := range []struct {
		at    time.Time
		id    Identity
		check Check
		allow bool
	}{
		{inFreeze, dev, run("prod"), false},
		{outFreeze, dev, run("prod"), true},
		{inFreeze, rm, run("prod"), true},
		{inFreeze, dev, run("staging"), true},
		{inFreeze, dev, labelled("prod"), false},
		{inFreeze, dev, labelled("staging"), true},
		{inFreeze, dev, Check{Permission: "workflow.run.start"}, true}, // may they start at all: no run yet
	} {
		ps.clock = clockAt(c.at)
		if r := ps.Decide(c.id, c.check, nil); r.Allow != c.allow {
			t.Errorf("%v %v %v: %+v", c.at, c.id.Groups, c.check.Context, r)
		}
	}
	// Without the Schedules the deny rule errors, and so denies.
	ps.useSchedules(nil)
	ps.clock = clockAt(outFreeze)
	if r := ps.Decide(dev, run("prod"), nil); r.Allow || r.Reason != "policy/change-freeze#0" {
		t.Errorf("Schedules unavailable: %+v", r)
	}
}

// now is the time of the check, the same one activeDuring reads.
func TestNow(t *testing.T) {
	doc := "apiVersion: rbac.kigumi/v1\nkind: Policy\nmetadata: {name: p}\nspec:\n  rules:\n    - effect: allow\n      subjects: [\"*\"]\n" +
		"      permissions: [a.b]\n      when: 'now < timestamp(\"2027-01-31T00:00:00Z\")'\n"
	docs, _ := ParseDocuments("t.yaml", []byte(doc))
	ps, probs := Build(docs)
	if len(probs) > 0 {
		t.Fatal(probs)
	}
	ps.clock = clockAt(time.Date(2027, 1, 30, 23, 59, 0, 0, time.UTC))
	if !allowed(ps, member("x")) {
		t.Error("before the end: denied")
	}
	ps.clock = clockAt(time.Date(2027, 1, 31, 0, 0, 0, 0, time.UTC))
	if allowed(ps, member("x")) {
		t.Error("at the end: allowed")
	}
}

func scheduleRequests(f *fakeCatalog) int {
	n := 0
	for _, r := range f.seen() {
		if strings.Contains(r, "kind=schedule") {
			n++
		}
	}
	return n
}

func TestSchedulesLoader(t *testing.T) {
	f := newFakeCatalog(t)
	f.set(freezeEnt("default", "change-freeze"))
	dir := t.TempDir()
	policy := func(ref string) string {
		return "apiVersion: rbac.kigumi/v1\nkind: Role\nmetadata: {name: r}\nspec: {permissions: [a.b]}\n---\n" +
			"apiVersion: rbac.kigumi/v1\nkind: RoleBinding\nmetadata: {name: b}\nspec: {role: r, subjects: [\"*\"]}\n---\n" +
			"apiVersion: rbac.kigumi/v1\nkind: Policy\nmetadata: {name: p}\nspec:\n  rules:\n    - effect: deny\n      subjects: [\"*\"]\n" +
			"      permissions: [a.b]\n      when: 'activeDuring(\"" + ref + "\")'\n"
	}
	write(t, dir+"/p.yaml", "apiVersion: rbac.kigumi/v1\nkind: Role\nmetadata: {name: r}\nspec: {permissions: [a.b]}\n")
	l := newLoader(dir)
	l.core = f.client()
	ctx := context.Background()
	l.Reload(ctx)
	if n := scheduleRequests(f); n != 0 {
		t.Errorf("%d Schedule requests without activeDuring", n)
	}
	denied := func(at time.Time) bool {
		ps := l.Current()
		ps.clock = clockAt(at)
		return !allowed(ps, member("x"))
	}
	// Calling activeDuring starts reading Schedules on that very reload.
	write(t, dir+"/p.yaml", policy("change-freeze"))
	if !l.Reload(ctx) || len(l.Problems()) != 0 || scheduleRequests(f) == 0 || !denied(inFreeze) || denied(outFreeze) {
		t.Fatalf("activeDuring not applied: %v", l.Problems())
	}
	if l.Reload(ctx) {
		t.Error("reloaded without a change")
	}
	// The Schedule changes: picked up on the next poll.
	moved := freezeEnt("default", "change-freeze")
	moved["spec"].(map[string]any)["periods"] = []any{map[string]any{"start": "2027-03-01T18:00", "end": "2027-03-01T20:00"}}
	f.set(moved)
	if !l.Reload(ctx) || denied(inFreeze) || !denied(outFreeze) {
		t.Error("changed Schedule not picked up")
	}
	// A Schedule the catalog does not have: a problem, the set still loads,
	// and the deny rule denies.
	write(t, dir+"/p.yaml", policy("gone")+"# grown\n")
	l.Reload(ctx)
	p := l.Problems()
	if len(p) != 1 || !strings.Contains(p[0].Message, `Policy "p" rule 0: activeDuring("gone"): the catalog has no schedule:default/gone`) || p[0].Line == 0 {
		t.Fatalf("problems %v", p)
	}
	if !strings.Contains(l.Current().Policies[0].Rules[0].When, "gone") || !denied(inFreeze) {
		t.Error("the set with a missing Schedule not loaded, or not denying")
	}
	// An incomplete catalog keeps the Schedules last read, with a problem.
	write(t, dir+"/p.yaml", policy("change-freeze")+"# again\n")
	l.Reload(ctx)
	f.setIncomplete(true)
	f.set()
	l.Reload(ctx)
	if p := l.Problems(); len(p) != 1 || p[0].Source != schedulesSource || !strings.Contains(p[0].Message, "keeping the Schedules") || !denied(outFreeze) {
		t.Errorf("incomplete: %v", p)
	}
	// The catalog fails: a problem, and activeDuring errors, so the deny
	// rule denies at any time.
	f.setIncomplete(false)
	f.fail(500, "x")
	l.Reload(ctx)
	if p := l.Problems(); len(p) != 1 || p[0].Source != schedulesSource || !strings.Contains(p[0].Message, "Schedules unavailable") || !denied(outFreeze) {
		t.Errorf("failure: %v", p)
	}
	if l.Reload(ctx) {
		t.Error("a persisting failure counted as a change")
	}
	// No condition calls activeDuring any more: no problem about Schedules.
	write(t, dir+"/p.yaml", "apiVersion: rbac.kigumi/v1\nkind: Role\nmetadata: {name: r}\nspec: {permissions: [a.b]}\n")
	if !l.Reload(ctx) || len(l.Problems()) != 0 {
		t.Errorf("Schedules no longer used: %v", l.Problems())
	}
}
