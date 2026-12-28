package main

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

const validated2 = `apiVersion: kigumi/v1
kind: Group
metadata: {name: dev}
---
apiVersion: kigumi/v1
kind: Component
metadata: {name: good}
spec: {owner: dev}
---
apiVersion: kigumi/v1
kind: Component
metadata: {name: bad}
spec: {owner: dev, lifecycle: wrong}
---
apiVersion: kigumi/v1
kind: Group
metadata: {name: lifecycle-rules}
`

// lifecycleRule is a validator of components that says what is wrong with
// a lifecycle of "wrong", and warns of one missing.
func lifecycleRule(mode string, e map[string]any) []map[string]string {
	spec, _ := e["spec"].(map[string]any)
	switch spec["lifecycle"] {
	case "wrong":
		return []map[string]string{{"severity": "error", "message": "not a lifecycle", "field": "spec.lifecycle", "rule": "group:default/lifecycle-rules"}}
	case nil:
		return []map[string]string{{"severity": "warning", "message": "no lifecycle (" + mode + ")"}}
	}
	return nil
}

func problemsJSON(t *testing.T, s *server) string {
	t.Helper()
	return call(s, "GET", "/_kigumi/cap/catalog.v1/problems", "", testToken).Body.String()
}

// TestValidatorsOnLoad checks that the catalog asks each validator about
// the entities of its kinds after a load and shows the problems against
// them, keeps loading the entities, drops problems of entities gone, and
// says when a validator cannot be asked.
func TestValidatorsOnLoad(t *testing.T) {
	s, ft := newTestServer(t)
	c := coreOf(s)
	v := &testValidator{kinds: []string{"component"}, check: lifecycleRule}
	c.setValidator("lifecycles", v)
	root := t.TempDir()
	writeFile(t, root, "all.yaml", validated2)
	configure(t, s, root, "")

	want := testSource + `:all.yaml","line":10,"severity":"error","message":"not a lifecycle","entity":"component:default/bad","field":"spec.lifecycle","plugin":"lifecycles","rule":"group:default/lifecycle-rules"`
	eventually(t, "validation", func() bool { return strings.Contains(problemsJSON(t, s), want) })
	if b := problemsJSON(t, s); !strings.Contains(b, `"severity":"warning","message":"no lifecycle (load)","entity":"component:default/good","plugin":"lifecycles"}`) {
		t.Errorf("warning: %s", b)
	}
	// The entity's page shows them without its ref, with the rule linked
	// and who says so.
	for path, want := range map[string][]string{
		"/catalog/component/default/bad": {`k-banner k-tone-danger entity-problems`, `⚠ 1 error about this entity`,
			`<code>spec.lifecycle</code> not a lifecycle`,
			`rule <a href="/catalog/group/default/lifecycle-rules">Group default/lifecycle-rules</a> · lifecycles · ` + testSource + `:all.yaml, line 10`},
		"/catalog/component/default/good": {`k-banner k-tone-warning entity-problems`, `⚠ 1 warning about this entity`, `no lifecycle (load)
<span class="problem-by k-muted">lifecycles · `},
		"/catalog/problems": {`<a href="/catalog/component/default/bad">component:default/bad</a>`, `>Group default/lifecycle-rules</a>`},
	} {
		b := get(s, path).Body.String()
		for _, w := range want {
			if !strings.Contains(b, w) {
				t.Errorf("%s: no %q in\n%s", path, w, b)
			}
		}
		if strings.Contains(b, "component:default/bad: ") {
			t.Errorf("%s: problem repeats its entity", path)
		}
	}
	// Problems never keep an entity out.
	if s.index().get("component:default/bad") == nil {
		t.Error("an entity a validator objects to is not loaded")
	}
	// Only the kinds it names were sent.
	c.mu.Lock()
	sent := fmt.Sprint(v.sent)
	c.mu.Unlock()
	if strings.Contains(sent, "group:") || !strings.Contains(sent, "component:default/bad") {
		t.Errorf("sent %s", sent)
	}

	// An entity gone takes its problems with it, before the validator is
	// asked again.
	c.mu.Lock()
	v.status = 503
	c.mu.Unlock()
	writeFile(t, root, "all.yaml", strings.Split(validated2, "---\napiVersion: kigumi/v1\nkind: Component\nmetadata: {name: bad}")[0])
	ft.tick()
	if b := problemsJSON(t, s); strings.Contains(b, "component:default/bad") {
		t.Errorf("problems of an entity gone: %s", b)
	}
	// A validator that cannot be asked is a problem of its own.
	eventually(t, "unavailable validator", func() bool {
		return strings.Contains(problemsJSON(t, s), "entity validator lifecycles unavailable: 503 provider_unavailable")
	})
	if bad := c.bad; len(bad) > 0 {
		t.Errorf("requests that broke the rules: %v", bad)
	}
}

// TestValidatorsOnCheck checks that catalog.v1 check asks the validators
// about the proposed entities, in mode check, and fails when one cannot be
// asked.
func TestValidatorsOnCheck(t *testing.T) {
	s, _ := newTestServer(t)
	c := coreOf(s)
	v := &testValidator{kinds: []string{"component"}, check: lifecycleRule}
	c.setValidator("lifecycles", v)
	configure(t, s, t.TempDir(), "")

	files := func() string {
		b, _ := json.Marshal(map[string]any{"files": []map[string]string{{"name": "new.yaml", "content": validated2}}})
		return string(b)
	}
	check := func() []checkProblem {
		rec := call(s, "POST", "/_kigumi/cap/catalog.v1/check", files(), testToken)
		var out struct{ Problems []checkProblem }
		json.Unmarshal(rec.Body.Bytes(), &out)
		return out.Problems
	}
	got := map[string]bool{}
	for _, p := range check() {
		got[fmt.Sprintf("%s:%d: %s: %s", p.File, p.Line, p.Severity, p.Message)] = true
	}
	for _, want := range []string{
		"new.yaml:10: error: component:default/bad: spec.lifecycle: not a lifecycle (lifecycles, rule group:default/lifecycle-rules)",
		"new.yaml:5: warning: component:default/good: no lifecycle (check) (lifecycles)",
	} {
		if !got[want] {
			t.Errorf("missing %q in %v", want, got)
		}
	}
	c.mu.Lock()
	v.status = 503
	c.mu.Unlock()
	if ps := check(); len(ps) == 0 || ps[len(ps)-1].Severity != "error" || !strings.Contains(ps[len(ps)-1].Message, "entity validator lifecycles unavailable") {
		t.Errorf("unavailable validator: %v", ps)
	}
}

// TestValidatorCaller checks that the person who asked for a check is sent
// only to a validator that asks for the caller, only with the entities, and
// never when the catalog loads.
func TestValidatorCaller(t *testing.T) {
	s, _ := newTestServer(t)
	c := coreOf(s)
	rule := func(string, map[string]any) []map[string]string { return nil }
	asks := &testValidator{kinds: []string{"component"}, check: rule, needsCaller: true}
	plain := &testValidator{kinds: []string{"component"}, check: rule}
	c.setValidator("asks", asks)
	c.setValidator("plain", plain)
	root := t.TempDir()
	writeFile(t, root, "all.yaml", validated2)
	configure(t, s, root, "")
	seen := func(v *testValidator) []string {
		c.mu.Lock()
		defer c.mu.Unlock()
		return slices.Clone(v.callers)
	}
	eventually(t, "validation on load", func() bool { return len(seen(asks)) >= 2 && len(seen(plain)) >= 2 })
	files, _ := json.Marshal(map[string]any{"files": []map[string]string{{"name": "new.yaml", "content": validated2}}})
	call(s, "POST", "/_kigumi/cap/catalog.v1/check", string(files), testToken) // for no person
	for _, v := range []*testValidator{asks, plain} {
		if got := seen(v); slices.ContainsFunc(got, func(id string) bool { return id != "" }) {
			t.Fatalf("an identity was sent for no person: %q", got)
		}
	}
	n := len(seen(asks))
	rec := call(s, "POST", "/_kigumi/cap/catalog.v1/check", string(files), testToken, "X-Kigumi-Identity", "a.b.c")
	if got := seen(asks)[n:]; !slices.Equal(got, []string{"", "a.b.c"}) {
		t.Errorf("asks was sent %q (%d %s)", got, rec.Code, rec.Body)
	}
	if got := seen(plain); slices.Contains(got, "a.b.c") {
		t.Errorf("plain was sent the person: %q", got)
	}
}

// TestValidatorStarting checks that a validator still starting is not
// reported as unavailable after a load but asked soon after, while a check
// fails on it.
func TestValidatorStarting(t *testing.T) {
	soon := validateSoon
	validateSoon = 10 * time.Millisecond
	t.Cleanup(func() { validateSoon = soon })
	s, _ := newTestServer(t)
	c := coreOf(s)
	v := &testValidator{kinds: []string{"component"}, check: lifecycleRule, starting: true}
	c.setValidator("lifecycles", v)
	root := t.TempDir()
	writeFile(t, root, "all.yaml", validated2)
	configure(t, s, root, "")

	files, _ := json.Marshal(map[string]any{"files": []map[string]string{{"name": "new.yaml", "content": validated2}}})
	if b := call(s, "POST", "/_kigumi/cap/catalog.v1/check", string(files), testToken).Body.String(); !strings.Contains(b, `"severity":"error","message":"entity validator lifecycles unavailable`) {
		t.Errorf("check with a validator starting: %s", b)
	}
	time.Sleep(50 * time.Millisecond)
	if b := problemsJSON(t, s); strings.Contains(b, "lifecycles") {
		t.Errorf("a validator starting is reported: %s", b)
	}
	c.mu.Lock()
	v.starting = false
	c.mu.Unlock()
	eventually(t, "validation once started", func() bool { return strings.Contains(problemsJSON(t, s), `"message":"not a lifecycle"`) })
}

// A validator that is ready but gives no answer yet, such as one that has
// not read its rules, is reported, and asked again soon, not a minute later.
func TestValidatorNoAnswerYet(t *testing.T) {
	soon := validateSoon
	validateSoon = 10 * time.Millisecond
	t.Cleanup(func() { validateSoon = soon })
	s, _ := newTestServer(t)
	c := coreOf(s)
	v := &testValidator{kinds: []string{"component"}, check: lifecycleRule, status: 503}
	c.setValidator("lifecycles", v)
	root := t.TempDir()
	writeFile(t, root, "all.yaml", validated2)
	configure(t, s, root, "")
	eventually(t, "the validator reported", func() bool { return strings.Contains(problemsJSON(t, s), "entity validator lifecycles unavailable") })
	c.mu.Lock()
	v.status = 0
	c.mu.Unlock()
	eventually(t, "validation once it answers", func() bool {
		b := problemsJSON(t, s)
		return strings.Contains(b, `"message":"not a lifecycle"`) && !strings.Contains(b, "unavailable")
	})
}

// Validators get what each entity is inside, at any depth, which its JSON
// does not say: on load from the index; on check through the proposal
// first, which may move an entity, then the catalog.
func TestValidatorsGetAncestors(t *testing.T) {
	s, _ := newTestServer(t)
	c := coreOf(s)
	v := &testValidator{kinds: []string{"component"}, check: func(string, map[string]any) []map[string]string { return nil }}
	c.setValidator("rules", v)
	root := t.TempDir()
	writeFile(t, root, "all.yaml", `apiVersion: kigumi/v1
kind: Domain
metadata: {name: commerce}
---
apiVersion: kigumi/v1
kind: System
metadata: {name: billing}
spec: {domain: commerce}
---
apiVersion: kigumi/v1
kind: System
metadata: {name: other}
---
apiVersion: kigumi/v1
kind: Component
metadata: {name: pay}
spec: {system: billing}
---
apiVersion: kigumi/v1
kind: Component
metadata: {name: lone}
`)
	configure(t, s, root, "")
	last := func() map[string][]string {
		c.mu.Lock()
		defer c.mu.Unlock()
		if len(v.ancestors) == 0 {
			return nil
		}
		return v.ancestors[len(v.ancestors)-1]
	}
	eventually(t, "validation", func() bool { return last() != nil })
	if got := fmt.Sprint(last()); got != "map[component:default/pay:[system:default/billing domain:default/commerce]]" {
		t.Errorf("load: %s", got)
	}
	// The proposal moves billing out of commerce and lone into billing.
	b, _ := json.Marshal(map[string]any{"files": []map[string]string{{"name": "new.yaml", "content": `apiVersion: kigumi/v1
kind: System
metadata: {name: billing}
spec: {domain: other-domain}
---
apiVersion: kigumi/v1
kind: Component
metadata: {name: lone}
spec: {system: billing}
`}}})
	call(s, "POST", "/_kigumi/cap/catalog.v1/check", string(b), testToken)
	if got := fmt.Sprint(last()); got != "map[component:default/lone:[system:default/billing]]" {
		t.Errorf("check: %s", got)
	}
}
