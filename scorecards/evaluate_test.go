package main

import (
	"encoding/json"
	"fmt"
	"testing"
)

// readTestCard is the card of a Scorecard entity.
func readTestCard(t *testing.T, e obj) *card {
	t.Helper()
	b, _ := json.Marshal(e)
	x, err := readEntity(b)
	if err != nil {
		t.Fatal(err)
	}
	s := newSet(map[string]*entity{x.ref(): x}, &registry{facts: knownFacts}, &config{}, testNow)
	if s.cards[x.ref()] == nil {
		t.Fatalf("%+v", s.findings)
	}
	return s.cards[x.ref()]
}

const unk = "facts.o.ok" // not known, as the tests give no facts

func TestEvaluate(t *testing.T) {
	k := func(id, level, expr string, more ...any) obj {
		c := chk(id, level, expr)
		for i := 0; i < len(more); i += 2 {
			c[more[i].(string)] = more[i+1]
		}
		return c
	}
	score := obj{"method": "score", "scale": obj{"preset": "letters"}}
	for name, c := range map[string]struct {
		extra  obj
		checks []obj
		exempt []string
		want   string // label and score
	}{
		"all levels":        {nil, []obj{k("a", "bronze", "true"), k("b", "silver", "true"), k("c", "gold", "true")}, nil, "Gold 100"},
		"up to a failure":   {nil, []obj{k("a", "bronze", "true"), k("b", "silver", "false"), k("c", "gold", "true")}, nil, "Bronze 66"},
		"below the first":   {nil, []obj{k("a", "bronze", "false"), k("b", "gold", "true")}, nil, "Not rated 50"},
		"unknown blocks":    {nil, []obj{k("a", "bronze", "true"), k("b", "silver", unk)}, nil, "Bronze 100"},
		"no level, no harm": {nil, []obj{k("a", "bronze", "true"), k("b", "", "false")}, nil, "Gold 50"},
		"exempt":            {nil, []obj{k("a", "bronze", "true"), k("b", "silver", "false"), k("c", "gold", unk)}, []string{"b", "c"}, "Gold 100"},
		"upcoming":          {nil, []obj{k("a", "bronze", "true"), k("b", "silver", "false", "startsOn", "2026-06-16")}, nil, "Gold 100"},
		"starts today":      {nil, []obj{k("a", "bronze", "true"), k("b", "silver", "false", "startsOn", "2026-06-15")}, nil, "Bronze 50"},
		"not for it":        {nil, []obj{k("a", "bronze", "true"), k("b", "silver", "false", "when", "false")}, nil, "Gold 100"},
		"none for it":       {nil, []obj{k("a", "bronze", "true", "when", "false")}, nil, "Not applicable -1"},
		"when unknown":      {nil, []obj{k("a", "bronze", "true"), k("b", "silver", "true", "when", unk)}, nil, "Bronze 100"},
		"nothing known":     {nil, []obj{k("a", "bronze", unk)}, nil, "Not rated -1"},
		"grade":             {score, []obj{k("a", "", "true", "weight", 8), k("b", "", "false", "weight", 2)}, nil, "B 80"},
		"rounded down":      {score, []obj{k("a", "", "true", "weight", 89), k("b", "", "false", "weight", 10)}, nil, "B 89"},
		"needed for a C":    {score, []obj{k("a", "", "true", "weight", 95), k("b", "c", "false", "weight", 5)}, nil, "D 95"},
		"enough known":      {score, []obj{k("a", "", "true", "weight", 80), k("b", "", unk, "weight", 20)}, nil, "A 100"},
		"too little known":  {score, []obj{k("a", "", "true", "weight", 79), k("b", "", unk, "weight", 21)}, nil, "Not enough data 100"},
		"lower bar":         {obj{"method": "score", "minKnown": 50, "scale": obj{"preset": "letters"}}, []obj{k("a", "", "true"), k("b", "", unk)}, nil, "A 100"},
		"nothing passes":    {score, []obj{k("a", "", "false")}, nil, "F 0"},
	} {
		card := readTestCard(t, scorecard("team-a", "c", c.extra, c.checks...))
		r := card.evaluate(obj{}, nil, c.exempt, testWorld())
		if got := fmt.Sprintf("%s %d", card.label(r), r.score); got != c.want {
			t.Errorf("%s: %s, want %s", name, got, c.want)
		}
	}
}
