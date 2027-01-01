package main

import (
	"cmp"
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/authz"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/catalog"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/core"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/findings"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/running"
)

// The Security page: how everything a person can read stands. Every number
// is counted from those entities alone, and which problems one has is told
// only to who can see them.

const (
	defRows    = 25
	maxRows    = 200
	maxSearch  = 200
	bigOutline = 1000 // entities, from which the catalog's list is kept to ask whether it changed
	maxNamed   = 5    // teams, packages or tools named in one row
	readAtOnce = 2    // requests that read the problems of many entities
)

// What the page lists.
const (
	showServices   = "services"
	showProblems   = "problems"
	showAccepted   = "accepted"
	showNotScanned = "notScanned"
)

// The states an entity can be in besides its most urgent level.
const (
	stateClean      = "clean"
	stateNotScanned = "notScanned"
)

// states are all, the worst first.
var states = []string{levelNames[fixNow], levelNames[fixSoon], levelNames[plan], stateNotScanned, levelNames[later], stateClean}

// state is how st is in one word. What isn't scanned is told before the
// problems that can wait.
func (s *standing) state() string {
	switch {
	case s == nil:
		return stateNotScanned
	case s.FixNow > 0:
		return levelNames[fixNow]
	case s.FixSoon > 0:
		return levelNames[fixSoon]
	case s.Plan > 0:
		return levelNames[plan]
	case !s.Scanned:
		return stateNotScanned
	case s.Later > 0:
		return levelNames[later]
	}
	return stateClean
}

// asked is what the page asks for.
type asked struct {
	show                       string
	owner, within, environment string
	state, level, kind, tool   string
	fix                        string // yes, no
	late                       bool
	q                          string
	page, limit                int
}

func readAsked(q url.Values) (a asked, problem string) {
	a = asked{show: cmp.Or(q.Get("show"), showServices), owner: strings.ToLower(q.Get("owner")), within: strings.ToLower(q.Get("within")),
		environment: strings.ToLower(q.Get("environment")), state: q.Get("state"), level: q.Get("level"), kind: q.Get("kind"), tool: q.Get("tool"),
		fix: q.Get("fix"), late: q.Get("late") == "true", q: strings.ToLower(strings.TrimSpace(q.Get("q")))}
	one := func(name, v string, of []string) {
		if v != "" && !slices.Contains(of, v) && problem == "" {
			problem = name + " is one of " + strings.Join(of, ", ")
		}
	}
	one("show", a.show, []string{showServices, showProblems, showAccepted, showNotScanned})
	one("state", a.state, states)
	one("level", a.level, levelNames[:])
	one("kind", a.kind, kindNames)
	one("fix", a.fix, []string{"yes", "no"})
	if problem == "" && (len(a.q) > maxSearch || len(a.tool) > maxSearch) {
		problem = fmt.Sprintf("q and tool are at most %d characters", maxSearch)
	}
	if problem != "" {
		return a, problem
	}
	a.page, a.limit, problem = paging(q)
	return a, problem
}

var kindNames = []string{string(findings.Vulnerability), string(findings.Code), string(findings.Secret), string(findings.Configuration)}

func paging(q url.Values) (page, limit int, problem string) {
	page, limit = 1, defRows
	for _, n := range []struct {
		name string
		to   *int
		most int
	}{{"page", &page, 1 << 20}, {"limit", &limit, maxRows}} {
		if v := q.Get(n.name); v != "" {
			x, err := strconv.Atoi(v)
			if err != nil || x < 1 || x > n.most {
				return 0, 0, n.name + " is 1 to " + strconv.Itoa(n.most)
			}
			*n.to = x
		}
	}
	return page, limit, ""
}

// cut is the asked page of all.
func cut[T any](all []T, page, limit int) []T {
	from := min((page-1)*limit, len(all))
	return all[from:min(from+limit, len(all))]
}

// unit is something the page counts: a component or resource with all its
// instances, a Repository with code of its own or, in one environment, an
// instance.
type unit struct {
	catalog.OutlineItem
	*kept
	open bool // the person can see its problems
}

func (u *unit) st() *standing {
	if u.standing == nil {
		return &standing{}
	}
	return u.standing
}

// seen is what a person sees.
type seen struct {
	asked
	records
	today        day
	complete     bool
	units        []*unit // what owner, within and environment select
	titles       map[string]string
	environments []string
	inside       map[string][]*kept // the instances of each
	within       int                // for how many days a scan counts
}

func (s *server) unavailable(w http.ResponseWriter, r *http.Request, err error, what string) {
	slog.WarnContext(r.Context(), "cannot answer", "path", r.URL.Path, "err", err)
	writeError(w, http.StatusServiceUnavailable, "unavailable", what)
}

const (
	noResults     = "The results can't be read right now."
	noCatalog     = "The catalog can't be read right now."
	noPermissions = "Permissions can't be checked right now."
	noIdentity    = "sign in to see security problems"
)

// see finds what the person sees, or writes why it can't.
func (s *server) see(w http.ResponseWriter, r *http.Request) (*seen, bool) {
	a, problem := readAsked(r.URL.Query())
	if problem != "" {
		writeError(w, http.StatusBadRequest, "bad_request", problem)
		return nil, false
	}
	identity := r.Header.Get(core.IdentityHeader)
	if identity == "" {
		writeError(w, http.StatusUnauthorized, "unauthorized", noIdentity)
		return nil, false
	}
	have, err := s.snapshot(r.Context())
	if err != nil {
		s.unavailable(w, r, err, noResults)
		return nil, false
	}
	// With what they belong to, for its titles.
	out, err := s.catalog.Outline(r.Context(), identity, s.outline.Load(), "component", "domain", "environment", "group", "instance", "repository", "resource", "system")
	if err != nil {
		s.unavailable(w, r, err, noCatalog)
		return nil, false
	}
	if len(out.Items) >= bigOutline {
		s.outline.Store(out)
	}
	p := &seen{asked: a, records: have, today: dayOf(s.now()), complete: out.Complete, titles: map[string]string{}, environments: []string{}, inside: map[string][]*kept{}, within: *s.config().ScanWithin}
	for _, k := range have.entities {
		if k.parent != "" {
			p.inside[k.parent] = append(p.inside[k.parent], k)
		}
	}
	can := make(map[string]bool, len(out.Items))
	for _, e := range out.Items {
		can[e.Ref] = true
		if e.Title != "" {
			p.titles[e.Ref] = e.Title
		}
		if strings.HasPrefix(e.Ref, "environment:") {
			p.environments = append(p.environments, e.Ref)
		}
	}
	slices.Sort(p.environments)
	for _, e := range out.Items {
		k := have.entities[e.Ref]
		if k == nil {
			continue
		}
		p.complete = p.complete && k.standing != nil
		if a.environment != "" {
			if k.environment != a.environment {
				continue
			}
		} else if k.parent != "" && can[k.parent] {
			continue // it counts with what it is an instance of
		}
		if a.owner != "" && e.Owner != a.owner || a.within != "" && !slices.Contains(e.Ancestors, a.within) {
			continue
		}
		p.units = append(p.units, &unit{OutlineItem: e, kept: k})
	}
	return p, true
}

// openUp finds out which of units the person can see the problems of. It is
// asked only about those an answer tells of: a company has many thousands.
func (s *server) openUp(w http.ResponseWriter, r *http.Request, units []*unit) bool {
	if len(units) == 0 {
		return true
	}
	checks := make([]authz.Check, len(units))
	for i, u := range units {
		checks[i] = s.mayRead(u.Ref)
	}
	allow, err := s.authz.AllowedBatch(r.Context(), r.Header.Get(core.IdentityHeader), checks)
	if err != nil {
		s.unavailable(w, r, err, noPermissions)
		return false
	}
	for i, u := range units {
		u.open = allow[i]
	}
	return true
}

func (s *server) mayRead(ref string) authz.Check {
	return authz.Check{Permission: s.permRead(), Resource: &authz.Resource{Type: "catalog-entity", Ref: ref}}
}

// heavy waits for its turn to read the problems of many entities.
func (s *server) heavy(ctx context.Context) (done func(), err error) {
	select {
	case s.reading <- struct{}{}:
		return func() { <-s.reading }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// withProblems are the units that have any.
func (p *seen) withProblems() (out []*unit) {
	for _, u := range p.units {
		if len(u.st().Tools) > 0 {
			out = append(out, u)
		}
	}
	return out
}

// opened are the refs of the units whose problems the person can see, and
// the units by ref.
func (p *seen) opened() (refs []string, by map[string]*unit) {
	by = map[string]*unit{}
	for _, u := range p.units {
		if u.open {
			refs = append(refs, u.Ref)
			by[u.Ref] = u
		}
	}
	return refs, by
}

type refJSON struct {
	Ref   string `json:"ref"`
	Title string `json:"title,omitempty"`
}

func (p *seen) named(ref string) refJSON { return refJSON{ref, p.titles[ref]} }

type countsJSON struct {
	FixNow   int `json:"fixNow"`
	FixSoon  int `json:"fixSoon"`
	Plan     int `json:"plan"`
	Later    int `json:"later"`
	Late     int `json:"late"`
	Accepted int `json:"accepted"` // by a RiskAcceptance, or in a tool
}

func (s *standing) numbers(today day) countsJSON {
	late, _ := s.late(today)
	return countsJSON{s.FixNow, s.FixSoon, s.Plan, s.Later, late, s.Accepted + s.InTools}
}

func (c *countsJSON) add(o countsJSON) {
	c.FixNow += o.FixNow
	c.FixSoon += o.FixSoon
	c.Plan += o.Plan
	c.Later += o.Later
	c.Late += o.Late
	c.Accepted += o.Accepted
}

type unitJSON struct {
	Ref      string     `json:"ref"`
	Title    string     `json:"title,omitempty"`
	Owner    *refJSON   `json:"owner,omitempty"`
	State    string     `json:"state"`
	Counts   countsJSON `json:"counts"`
	DaysLate int        `json:"daysLate,omitempty"` // of the latest
	NextDue  string     `json:"nextDue,omitempty"`  // from today on
	Scanned  bool       `json:"scanned"`
	OldestAt *time.Time `json:"oldestScanAt,omitempty"`
	Running  bool       `json:"running"`
	Message  string     `json:"message,omitempty"` // why it isn't scanned
	Open     bool       `json:"canSeeProblems"`
}

func (p *seen) unit(u *unit) unitJSON {
	st := u.st()
	out := unitJSON{Ref: u.Ref, Title: u.Title, State: u.standing.state(), Counts: st.numbers(p.today), Scanned: st.Scanned, Running: st.How == running.Deployed, Open: u.open}
	_, out.DaysLate = st.late(p.today)
	next := day(0)
	for d := range st.Due {
		if d >= p.today && (next == 0 || d < next) {
			next = d
		}
	}
	out.NextDue = next.String()
	if !st.Oldest.IsZero() {
		out.OldestAt = &st.Oldest
	}
	if u.Owner != "" {
		o := p.named(u.Owner)
		out.Owner = &o
	}
	if !st.Scanned {
		out.Message = p.why(u.kept)
	}
	return out
}

// why is why not all of k is scanned.
func (p *seen) why(k *kept) string {
	if k.standing == nil {
		return "It hasn't been looked at yet."
	}
	if strings.HasPrefix(k.entity, "repository:") {
		return "No scan of its code for vulnerabilities was sent. Other problems in it are listed."
	}
	family := append([]*kept{k}, p.inside[k.entity]...)
	slices.SortFunc(family, func(a, b *kept) int { return strings.Compare(a.entity, b.entity) })
	images := 0
	for _, o := range family {
		for _, u := range o.uses {
			images++
			if u.Pinned() == "" {
				return "No registry that kigumi reads has " + u.Image + ", so its scans can't be found."
			}
		}
	}
	if images == 0 {
		return cmp.Or(k.message, "No image of it is known.")
	}
	reason := ""
	for _, o := range family {
		for _, u := range o.uses {
			name := u.Image
			sub := p.subjects[u.Pinned()]
			if sub == nil {
				return "The scans of " + name + " are still being looked up."
			}
			newest := time.Time{}
			for _, a := range sub.answers {
				for _, sc := range a.Scans {
					if slices.Contains(sc.Kinds, findings.Vulnerability) && sc.ObservedAt.After(newest) {
						newest = sc.ObservedAt
					}
				}
				if a.Reason != "" && a.Reason != findings.NotScanned && a.Reason != findings.NotFound {
					reason = cmp.Or(reason, a.Message)
				}
			}
			switch {
			case newest.IsZero():
				reason = cmp.Or(reason, name+" has no scan.")
			case newest.Before(k.standing.At.AddDate(0, 0, -p.within)):
				reason = cmp.Or(reason, "The last scan of "+name+" is from "+newest.UTC().Format(time.DateOnly)+", which is too old to count.")
			}
		}
	}
	return cmp.Or(reason, k.message, "What one of its instances runs isn't known.")
}

// listed are the units the page lists, the worst first.
func (p *seen) listed() []*unit {
	var out []*unit
	for _, u := range p.units {
		state := u.standing.state()
		late, _ := u.st().late(p.today)
		if p.state != "" && state != p.state || p.late && late == 0 || p.show == showNotScanned && u.st().Scanned ||
			p.q != "" && !strings.Contains(u.Ref, p.q) && !strings.Contains(strings.ToLower(u.Title), p.q) {
			continue
		}
		out = append(out, u)
	}
	slices.SortFunc(out, func(a, b *unit) int {
		x, y := a.st().numbers(p.today), b.st().numbers(p.today)
		return cmp.Or(slices.Index(states, a.standing.state())-slices.Index(states, b.standing.state()), y.FixNow-x.FixNow, y.Late-x.Late, y.FixSoon-x.FixSoon, y.Plan-x.Plan, y.Later-x.Later, strings.Compare(a.Ref, b.Ref))
	})
	return out
}

// asksUrgent says that only problems that can't wait fit.
func (p *asked) asksUrgent() bool { return p.q == "" && p.level != later.String() }

// fitting gives each the problems of the units in which one can fit.
func (s *server) fitting(ctx context.Context, p *seen, refs []string, by map[string]*unit, each func(ref string, items []*item)) error {
	if !p.asksUrgent() {
		return s.items(ctx, refs, each)
	}
	return s.urgentItems(ctx, slices.DeleteFunc(slices.Clone(refs), func(ref string) bool { return !by[ref].standing.hasUrgent() }), each)
}

// fits says whether the person asked for b, besides a search.
func (p *asked) fits(b *brief, today day) bool {
	if p.level != "" && b.level.String() != p.level || p.level == "" && p.q == "" && b.level == later {
		return false
	}
	if p.kind != "" && string(b.of.Value().kind) != p.kind || p.tool != "" && !slices.Contains(lines(b.tools.Value()), p.tool) || p.late && (b.due == 0 || b.due >= today) {
		return false
	}
	return p.fix == "" || (p.fix == "yes") == b.fixable
}

// fitsItem says whether the person asked for i, which is open.
func (p *asked) fitsItem(i *item, today day) bool {
	if i.By != "" {
		return false
	}
	if b := i.brief(); !p.fits(&b, today) {
		return false
	}
	return p.q == "" || strings.Contains(strings.ToLower(i.ID), p.q) || strings.Contains(strings.ToLower(i.Title), p.q) || i.Package != nil && strings.Contains(strings.ToLower(i.Package.Name), p.q) ||
		i.Location != nil && strings.Contains(strings.ToLower(i.Location.Path), p.q) || slices.ContainsFunc(i.Aliases, func(a string) bool { return strings.Contains(strings.ToLower(a), p.q) })
}

// fixable says that something can be done: there is a version without the
// problem, or it is in the team's own code.
func (i *item) fixable() bool {
	return i.Package == nil || i.Package.Fix == findings.FixAvailable || len(i.Package.FixedIn) > 0
}

// problemRow is a problem in all entities that have it.
type problemRow struct {
	named
	worst    brief
	entities int
	owners   map[string]int
	packages map[string]bool
	tools    map[string]bool
	fixable  bool
}

// gather are the problems in the units that were asked for, the most urgent
// first, and the tools that found any.
func (s *server) gather(ctx context.Context, p *seen) ([]*problemRow, []string, error) {
	refs, by := p.opened()
	rows, tools := map[string]*problemRow{}, map[string]bool{}
	add := func(ref string, b *brief, had map[string]bool) {
		of := b.of.Value()
		r := rows[of.id]
		if r == nil {
			r = &problemRow{named: of, worst: *b, owners: map[string]int{}, packages: map[string]bool{}, tools: map[string]bool{}}
			rows[of.id] = r
		} else if b.before(&r.worst) {
			r.named, r.worst = of, *b
		}
		r.fixable = r.fixable || b.fixable
		if name := b.pkg.Value(); name != "" {
			r.packages[name] = true
		}
		for _, t := range lines(b.tools.Value()) {
			r.tools[t] = true
		}
		if !had[of.id] {
			had[of.id] = true
			r.entities++
			if o := by[ref].Owner; o != "" {
				r.owners[o]++
			}
		}
	}
	units := make([]*unit, len(refs))
	for i, ref := range refs {
		units[i] = by[ref]
		for _, t := range by[ref].st().Tools {
			tools[t] = true
		}
	}
	if p.asksUrgent() {
		all, err := s.urgentOnes(ctx, p.records, units)
		if err != nil {
			return nil, nil, err
		}
		for _, ref := range refs {
			had := map[string]bool{}
			for i := range all[ref] {
				if b := &all[ref][i]; p.fits(b, p.today) {
					add(ref, b, had)
				}
			}
		}
	} else {
		done, err := s.heavy(ctx)
		if err != nil {
			return nil, nil, err
		}
		defer done()
		err = s.items(ctx, refs, func(ref string, items []*item) {
			had := map[string]bool{}
			for _, i := range items {
				if p.fitsItem(i, p.today) {
					b := i.brief()
					add(ref, &b, had)
				}
			}
		})
		if err != nil {
			return nil, nil, err
		}
	}
	out := make([]*problemRow, 0, len(rows))
	for _, r := range rows {
		out = append(out, r)
	}
	slices.SortFunc(out, func(a, b *problemRow) int {
		if d := cmp.Or(cmp.Compare(b.worst.level, a.worst.level), b.entities-a.entities); d != 0 {
			return d
		}
		switch {
		case a.worst.before(&b.worst):
			return -1
		case b.worst.before(&a.worst):
			return 1
		}
		return strings.Compare(a.named.id, b.named.id)
	})
	return out, sortedKeys(tools), nil
}

func sortedKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

// firsts are the first of all, and how many there are.
func firsts(all []string) ([]string, int) { return all[:min(len(all), maxNamed)], len(all) }

type problemJSON struct {
	ID       string            `json:"id"`
	Title    string            `json:"title,omitempty"`
	Kind     findings.Kind     `json:"kind"`
	Severity findings.Severity `json:"severity"`
	Level    string            `json:"level"`
	Due      string            `json:"due,omitempty"` // the first of all
	Exploit  *attacked         `json:"exploited,omitempty"`
	Likely   float32           `json:"likely,omitempty"` // its EPSS score
	Fixable  bool              `json:"fixable"`
	Entities int               `json:"entities"`
	Packages []string          `json:"packages"`
	Package  int               `json:"packageCount"`
	Owners   []refJSON         `json:"owners"`
	Teams    int               `json:"teams"`
	Tools    []string          `json:"tools"`
}

func (p *seen) problem(r *problemRow, l *lists, abouts map[string]about) problemJSON {
	ids := r.ids()
	out := problemJSON{ID: r.id, Title: cmp.Or(r.title, abouts[r.id].title), Kind: r.kind, Severity: r.worst.severity, Level: r.worst.level.String(), Due: r.worst.due.String(),
		Likely: max(0, l.likely(ids...)), Fixable: r.fixable, Entities: r.entities, Owners: []refJSON{}, Teams: len(r.owners), Tools: sortedKeys(r.tools)}
	if a, ok := l.attack(ids...); ok {
		out.Exploit = &a
	}
	out.Packages, out.Package = firsts(sortedKeys(r.packages))
	owners := make([]string, 0, len(r.owners))
	for o := range r.owners {
		owners = append(owners, o)
	}
	slices.SortFunc(owners, func(a, b string) int { return cmp.Or(r.owners[b]-r.owners[a], strings.Compare(a, b)) })
	for _, o := range owners[:min(len(owners), maxNamed)] {
		out.Owners = append(out.Owners, p.named(o))
	}
	return out
}

type acceptedJSON struct {
	Ref       string  `json:"ref"`
	Problem   string  `json:"problem"`
	Decision  string  `json:"decision"`
	Owner     refJSON `json:"owner"`
	Reason    string  `json:"reason"`
	Link      string  `json:"link,omitempty"`
	Since     string  `json:"since"`
	Until     string  `json:"until,omitempty"`
	DaysLeft  *int    `json:"daysLeft,omitempty"`
	Entities  int     `json:"entities"`              // of those the person can see
	Applied   int     `json:"applied"`               // in how many of them a problem doesn't count because of it
	Earlier   string  `json:"endsEarlier,omitempty"` // the day it ends in one of them, when that is before Until
	NotCounts string  `json:"notCounted,omitempty"`
}

// decided are the RiskAcceptances for units whose problems the person can
// see, what ends first at the top.
func (s *server) decided(ctx context.Context, p *seen) ([]acceptedJSON, error) {
	all, err := s.acceptances(ctx)
	if err != nil {
		return nil, err
	}
	_, by := p.opened()
	of := map[string][]*unit{} // units by what is in them
	for ref, u := range by {
		of[ref] = append(of[ref], u)
	}
	for ref, k := range p.entities {
		if u := by[k.parent]; u != nil {
			of[ref] = append(of[ref], u)
		}
	}
	out := []acceptedJSON{}
	for _, a := range all {
		units := map[*unit]bool{}
		for _, ref := range a.Entities {
			for _, u := range of[ref] {
				units[u] = true
			}
		}
		if len(units) == 0 || p.q != "" && !strings.Contains(strings.ToLower(a.Ref+" "+a.Spec.Problem+" "+a.Spec.Reason), p.q) {
			continue
		}
		x := acceptedJSON{Ref: a.Ref, Problem: a.Spec.Problem, Decision: a.Spec.Decision, Owner: p.named(a.Spec.Owner), Reason: a.Spec.Reason, Link: a.Spec.Link,
			Since: a.Since.String(), Until: a.Until.String(), Entities: len(units)}
		if a.Until != 0 {
			left := int(a.Until - p.today)
			x.DaysLeft = &left
		}
		early := day(0)
		for u := range units {
			o, ok := u.st().Outcomes[a.Ref]
			switch {
			case !ok:
			case o.Why != "":
				x.NotCounts = whys[o.Why]
			default:
				x.Applied++
				if o.Ends != 0 && (a.Until == 0 || o.Ends < a.Until) && (early == 0 || o.Ends < early) {
					early = o.Ends
				}
			}
		}
		x.Earlier = early.String()
		out = append(out, x)
	}
	slices.SortFunc(out, func(a, b acceptedJSON) int {
		end := func(x acceptedJSON) string { return cmp.Or(x.Earlier, x.Until, "9999") }
		return cmp.Or(strings.Compare(end(a), end(b)), strings.Compare(a.Ref, b.Ref))
	})
	return out, nil
}

// listJSON is how current one of the public lists is.
type listJSON struct {
	Source  string     `json:"source"`
	Checked *time.Time `json:"checkedAt,omitempty"`
	Day     string     `json:"day,omitempty"` // of the scores
	Old     bool       `json:"old"`           // too old, or never read
}

func (s *server) listsJSON(ctx context.Context) (map[string]listJSON, error) {
	c, l, out := s.config(), s.lists.Load(), map[string]listJSON{}
	for name, source := range map[string]string{listKEV: c.KEV.Source, listEPSS: c.EPSS.Source} {
		x := listJSON{Source: source}
		if source != sourceOff {
			row, err := s.listRow(ctx, name)
			if err != nil {
				return nil, err
			}
			if row != nil && row.checked > 0 {
				at := time.Unix(row.checked, 0).UTC()
				x.Checked = &at
			}
			x.Old = x.Checked == nil || s.now().Sub(*x.Checked) > staleAfter
		}
		if name == listEPSS && l.epss != nil {
			x.Day = l.epss.day
		}
		out[name] = x
	}
	return out, nil
}

// handleOverview answers the summary and one page of a list.
func (s *server) handleOverview(w http.ResponseWriter, r *http.Request) {
	p, ok := s.see(w, r)
	if !ok {
		return
	}
	ls, err := s.listsJSON(r.Context())
	if err != nil {
		s.unavailable(w, r, err, noResults)
		return
	}
	type count struct {
		State    string `json:"state"`
		Entities int    `json:"entities"`
	}
	by, sum, late, tools := make([]count, len(states)), countsJSON{}, 0, []string{}
	for i, st := range states {
		by[i].State = st
	}
	for _, u := range p.units {
		by[slices.Index(states, u.standing.state())].Entities++
		n := u.st().numbers(p.today)
		sum.add(n)
		if n.Late > 0 {
			late++
		}
	}
	items, total := []any{}, 0
	switch p.show {
	case showProblems:
		if !s.openUp(w, r, p.withProblems()) {
			return
		}
		rows, found, err := s.gather(r.Context(), p)
		var abouts map[string]about
		shown := cut(rows, p.page, p.limit)
		if err == nil {
			ids := make([]string, len(shown))
			for i, x := range shown {
				ids[i] = x.id
			}
			abouts, err = s.abouts(r.Context(), ids)
		}
		if err != nil {
			s.unavailable(w, r, err, noResults)
			return
		}
		total, tools = len(rows), found
		for _, x := range shown {
			items = append(items, p.problem(x, s.lists.Load(), abouts))
		}
	case showAccepted:
		if !s.openUp(w, r, p.units) {
			return
		}
		all, err := s.decided(r.Context(), p)
		if err != nil {
			s.unavailable(w, r, err, noResults)
			return
		}
		total = len(all)
		for _, x := range cut(all, p.page, p.limit) {
			items = append(items, x)
		}
	default:
		us := p.listed()
		total = len(us)
		us = cut(us, p.page, p.limit)
		if !s.openUp(w, r, us) {
			return
		}
		for _, u := range us {
			items = append(items, p.unit(u))
		}
	}
	envs := []refJSON{}
	for _, e := range p.environments {
		envs = append(envs, p.named(e))
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{"complete": p.complete, "entities": len(p.units), "states": by, "problems": sum, "lateEntities": late, "lists": ls,
		"trend": p.trend(), "list": map[string]any{"show": p.show, "items": items, "total": total, "tools": tools}, "environments": envs})
}
