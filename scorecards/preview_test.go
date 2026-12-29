package main

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/facts"
)

const cardRef = cardKind + ":kigumi-system/c"

// A new scorecard tells how many entities it would put at each level.
func TestPreviewNew(t *testing.T) {
	scan := &source{name: "scan", facts: []facts.Fact{offer("v.critical", facts.Number)}, values: map[string]obj{
		"component:default/a": {"v.critical": 0.0}, "component:default/b": {"v.critical": 3.0}}}
	h := newHarness(t, scan)
	h.core.set(comp("default", "a", nil), comp("default", "b", nil), comp("team-a", "c", nil), comp("team-a", "d", obj{"lifecycle": "x"}),
		ent("kigumi/v1", "User", "default", "bob", obj{}))
	card := scorecard("kigumi-system", "c", nil, chk("t", "bronze", "true"), chk("v", "silver", "facts.v.critical == 0"), chk("l", "gold", "has(entity.spec.lifecycle)"))
	has(t, "new", h.validate("check", card)[cardRef], "warning : merged, this scorecard would rate 4 entities now in the catalog: 3 Bronze, 1 Silver; 2 of them have checks that are unknown now.")
	// A team's is for its own namespace.
	card["metadata"].(obj)["namespace"] = "team-a"
	has(t, "a team's", h.validate("check", card)[cardKind+":team-a/c"], "would rate 2 entities now in the catalog: 2 Bronze")
	card["spec"].(obj)["match"] = obj{"kinds": []any{"component"}, "namespaces": []any{"default"}}
	has(t, "another's", h.validate("check", card)[cardKind+":team-a/c"], "would rate nothing now in the catalog.")
	// As the catalog loads, there is nothing to tell.
	has(t, "load", h.validate("load", card)[cardKind+":team-a/c"])
}

func TestPreviewChange(t *testing.T) {
	h := newHarness(t)
	es := []obj{scorecard("kigumi-system", "c", nil, chk("t", "bronze", "true"), chk("l", "silver", "has(entity.spec.lifecycle)"), chk("s", "gold", "has(entity.spec.system)")),
		exemptionOf("kigumi-system", "x", "kigumi-system/c", "2026-12-31", []any{"l"}, "old")}
	for i := range 250 { // several pages
		es = append(es, comp("default", fmt.Sprintf("n%03d", i), nil))
	}
	es = append(es, comp("team-a", "l", obj{"lifecycle": "x"}), comp("team-a", "both", obj{"lifecycle": "x", "system": "y"}), comp("team-a", "old", nil))
	h.core.set(es...)
	card := func(extra obj, checks ...obj) obj { return scorecard("kigumi-system", "c", extra, checks...) }
	bronze, silver, gold := chk("t", "bronze", "true"), chk("l", "silver", "has(entity.spec.lifecycle)"), chk("s", "gold", "has(entity.spec.system)")
	has(t, "same", h.validate("check", card(nil, bronze, silver, gold))[cardRef])
	has(t, "easier", h.validate("check", card(nil, bronze, chk("l", "silver", "true"), gold))[cardRef], "would change the level of 250 entities (250 up), 250 in default.")
	has(t, "harder", h.validate("check", card(nil, chk("t", "bronze", "false"), silver, gold))[cardRef], "would change the level of 253 entities (253 down), 250 in default, 3 in team-a.")
	only := obj{"match": obj{"kinds": []any{"component"}, "namespaces": []any{"team-a"}}}
	has(t, "fewer", h.validate("check", card(only, bronze, silver, gold))[cardRef], "would no longer rate 250 entities.")
	// A check that starts later changes nothing yet.
	later := chk("n", "bronze", "false")
	later["startsOn"] = "2026-07-01"
	has(t, "later", h.validate("check", card(nil, bronze, silver, gold, later))[cardRef])
	// An exemption that names a check that goes.
	has(t, "exemption", h.validate("check", card(nil, bronze, gold, chk("l2", "silver", "has(entity.spec.lifecycle)")))[cardRef],
		`error : merged, 1 exemption now in the catalog would no longer be applied, 1 in kigumi-system: "l" is not a check of the scorecard`, "1 down")
	// What the change has itself is not counted.
	has(t, "in the change", h.validate("check", card(nil, bronze, chk("l", "silver", "true"), gold), comp("default", "n000", nil))[cardRef], "249 entities")
}

// A scale's change is told where the scale is, for all that use it.
func TestPreviewScale(t *testing.T) {
	h := newHarness(t)
	use := func(ns, name string) obj {
		return scorecard(ns, name, obj{"method": "score", "scale": obj{"ref": "kigumi-system/s"}}, chk("a", "", "true"), chk("b", "", `entity.metadata.name == "x"`), chk("c", "high", "true"))
	}
	h.core.set(ratingScale("kigumi-system", "s", lvl("low", 10), lvl("high", 90)), use("kigumi-system", "c"), use("team-a", "d"), comp("team-a", "x", nil), comp("team-a", "y", nil), comp("default", "z", nil))
	ref := scaleKind + ":kigumi-system/s"
	title := lvl("high", 90)
	title["title"] = "Better"
	has(t, "a new title", h.validate("check", ratingScale("kigumi-system", "s", lvl("low", 10), title))[ref])
	has(t, "a lower bar", h.validate("check", ratingScale("kigumi-system", "s", lvl("low", 10), lvl("high", 60)))[ref],
		"warning : merged, 2 scorecards that use this scale would change the level of 3 entities (3 up), 2 in team-a, 1 in default.")
	has(t, "a level gone", h.validate("check", ratingScale("kigumi-system", "s", lvl("low", 10)))[ref],
		`error : merged, 2 scorecards now in the catalog would no longer be applied, 1 in kigumi-system, 1 in team-a: "high" is not a level of its scale: low.`)
	// Together with what uses it, it is fine.
	both := []obj{ratingScale("kigumi-system", "s", lvl("low", 10), lvl("top", 90)), use("kigumi-system", "c"), use("team-a", "d")}
	for _, c := range both[1:] {
		c["spec"].(obj)["checks"].([]any)[2].(obj)["level"] = "top"
	}
	if got := h.validate("check", both...)[ref]; len(got) != 0 {
		t.Errorf("together: %v", got)
	}
}

// A change can't ask for sensitive facts: it would learn their values one
// count at a time.
func TestPreviewHidesSensitiveFacts(t *testing.T) {
	f := offer("v.critical", facts.Number)
	f.Sensitive = true
	scan := &source{name: "scan", facts: []facts.Fact{f}, values: map[string]obj{"component:default/a": {"v.critical": 7.0}}}
	h := newHarness(t, scan)
	h.core.set(comp("default", "a", nil))
	for _, e := range []string{"facts.v.critical == 7", "facts.v.critical == 8"} {
		has(t, e, h.validate("check", scorecard("kigumi-system", "c", obj{"scale": obj{"preset": "pass"}}, chk("v", "passed", e)))[cardRef],
			"would rate 1 entity now in the catalog: 1 Not passed; 1 of them have checks that are unknown now; checks that read sensitive facts are left out as unknown.")
	}
	if len(scan.asked) != 0 {
		t.Errorf("asked for %v", scan.asked)
	}
}

// Messages name no entity, and a catalog that is away only takes the
// preview, not the check.
func TestPreviewWithoutTheCatalog(t *testing.T) {
	h := newHarness(t)
	h.core.set(comp("default", "secret-name", nil))
	card := scorecard("kigumi-system", "c", obj{"scale": obj{"preset": "pass"}}, chk("a", "passed", "false"))
	if got := strings.Join(h.validate("check", card)[cardRef], " "); strings.Contains(got, "secret-name") || got == "" {
		t.Errorf("%s", got)
	}
	h.s.now = func() time.Time { return testNow } // the set is still held
	h.core.mu.Lock()
	h.core.down = true
	h.core.mu.Unlock()
	has(t, "away", h.validate("check", card)[cardRef], "warning : the levels it would change can't be told now")
}
