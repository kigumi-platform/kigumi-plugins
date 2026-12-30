package main

import (
	"strings"
	"testing"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/facts"
)

// What is wrong is told where it is, with what to do.
func TestScorecardProblems(t *testing.T) {
	scan := &source{name: "scan", facts: []facts.Fact{offer("v.critical", facts.Number), offer("v.scanned", facts.Boolean)}}
	h := newHarness(t, scan)
	h.core.set(ratingScale("kigumi-system", "acme", lvl("low", 10), lvl("high", 90)), ratingScale("team-b", "theirs", lvl("x", 1)),
		ratingScale("kigumi-system", "broken", obj{"id": "a", "title": "A", "color": "mauve"}))
	good := chk("a", "gold", "true")
	all := []obj{chk("a", "bronze", "true"), chk("b", "silver", "true"), chk("c", "gold", "true")}
	with := func(k string, v any) obj { c := chk("a", "bronze", "true"); c[k] = v; return c }
	for name, c := range map[string]struct {
		extra  obj
		checks []obj
		want   []string
	}{
		"fine":             {nil, all, nil},
		"fine by score":    {obj{"method": "score", "scale": obj{"ref": "kigumi-system/acme"}}, []obj{chk("a", "", "true"), chk("b", "high", "facts.v.critical == 0")}, nil},
		"fine own levels":  {obj{"scale": obj{"levels": []any{obj{"id": "ok", "title": "OK", "color": "green"}}, "unrated": "No"}}, []obj{chk("a", "ok", "true")}, nil},
		"unknown key":      {obj{"mtch": 1}, all, []string{`unknown field "mtch"`}},
		"people":           {obj{"match": obj{"kinds": []any{"user"}}}, all, []string{"error spec.match: kinds: user: scorecards measure"}},
		"no kinds":         {obj{"match": obj{"names": []any{"x"}}}, all, []string{"error spec.match: kinds: 1 to 20"}},
		"me":               {obj{"match": obj{"kinds": []any{"component"}, "owners": []any{"my-groups"}}}, all, []string{"the same for everyone"}},
		"no such level":    {nil, append(all, chk("d", "platinum", "true")), []string{`error spec.checks[3].level: "platinum" is not a level of its scale: bronze, silver, gold`}},
		"same id":          {nil, append(all, all[0]), []string{"spec.checks[3].id: a is there twice"}},
		"no level at all":  {nil, []obj{chk("a", "", "true")}, []string{"error spec.checks: no check has a level"}},
		"skipped level":    {nil, []obj{chk("a", "bronze", "true"), chk("b", "gold", "true")}, []string{"warning spec.checks: level silver has no check"}},
		"bad CEL":          {nil, append(all, chk("d", "", "entity.")), []string{"error spec.checks[3].expression: ERROR"}},
		"no fact":          {nil, append(all, chk("d", "", "facts.v.high == 0")), []string{"error spec.checks[3].expression: no plugin offers facts.v.high, so the check is always unknown; there is facts.v.critical, facts.v.scanned"}},
		"fact's type":      {nil, append(all, chk("d", "", "facts.v.scanned > 3")), []string{"no matching overload"}},
		"bad date":         {nil, append(all[1:], with("startsOn", "June")), []string{`spec.checks[2].startsOn: "June" is not a date`}},
		"bad address":      {nil, append(all[1:], with("url", "javascript:x")), []string{"spec.checks[2].url: not an http"}},
		"bad weight":       {nil, append(all[1:], with("weight", 0)), []string{"spec.checks[2].weight: 1 to 100"}},
		"two scales":       {obj{"scale": obj{"preset": "pass", "ref": "kigumi-system/acme"}}, all, []string{"error spec.scale: name one of"}},
		"no preset":        {obj{"scale": obj{"preset": "stars"}}, all, []string{"not one of letters, medals, numbers, pass"}},
		"their scale":      {obj{"scale": obj{"ref": "team-b/theirs"}}, all, []string{"namespace team-b can't be used here: name one of namespace team-a or of a global one (kigumi-system)"}},
		"no scale":         {obj{"scale": obj{"ref": "team-a/none"}}, all, []string{"there is no ratingscale.scorecard.kigumi:team-a/none"}},
		"broken scale":     {obj{"scale": obj{"ref": "kigumi-system/broken"}}, all, []string{"has a problem of its own"}},
		"no scores":        {obj{"method": "score", "scale": obj{"levels": []any{obj{"id": "gold", "title": "G", "color": "gold"}}}}, []obj{good}, []string{"level gold has no minScore"}},
		"scores fall":      {obj{"method": "score", "scale": obj{"levels": []any{lvl("x", 50), lvl("gold", 50)}}}, []obj{good}, []string{"no higher than x below it"}},
		"badge of a team":  {obj{"badge": true}, all, []string{"warning spec.badge"}},
		"needless percent": {obj{"minKnown": 50}, all, []string{"warning spec.minKnown"}},
		"bad goals": {obj{"goals": []any{obj{"id": "g", "title": "G", "level": "x", "by": "soon", "percent": 200, "match": obj{"owners": []any{"me"}}}}}, all,
			[]string{"spec.goals[0].level", "spec.goals[0].by", "spec.goals[0].percent", "spec.goals[0].match"}},
	} {
		has(t, name, h.validate("load", scorecard("team-a", "c", c.extra, c.checks...))[cardKind+":team-a/c"], c.want...)
	}
}

func TestScaleProblems(t *testing.T) {
	h := newHarness(t)
	many := make([]any, 11)
	for i := range many {
		many[i] = lvl(string(rune('a'+i)), i)
	}
	icon := lvl("a", 1)
	icon["icon"] = "dragon"
	for name, c := range map[string]struct {
		levels []any
		want   []string
	}{
		"fine":      {[]any{lvl("a", 1), lvl("b", 2)}, nil},
		"none":      {[]any{}, []string{"spec.levels: 1 to 10 levels"}},
		"too many":  {many, []string{"spec.levels: 1 to 10 levels"}},
		"same id":   {[]any{lvl("a", 1), lvl("a", 2)}, []string{"spec.levels[1].id: a is there twice"}},
		"bad id":    {[]any{lvl("A b", 1)}, []string{"spec.levels[0].id"}},
		"icon":      {[]any{icon}, []string{"spec.levels[0].icon"}},
		"too high":  {[]any{lvl("a", 101)}, []string{"spec.levels[0].minScore"}},
		"not a one": {[]any{obj{"id": "a", "title": "A", "color": "#fff"}}, []string{"spec.levels[0].color"}},
	} {
		has(t, name, h.validate("load", ratingScale("team-a", "s", c.levels...))[scaleKind+":team-a/s"], c.want...)
	}
}

func TestExemptionProblems(t *testing.T) {
	h := newHarness(t)
	h.core.set(scorecard("kigumi-system", "c", nil, chk("a", "gold", "true")), scorecard("team-a", "bad", nil, chk("a", "x", "true")))
	for name, c := range map[string]struct {
		ns, card, expires string
		check             string
		want              []string
	}{
		"fine":             {"kigumi-system", "kigumi-system/c", "2026-12-31", "a", nil},
		"a year is fine":   {"kigumi-system", "kigumi-system/c", "2027-06-15", "a", nil},
		"too long":         {"kigumi-system", "kigumi-system/c", "2027-06-16", "a", []string{"error spec.expires: at most a year ahead"}},
		"ends today":       {"kigumi-system", "kigumi-system/c", "2026-06-15", "a", nil},
		"has ended":        {"kigumi-system", "kigumi-system/c", "2026-06-14", "a", []string{"warning spec.expires: it has ended"}},
		"excuses itself":   {"team-a", "kigumi-system/c", "2026-12-31", "a", []string{"error spec.scorecard: \"kigumi-system/c\" is not a Scorecard in the exemption's own namespace"}},
		"no scorecard":     {"team-a", "team-a/none", "2026-12-31", "a", []string{"there is no"}},
		"broken scorecard": {"team-a", "team-a/bad", "2026-12-31", "a", []string{"warning spec.scorecard"}},
		"no check":         {"kigumi-system", "kigumi-system/c", "2026-12-31", "z", []string{`spec.checks[0]: "z" is not a check`}},
	} {
		has(t, name, h.validate("load", exemptionOf(c.ns, "x", c.card, c.expires, []any{c.check}, "old"))[exemptionKind+":"+c.ns+"/x"], c.want...)
	}
}

// A plugin that is away, or that disagrees about a fact, breaks no scorecard.
func TestFactSources(t *testing.T) {
	first := &source{name: "first", facts: []facts.Fact{offer("v.critical", facts.Number), offer("v.high", facts.Number)}}
	second := offer("v.critical", facts.Number)
	second.Sensitive = true
	other := &source{name: "other", facts: []facts.Fact{second, offer("v.high", facts.String), offer("o.ok", facts.Boolean)}}
	h := newHarness(t, first, other)
	reg, _ := h.s.registry.Load(t.Context())
	if len(reg.sources["v.critical"]) != 2 || !reg.facts["v.critical"].Sensitive || len(reg.sources["v.high"]) != 1 || reg.facts["v.high"].Type != facts.Number {
		t.Errorf("%+v", reg)
	}
	// The plugin stays in use without a fact source.
	h.call("PUT", "/_kigumi/config", "{}", "")
	if rec := h.call("GET", "/_kigumi/health", "", ""); rec.Code != 200 || !strings.Contains(rec.Body.String(), condSources) {
		t.Errorf("health with a wrong fact source: %d %s", rec.Code, rec.Body)
	}
	if c, _ := h.s.health.Get(condSources); c.Status != "False" || !strings.Contains(c.Message, "v.high as string") {
		t.Errorf("%+v", c)
	}
	// The first with a value counts; none only when no one has a value; an
	// old value is not known.
	a, b, c := "component:default/a", "component:default/b", "component:default/c"
	first.values = map[string]obj{a: {"v.critical": 1.0}, b: {"v.critical": nil}, c: {"v.critical": nil}}
	other.values = map[string]obj{a: {"v.critical": 2.0}, b: {"v.critical": 2.0}, c: {"v.critical": nil}}
	got, _, _ := h.s.factsOf(t.Context(), reg, []string{a, b, c, "component:default/d"}, []string{"v.critical", "gone.fact"}, false)
	if got[a]["v.critical"].value != 1.0 || got[b]["v.critical"].value != 2.0 || got[c]["v.critical"].value != nil || len(got[c]) != 1 || len(got["component:default/d"]) != 0 {
		t.Errorf("%v", got)
	}
	first.at = testNow.Add(-49 * time.Hour)
	if got, _, _ := h.s.factsOf(t.Context(), reg, []string{a}, []string{"v.critical"}, false); got[a]["v.critical"].value != 2.0 {
		t.Errorf("an old value: %v", got)
	}
	// It keeps offering what it last did.
	other.down = true
	again, _, err := h.s.fetchRegistry(t.Context())
	if err != nil || again != reg || len(again.down) != 0 {
		t.Errorf("%+v %v", again, err)
	}
	if c, _ := h.s.health.Get(condSources); !strings.Contains(c.Message, "OTHER") && !strings.Contains(c.Message, "v.high") {
		t.Errorf("%+v", c)
	}
	// One that never answered: its facts can't be checked, which is no error.
	h = newHarness(t, &source{name: "late", down: true})
	card := scorecard("team-a", "c", obj{"scale": obj{"preset": "pass"}}, chk("a", "passed", "facts.o.ok"))
	if got := h.validate("load", card)[cardKind+":team-a/c"]; len(got) != 0 {
		t.Errorf("a problem of the scorecard's, though only a source is away: %q", got)
	}
	ps := h.validate("check", card)[cardKind+":team-a/c"]
	if len(ps) == 0 || ps[0] != "warning spec.checks[0].expression: facts.o.ok can't be checked now: LATE doesn't answer" {
		t.Errorf("never answered: %q", ps)
	}
}
