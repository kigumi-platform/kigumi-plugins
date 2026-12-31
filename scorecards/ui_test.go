package main

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

// The card, the tab and the badge show the person what scorecard.v1 answers
// them, and what to fix for the level above.
func TestEntityPage(t *testing.T) {
	w := newWorker(newHarness(t, scan()))
	card := readyCard(readyChecks()...)
	card["spec"].(obj)["badge"] = true
	w.core.set(card, comp("default", "a", obj{"lifecycle": "production"}), comp("default", "b", nil))
	w.must(0)
	ask := func(path, who string, want int) string {
		t.Helper()
		rec := w.call("GET", path, "", who)
		if rec.Code != want {
			t.Errorf("%s as %q: %d %s", path, who, rec.Code, rec.Body)
		}
		return rec.Body.String()
	}
	const ext, results = "/_kigumi/cap/catalog-entity-ui.v1/", "/api/scorecards/results"
	const badges = "/_kigumi/cap/badge.v1/badges"

	if b := ask(ext+"extensions", "", 200); !strings.Contains(b, `"id":"summary"`) || !strings.Contains(b, `"id":"scorecards"`) || !strings.Contains(b, `"kinds":["component"]`) {
		t.Errorf("extensions: %s", b)
	}
	for ref, want := range map[string]string{"component:default/a": `"level":"silver"`, "component:default/b": `"next":{"level":"bronze","checks":["live"]}`} {
		if b := ask(results+"?ref="+ref, "bob", 200); !strings.Contains(b, want) || !strings.Contains(b, `"title"`) {
			t.Errorf("%s: %s", ref, b)
		}
	}
	if b := ask(badges+"?entity=component:default/a", "bob", 200); !strings.Contains(b, `"color":"silver"`) || !strings.Contains(b, `"subject":"Scorecard","text":"Silver"`) {
		t.Errorf("badge: %s", b)
	}
	if b := ask(badges+"?entity=component:default/b", "bob", 200); !strings.Contains(b, `"text":"Not rated"`) {
		t.Errorf("badge below the first level: %s", b)
	}
	if b := ask(badges, "bob", 200); b != "{\"items\":{}}\n" {
		t.Errorf("global badges: %s", b)
	}
	if b := ask(ext+"presence?entity=component:default/a", "bob", 200); strings.Contains(b, "false") {
		t.Errorf("presence: %s", b)
	}
	ask("/api/scorecards/changes?ref=component:default/a&scorecard="+ready, "bob", 200)
	ask("/api/scorecards/openapi.yml", "bob", 200)
	if b := ask("/scorecards/assets/scorecards.js", "", 200); !strings.Contains(b, "scorecards-summary") {
		t.Error("no module")
	}
	ask("/scorecards/assets/nothing.js", "", 404)
	for _, bad := range []string{"", "?ref=a", "?ref=component:a", "?ref=component:a/b/c"} {
		ask(results+bad, "bob", 400)
	}
	ask(results+"?ref=component:default/a", "", 401)
	ask(badges+"?entity=component:default/a", "", 401)

	w.core.hidden = map[string]bool{"component:default/b": true, ready: true}
	ask(results+"?ref=component:default/b", "bob", 404)
	ask(badges+"?entity=component:default/b", "bob", 404)
	if b := ask(badges+"?entity=component:default/a", "bob", 200); strings.Contains(b, "level") {
		t.Errorf("a badge of a hidden scorecard: %s", b)
	}
	if b := ask(ext+"presence?entity=component:default/a", "bob", 200); strings.Contains(b, "true") {
		t.Errorf("presence with a hidden scorecard: %s", b)
	}
}

func TestNext(t *testing.T) {
	ninety, fifty := 90, 50
	c := &card{method: byChecks, scale: &scale{levels: []level{{ID: "b"}, {ID: "s"}, {ID: "g"}}},
		checks: []*check{{id: "s1", level: 1, weight: 1}, {id: "b1", level: 0, weight: 1}, {id: "g1", level: 2, weight: 1}, {id: "free", level: -1, weight: 1}, {id: "big", level: -1, weight: 9}}}
	all := []keptCheck{{ID: "s1", Status: notKnown}, {ID: "b1", Status: failed}, {ID: "g1", Status: failed}, {ID: "free", Status: failed}, {ID: "big", Status: failed}}
	is := func(what string, p place, checks []keptCheck, want string) {
		t.Helper()
		b, _ := json.Marshal(c.next(p, checks))
		if string(b) != want {
			t.Errorf("%s: %s, want %s", what, b, want)
		}
	}
	is("below the first", place{rated, "", 0}, all, `{"level":"b","checks":["b1"]}`)
	is("the middle", place{rated, "s", 0}, slices.Concat(all[:1], all[2:]), `{"level":"g","checks":["s1","g1"]}`)
	is("the highest", place{rated, "g", 100}, nil, `null`)
	is("not enough data", place{notEnoughData, "", -1}, all, `null`)
	c.method = byScore
	c.scale.levels = []level{{ID: "b", MinScore: &fifty}, {ID: "g", MinScore: &ninety}}
	is("a score to raise", place{rated, "b", 60}, all, `{"level":"g","score":90,"checks":["b1","s1","big","g1","free"]}`)
	is("the score is enough", place{rated, "b", 95}, all, `{"level":"g","checks":["b1","s1"]}`)
}
