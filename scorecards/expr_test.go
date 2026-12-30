package main

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/facts"
)

var testNow = time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)

var knownFacts = map[string]facts.Fact{
	"d.at": {Name: "d.at", Type: facts.Time}, "v.critical": {Name: "v.critical", Type: facts.Number}, "o.ok": {Name: "o.ok", Type: facts.Boolean},
	"t.text": {Name: "t.text", Type: facts.String}, "t.list": {Name: "t.list", Type: facts.Strings},
}

// exampleFacts are the ones the docs and examples read.
var exampleFacts = map[string]facts.Fact{
	"deployments.lastSucceededAt": {Name: "deployments.lastSucceededAt", Type: facts.Time},
	"endOfLife.daysLeft":          {Name: "endOfLife.daysLeft", Type: facts.Number},
	"endOfLife.softwareKnown":     {Name: "endOfLife.softwareKnown", Type: facts.Boolean},
	"vulnerabilities.critical":    {Name: "vulnerabilities.critical", Type: facts.Number},
}

func testWorld() *world {
	return &world{now: testNow,
		envTier:   func(r string) (string, error) { return "", errors.New("no " + r) },
		ancestors: func(r string) ([]string, error) { return []string{"domain:default/commerce"}, nil }}
}

func TestEval(t *testing.T) {
	e := map[string]any{"apiVersion": "kigumi/v1", "kind": "Component", "metadata": map[string]any{"name": "a", "namespace": "default"},
		"spec": map[string]any{"owner": "group:default/dev", "environment": "environment:default/gone"}}
	val := func(v any) factValue { return factValue{value: v, observedAt: testNow} }
	recent := `now - facts.d.at < duration("720h")`
	for _, c := range []struct {
		src  string
		have map[string]factValue
		want verdict
	}{
		{`entity.spec.owner != ""`, nil, yes},
		{recent, map[string]factValue{"d.at": val(testNow.Add(-24 * time.Hour))}, yes},
		{recent, map[string]factValue{"d.at": val(testNow.Add(-1000 * time.Hour))}, no},
		{recent, map[string]factValue{"d.at": val(nil)}, no}, // never deployed
		{recent, nil, unknown},
		{`facts.d.at == null`, map[string]factValue{"d.at": val(nil)}, yes},
		{`facts.d.at != null`, map[string]factValue{"d.at": val(testNow)}, yes},
		{`facts.v.critical == 0`, map[string]factValue{"v.critical": val(0.0)}, yes},
		{`facts.v.critical <= 2 && facts.v.critical > 0.5`, map[string]factValue{"v.critical": val(2.0)}, yes},
		{`facts.o.ok`, map[string]factValue{"o.ok": val(true)}, yes},
		{`facts.o.ok`, map[string]factValue{"o.ok": val(nil)}, no},
		{`!facts.o.ok`, map[string]factValue{"o.ok": val(false)}, yes},
		{`facts.t.text == "x"`, map[string]factValue{"t.text": val("x")}, yes},
		{`"x" in facts.t.list`, map[string]factValue{"t.list": val([]string{"y", "x"})}, yes},
		{`"x" in facts.t.list`, map[string]factValue{"t.list": val(nil)}, no},
		// What is known can decide it alone.
		{`facts.o.ok || entity.kind == "Component"`, nil, yes},
		{`facts.o.ok && entity.kind == "API"`, nil, no},
		{`facts.o.ok && entity.kind == "Component"`, nil, unknown},
		{`facts.gone.fact > 3`, nil, unknown}, // no plugin offers it
		{`entity.spec.lifecycle == "x"`, nil, unknown},
		{`tier(entity) == "production"`, nil, unknown},
		{`within(entity, "domain:commerce")`, nil, yes},
		{`tier(entity) == "production" || facts.o.ok`, nil, unknown},
	} {
		x, err := compile(c.src, knownFacts)
		if err != nil {
			t.Errorf("%s: %v", c.src, err)
			continue
		}
		got, why := x.eval(e, c.have, testWorld())
		if got != c.want || (got == unknown) != (why != "") {
			t.Errorf("%s with %v: %v %q, want %v", c.src, c.have, got, why, c.want)
		}
	}
}

func TestCompile(t *testing.T) {
	for src, want := range map[string]string{
		`facts`:                      "one fact at a time",
		`facts.d == 1`:               "one fact at a time",
		`facts["d"].at == null`:      "one fact at a time",
		`has(facts.d.at)`:            "!= null",
		`facts.D.at == null`:         "not a fact's name",
		`facts.d.at`:                 "true or false",
		`facts.t.text > 3`:           "no matching overload",
		`"a"`:                        "true or false",
		`entity.x ==`:                "Syntax error",
		`nothing == 1`:               "undeclared",
		`facts.d.at < now && facts.`: "Syntax error",
	} {
		if _, err := compile(src, knownFacts); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q", src, err, want)
		}
	}
	x, err := compile(`facts.v.critical == 0 && [1].all(i, facts.d.at != null) && tier(entity) == "" && !within(entity, "domain:x") && facts.v.critical < 1`, knownFacts)
	if err != nil || !slices.Equal(x.facts, []string{"d.at", "v.critical"}) || !x.usesTier || !x.usesWithin {
		t.Errorf("%+v %v", x, err)
	}
}
