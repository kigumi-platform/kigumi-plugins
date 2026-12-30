package main

import (
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strings"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/celx"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/entitymatch"
)

// The methods a level is reached by.
const (
	byChecks = "checks"
	byScore  = "score"
)

// scaleRef is where a scorecard's levels come from: exactly one of a
// built-in scale, a RatingScale and levels of its own.
type scaleRef struct {
	Preset  string  `json:"preset,omitempty"`
	Ref     string  `json:"ref,omitempty"`
	Levels  []level `json:"levels,omitempty"`
	Unrated string  `json:"unrated,omitempty"`
}

// cardSpec is the spec of a Scorecard.
type cardSpec struct {
	Owner    string            `json:"owner"`
	Match    entitymatch.Match `json:"match"`
	Method   string            `json:"method"`
	Scale    *scaleRef         `json:"scale"`
	MinKnown *int              `json:"minKnown"`
	Checks   []checkSpec       `json:"checks"`
	Goals    []goalSpec        `json:"goals"`
	Badge    bool              `json:"badge"`
	Notify   *bool             `json:"notify"`
}

type checkSpec struct {
	ID         string `json:"id"`
	Title      string `json:"title"`
	Level      string `json:"level"`
	Weight     *int   `json:"weight"`
	When       string `json:"when"`
	Expression string `json:"expression"`
	Message    string `json:"message"`
	URL        string `json:"url"`
	StartsOn   string `json:"startsOn"`
}

type goalSpec struct {
	ID      string            `json:"id"`
	Title   string            `json:"title"`
	Level   string            `json:"level"`
	By      string            `json:"by"`
	Percent *int              `json:"percent"`
	Match   entitymatch.Match `json:"match"`
}

// card is a Scorecard as this plugin applies it.
type card struct {
	ref, namespace     string
	title, description string
	owner              string // a full ref
	match              entitymatch.Match
	method             string
	scale              *scale
	scaleRef           string // the RatingScale's ref; "" for another scale
	minKnown           int
	checks             []*check
	goals              []*goal
	badge              bool
	notify             bool // tell owners
}

// goal is what a scorecard wants to reach.
type goal struct {
	id, title string
	level     int       // the index of the level to reach
	by        time.Time // the last day, in UTC
	percent   int       // of the entities it is for
	match     entitymatch.Match
}

// all reports whether g is for every entity of its scorecard.
func (g *goal) all() bool { return g.match.SelectsAll() }

type check struct {
	id, title, message, url string
	level                   int // the index of the level that needs it, or -1
	weight                  int
	when, pass              *expr
	startsOn                time.Time // the day in UTC; zero = from the start
}

// facts are the names of the facts c reads.
func (c *card) facts() []string {
	seen := map[string]bool{}
	for _, k := range c.checks {
		for _, x := range k.exprs() {
			for _, n := range x.facts {
				seen[n] = true
			}
		}
	}
	return slices.Sorted(maps.Keys(seen))
}

func (k *check) exprs() []*expr {
	if k.when == nil {
		return []*expr{k.pass}
	}
	return []*expr{k.when, k.pass}
}

// uses says whether c calls tier and within.
func (c *card) uses() (tier, within bool) {
	for _, k := range c.checks {
		for _, x := range k.exprs() {
			tier, within = tier || x.usesTier, within || x.usesWithin
		}
	}
	return tier, within
}

// exemptionSpec is the spec of a ScorecardExemption.
type exemptionSpec struct {
	Owner     string            `json:"owner"`
	Scorecard string            `json:"scorecard"`
	Checks    []string          `json:"checks"`
	Match     entitymatch.Match `json:"match"`
	Reason    string            `json:"reason"`
	Expires   string            `json:"expires"`
}

// exemption is a ScorecardExemption as this plugin applies it.
type exemption struct {
	ref     string
	owner   string // a full ref
	card    string
	checks  []string
	match   entitymatch.Match
	expires time.Time // the last day it counts, in UTC
}

// active reports whether x counts on the day now is in.
func (x *exemption) active(now time.Time) bool { return !day(now).After(x.expires) }

// day is the date t is on, as a day in UTC to compare days with. t is in the
// zone whose days are meant.
func day(t time.Time) time.Time {
	y, m, d := t.Date()
	return time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
}

func parseDay(s string) (time.Time, error) {
	d, err := time.Parse(time.DateOnly, s)
	if err != nil {
		return d, fmt.Errorf("%q is not a date, such as 2026-06-01", s)
	}
	return d, nil
}

// finding is something wrong with one of the plugin's entities. One that
// stops says why it is not applied.
type finding struct {
	field, msg string
	stops      bool
	warning    bool
	away       bool // it is only that a fact source doesn't answer
}

func stop(field, format string, a ...any) finding {
	return finding{field: field, msg: fmt.Sprintf(format, a...), stops: true}
}

// set is the plugin's entities of the catalog, read and checked against each
// other. It is not changed once made.
type set struct {
	ents       map[string]*entity // of the three kinds, by ref
	scales     map[string]*scale
	cards      map[string]*card
	exemptions map[string]*exemption
	findings   map[string][]finding
	facts      *registry
	conf       *config
}

// newSet reads ents. An entity with a finding that stops is in no other
// map; the findings say why.
func newSet(ents map[string]*entity, reg *registry, conf *config, now time.Time) *set {
	s := &set{ents: ents, scales: map[string]*scale{}, cards: map[string]*card{}, exemptions: map[string]*exemption{},
		findings: map[string][]finding{}, facts: reg, conf: conf}
	of := func(kind string) []*entity {
		var out []*entity
		for _, ref := range slices.Sorted(maps.Keys(ents)) {
			if ents[ref].kindRef() == kind {
				out = append(out, ents[ref])
			}
		}
		return out
	}
	for _, e := range of(scaleKind) {
		if sc, err := readScale(e); err != nil {
			field, msg := splitProblem(err.Error())
			s.findings[e.ref()] = []finding{stop(field, "%s", msg)}
		} else {
			s.scales[e.ref()] = sc
		}
	}
	for _, e := range of(cardKind) {
		c, fs := s.readCard(e)
		s.findings[e.ref()] = fs
		if c != nil {
			s.cards[e.ref()] = c
		}
	}
	for _, e := range of(exemptionKind) {
		x, fs := s.readExemption(e, now)
		s.findings[e.ref()] = fs
		if x != nil {
			s.exemptions[e.ref()] = x
		}
	}
	return s
}

// with is s as it would be once the entities a change has merge, each in
// place of the catalog's by its ref, or added.
func (s *set) with(change []*entity, now time.Time) *set {
	ents := maps.Clone(s.ents)
	for _, e := range change {
		ents[e.ref()] = e
	}
	return newSet(ents, s.facts, s.conf, now)
}

func (c *config) global(namespace string) bool { return slices.Contains(c.GlobalNamespaces, namespace) }

// resolveScale finds the levels r names for a scorecard in namespace. at is
// where r is, such as spec.scale.
func (s *set) resolveScale(r *scaleRef, namespace, at string) (sc *scale, ref string, bad *finding) {
	fail := func(field, format string, a ...any) (*scale, string, *finding) {
		f := stop(at+field, format, a...)
		return nil, "", &f
	}
	n := 0
	for _, given := range []bool{r.Preset != "", r.Ref != "", r.Levels != nil} {
		if given {
			n++
		}
	}
	switch {
	case n != 1:
		return fail("", "name one of preset, ref and levels")
	case r.Unrated != "" && r.Levels == nil:
		return fail(".unrated", "only with levels; a RatingScale has its own")
	case r.Preset != "":
		if sc := presets[r.Preset]; sc != nil {
			return sc, "", nil
		}
		return fail(".preset", "%q is not one of %s", r.Preset, presetNames())
	case r.Levels != nil:
		sc, err := newScale(at+".levels", r.Levels, r.Unrated)
		if err != nil {
			field, msg := splitProblem(err.Error())
			f := stop(field, "%s", msg)
			return nil, "", &f
		}
		return sc, "", nil
	}
	ref = celx.NormalizeRef(r.Ref, scaleKind)
	kind, rest, _ := strings.Cut(ref, ":")
	ns, _, _ := strings.Cut(rest, "/")
	switch {
	case kind != scaleKind:
		return fail(".ref", "%q is not a RatingScale", r.Ref)
	case ns != namespace && !s.conf.global(ns):
		return fail(".ref", "a RatingScale in namespace %s can't be used here: name one of %s", ns, s.conf.places(namespace))
	case s.scales[ref] == nil && s.ents[ref] == nil:
		return fail(".ref", "there is no %s", ref)
	case s.scales[ref] == nil:
		return fail(".ref", "%s has a problem of its own and can't be used until it is fixed", ref)
	}
	return s.scales[ref], ref, nil
}

// places names namespace and the global ones.
func (c *config) places(namespace string) string {
	if c.global(namespace) || len(c.GlobalNamespaces) == 0 {
		return "namespace " + namespace
	}
	return "namespace " + namespace + " or of a global one (" + strings.Join(c.GlobalNamespaces, ", ") + ")"
}

// readCard reads a Scorecard entity. It is nil when a finding stops it.
func (s *set) readCard(e *entity) (*card, []finding) {
	var sp cardSpec
	if err := e.decodeSpec(&sp); err != nil {
		return nil, []finding{stop("", "spec: %v", err)}
	}
	c := &card{ref: e.ref(), namespace: e.Metadata.Namespace, title: e.title(), description: e.Metadata.Description,
		owner: celx.NormalizeRef(sp.Owner, "group"), match: sp.Match, method: sp.Method, minKnown: defMinKnown, badge: sp.Badge, notify: sp.Notify == nil || *sp.Notify}
	var fs []finding
	add := func(f finding) { fs = append(fs, f) }
	if c.owner == "" {
		add(stop("spec.owner", "required, so someone answers for the scorecard"))
	}
	if err := checkMatch(&sp.Match, true); err != nil {
		add(stop("spec.match", "%v", err))
	}
	switch c.method {
	case "":
		c.method = byChecks
	case byChecks, byScore:
	default:
		add(stop("spec.method", "%q, want checks or score", c.method))
	}
	if sp.MinKnown != nil {
		if c.minKnown = *sp.MinKnown; c.minKnown < 1 || c.minKnown > 100 {
			add(stop("spec.minKnown", "1 to 100 percent"))
		}
		if c.method == byChecks {
			add(finding{field: "spec.minKnown", msg: "only the method score uses it", warning: true})
		}
	}
	at, r := "spec.scale", sp.Scale
	if r == nil {
		r = s.conf.DefaultScale
	}
	if r == nil {
		r = &scaleRef{Preset: defaultPreset}
	}
	sc, ref, bad := s.resolveScale(r, c.namespace, at)
	if bad != nil {
		if sp.Scale == nil {
			bad.field, bad.msg = "", "the platform's default scale (defaultScale of the scorecards plugin): "+bad.msg
		}
		return nil, append(fs, *bad) // the levels of the checks can't be told
	}
	c.scale, c.scaleRef = sc, ref
	if c.method == byScore {
		if err := sc.checkScores(); err != nil {
			add(stop("spec.scale", "%v", err))
		}
	}
	if len(sp.Checks) == 0 || len(sp.Checks) > maxChecks {
		add(stop("spec.checks", "1 to %d checks", maxChecks))
	}
	ids := map[string]bool{}
	needs := make([]int, len(sc.levels)) // how many checks each level needs
	for i, k := range sp.Checks {
		at := fmt.Sprintf("spec.checks[%d]", i)
		if ids[k.ID] {
			add(stop(at+".id", "%s is there twice", k.ID))
		}
		ids[k.ID] = true
		ck, kfs := s.readCheck(k, at, sc)
		fs = append(fs, kfs...)
		c.checks = append(c.checks, ck)
		if ck.level >= 0 {
			needs[ck.level]++
		}
	}
	if c.method == byChecks && len(sp.Checks) > 0 {
		if !slices.ContainsFunc(sp.Checks, func(k checkSpec) bool { return k.Level != "" }) {
			add(stop("spec.checks", "no check has a level, so none could be reached: name the level each one is for (%s), or use the method score", sc.ids()))
		} else if slices.Max(needs) > 0 {
			for i, n := range needs {
				if i > 0 && n == 0 {
					add(finding{field: "spec.checks", warning: true, msg: fmt.Sprintf("level %s has no check, so whatever reaches %s reaches it too", sc.levels[i].ID, sc.levels[i-1].ID)})
				}
			}
		}
	}
	gs, gfs := readGoals(sp.Goals, sc)
	c.goals, fs = gs, append(fs, gfs...)
	if c.badge && !s.conf.global(c.namespace) {
		add(finding{field: "spec.badge", warning: true, msg: "only a scorecard in one of the scorecards plugin's globalNamespaces is shown as the badge"})
	}
	if slices.ContainsFunc(fs, func(f finding) bool { return f.stops }) {
		return nil, fs
	}
	return c, fs
}

func (s *set) readCheck(k checkSpec, at string, sc *scale) (*check, []finding) {
	c := &check{id: k.ID, title: strings.TrimSpace(k.Title), message: strings.TrimSpace(k.Message), url: k.URL, level: -1, weight: 1}
	var fs []finding
	add := func(f finding) { fs = append(fs, f) }
	if !idRE.MatchString(k.ID) {
		add(stop(at+".id", "%q: lowercase letters, digits and -, up to 64", k.ID))
	}
	if c.title == "" || len([]rune(c.title)) > maxTitle {
		add(stop(at+".title", "1 to %d characters", maxTitle))
	}
	if c.message == "" || len([]rune(c.message)) > maxMessage {
		add(stop(at+".message", "1 to %d characters: what to do to pass", maxMessage))
	}
	if k.Level != "" {
		if c.level = sc.index(k.Level); c.level < 0 {
			add(stop(at+".level", "%q is not a level of its scale: %s", k.Level, sc.ids()))
		}
	}
	if k.Weight != nil {
		if c.weight = *k.Weight; c.weight < 1 || c.weight > maxWeight {
			add(stop(at+".weight", "1 to %d", maxWeight))
		}
	}
	if u, err := url.Parse(k.URL); k.URL != "" && (err != nil || u.Host == "" || u.Scheme != "https" && u.Scheme != "http") {
		add(stop(at+".url", "not an http or https address"))
	}
	if k.StartsOn != "" {
		var err error
		if c.startsOn, err = parseDay(k.StartsOn); err != nil {
			add(stop(at+".startsOn", "%v", err))
		}
	}
	read := func(field, src string) *expr {
		if strings.TrimSpace(src) == "" || len(src) > maxExpression {
			add(stop(at+field, "1 to %d characters", maxExpression))
			return nil
		}
		x, err := s.facts.compile(src)
		if err != nil {
			add(stop(at+field, "%v", err))
			return nil
		}
		for _, n := range x.facts {
			if _, ok := s.facts.facts[n]; ok {
				continue
			}
			if len(s.facts.down) > 0 {
				add(finding{field: at + field, warning: true, away: true, msg: fmt.Sprintf("facts.%s can't be checked now: %s doesn't answer", n, strings.Join(s.facts.down, ", "))})
			} else {
				add(finding{field: at + field, msg: fmt.Sprintf("no plugin offers facts.%s, so the check is always unknown%s", n, s.facts.near(n))})
			}
		}
		return x
	}
	if k.When != "" {
		c.when = read(".when", k.When)
	}
	c.pass = read(".expression", k.Expression)
	return c, fs
}

func readGoals(gs []goalSpec, sc *scale) (out []*goal, fs []finding) {
	if len(gs) > maxGoals {
		fs = append(fs, stop("spec.goals", "at most %d", maxGoals))
	}
	ids := map[string]bool{}
	for i, g := range gs {
		at := fmt.Sprintf("spec.goals[%d]", i)
		switch {
		case !idRE.MatchString(g.ID):
			fs = append(fs, stop(at+".id", "%q: lowercase letters, digits and -, up to 64", g.ID))
		case ids[g.ID]:
			fs = append(fs, stop(at+".id", "%s is there twice", g.ID))
		}
		ids[g.ID] = true
		if t := strings.TrimSpace(g.Title); t == "" || len([]rune(t)) > maxTitle {
			fs = append(fs, stop(at+".title", "1 to %d characters", maxTitle))
		}
		x := &goal{id: g.ID, title: strings.TrimSpace(g.Title), level: sc.index(g.Level), percent: 100, match: g.Match}
		out = append(out, x)
		if x.level < 0 {
			fs = append(fs, stop(at+".level", "%q is not a level of its scale: %s", g.Level, sc.ids()))
		}
		var err error
		if x.by, err = parseDay(g.By); err != nil {
			fs = append(fs, stop(at+".by", "%v", err))
		}
		if g.Percent != nil {
			if x.percent = *g.Percent; x.percent < 1 || x.percent > 100 {
				fs = append(fs, stop(at+".percent", "1 to 100"))
			}
		}
		if err := checkMatch(&g.Match, false); err != nil {
			fs = append(fs, stop(at+".match", "%v", err))
		}
	}
	return out, fs
}

// readExemption reads a ScorecardExemption entity. It is nil when a finding
// stops it.
func (s *set) readExemption(e *entity, now time.Time) (*exemption, []finding) {
	var sp exemptionSpec
	if err := e.decodeSpec(&sp); err != nil {
		return nil, []finding{stop("", "spec: %v", err)}
	}
	x := &exemption{ref: e.ref(), owner: ownerOf(sp.Owner), card: celx.NormalizeRef(sp.Scorecard, cardKind), checks: sp.Checks, match: sp.Match}
	var fs []finding
	add := func(f finding) { fs = append(fs, f) }
	if sp.Owner == "" {
		add(stop("spec.owner", "required, so someone answers for the exemption"))
	}
	if r := strings.TrimSpace(sp.Reason); r == "" || len([]rune(r)) > maxReason {
		add(stop("spec.reason", "1 to %d characters", maxReason))
	}
	if err := checkMatch(&sp.Match, true); err != nil {
		add(stop("spec.match", "%v", err))
	}
	if len(sp.Checks) == 0 || len(sp.Checks) > maxChecks {
		add(stop("spec.checks", "1 to %d check ids", maxChecks))
	}
	ns := e.Metadata.Namespace
	switch c := s.cards[x.card]; {
	case !strings.HasPrefix(x.card, cardKind+":"+ns+"/"):
		add(stop("spec.scorecard", "%q is not a Scorecard in the exemption's own namespace: whoever answers for a scorecard decides who is exempt, so put the exemption beside it, and write the scorecard as %s/<name>", sp.Scorecard, ns))
	case s.ents[x.card] == nil:
		add(stop("spec.scorecard", "there is no %s", x.card))
	case c == nil:
		add(finding{field: "spec.scorecard", warning: true, msg: x.card + " has a problem of its own and is not applied until it is fixed"})
	default:
		for i, id := range sp.Checks {
			if !slices.ContainsFunc(c.checks, func(k *check) bool { return k.id == id }) {
				add(stop(fmt.Sprintf("spec.checks[%d]", i), "%q is not a check of the scorecard", id))
			}
		}
	}
	var err error
	if x.expires, err = parseDay(sp.Expires); err != nil {
		add(stop("spec.expires", "%v", err))
	} else if today := day(now); x.expires.After(today.AddDate(1, 0, 0)) {
		add(stop("spec.expires", "at most a year ahead, so that someone looks at it again: %s or before", today.AddDate(1, 0, 0).Format(time.DateOnly)))
	} else if x.expires.Before(today) {
		add(finding{field: "spec.expires", warning: true, msg: "it has ended, so the checks count again: remove it, or give it a later date if it is still needed"})
	}
	if slices.ContainsFunc(fs, func(f finding) bool { return f.stops }) {
		return nil, fs
	}
	return x, fs
}

// near suggests a fact that is offered and about the same thing as n.
func (r *registry) near(n string) string {
	about, _, _ := strings.Cut(n, ".")
	var same []string
	for _, f := range slices.Sorted(maps.Keys(r.facts)) {
		if strings.HasPrefix(f, about+".") {
			same = append(same, "facts."+f)
		}
	}
	if len(same) == 0 {
		return ""
	}
	return "; there is " + strings.Join(same[:min(len(same), 5)], ", ")
}
