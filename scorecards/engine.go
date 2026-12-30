package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/catalog"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/entitymatch"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/events"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/facts"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/health"
)

const (
	stepEvery = 2 * time.Second
	// sweepEvery is how often each scorecard is applied to the whole
	// catalog, which heals whatever no event told of.
	sweepEvery = time.Hour
	// manyGap and missedGap are the least time between two sweeps of a
	// scorecard for changes told in bulk, and for ones that may have been
	// missed.
	manyGap   = time.Minute
	missedGap = 10 * time.Minute
	retryGap  = 30 * time.Second // after a sweep that failed
	// lateGap is when a scorecard is applied again after a fact source
	// couldn't tell, such as one that still starts. It doubles while that
	// lasts, up to sweepEvery.
	lateGap = time.Minute
	// toldGap takes manyGap's place while facts are missing, for a source
	// that then tells it knows more, as after a first start. Only the first
	// few times: a source could go on like that, and a sweep of a large
	// catalog takes a while.
	toldGap  = 10 * time.Second
	toldUpTo = 4 * lateGap // of late.wait, so three times
	// maxPending is how many entities are looked at one by one.
	maxPending = 500
	purgeEvery = 24 * time.Hour
	// condResults is the health condition about the results.
	condResults = "ResultsCurrent"
)

// Why a result changed.
const (
	becauseCard   = "scorecard" // or its scale, exemptions or dates
	becauseEntity = "entity"
	becauseFact   = "fact" // or something else the entity depends on
)

// pending is what events told of and no step has looked at yet.
type pending struct {
	mu      sync.Mutex
	refs    map[string]bool
	many    bool // more changed than was told one by one
	related bool // something other entities depend on did
	missed  bool // events may have been missed
}

// add takes a few refs; more are a sweep.
func (p *pending) add(refs ...string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.refs == nil {
		p.refs = map[string]bool{}
	}
	for _, r := range refs {
		p.refs[r] = true
	}
	if len(p.refs) > maxPending {
		p.refs, p.many = map[string]bool{}, true
	}
}

func (p *pending) mark(many, related, missed bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.many, p.related, p.missed = p.many || many, p.related || related, p.missed || missed
}

func (p *pending) take() (refs []string, many, related, missed bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	refs, many, related, missed = slices.Sorted(maps.Keys(p.refs)), p.many, p.related, p.missed
	p.refs, p.many, p.related, p.missed = nil, false, false, false
	return refs, many, related, missed
}

// parents are the kinds others are inside or run in, so what an expression
// reads with within and tier can change with them.
var parents = []string{"environment", "group", "domain", "system", "component", "resource"}

// heard takes a change the catalog told of.
func (s *server) heard(c catalog.Change) {
	switch c.Change {
	case catalog.Relist:
		s.pending.mark(false, false, true)
	case catalog.Many:
		s.pending.mark(true, true, false)
	default:
		s.pending.add(c.Ref())
		if slices.Contains(parents, c.Kind) {
			s.pending.mark(false, true, false)
		}
	}
}

// run keeps the results current until ctx ends. Every replica hears what
// changes, so that any can take over; one works.
func (s *server) run(ctx context.Context) {
	w := catalog.NewWatcher(s.catalog.Core, s.catalog.Token, catalog.WatcherOptions{})
	s.sets.Watch(w, cardKind, scaleKind, exemptionKind)
	s.envs.Watch(w, "environment")
	s.hierarchy.Watch(w, parents...)
	w.On(nil, s.heard)
	inf := events.NewInformer(s.catalog.Core, s.catalog.Token, events.InformerOptions{
		Name: "facts", Types: []string{facts.Changed},
		List: func(context.Context) error { s.pending.mark(false, false, true); return nil },
		OnEvent: func(ev events.Received) {
			if ev.Subject == "" {
				s.pending.mark(true, false, false)
			} else {
				s.pending.add(ev.Subject)
			}
		},
	})
	var wg sync.WaitGroup
	wg.Go(func() { s.events.Run(ctx) })
	wg.Go(func() { w.Run(ctx) })
	wg.Go(func() { inf.Run(ctx) })
	wg.Go(func() { s.rec.db.Lead(ctx, "results", s.lead) })
	wg.Wait()
}

// lead is the work of the one replica that does it.
func (s *server) lead(ctx context.Context) {
	// What the last one heard and did not get to is not known here.
	s.pending.mark(false, false, true)
	e := &engine{s: s, retry: map[string]time.Time{}}
	var wg sync.WaitGroup
	defer wg.Wait()
	wg.Go(func() { (&teller{s: s}).run(ctx) }) // apart, so that a slow notify.v1 holds up no result
	t := time.NewTicker(stepEvery)
	defer t.Stop()
	for ctx.Err() == nil {
		e.step(ctx)
		select {
		case <-ctx.Done():
		case <-t.C:
		}
	}
	// The next leader's to tell from now on.
	s.metrics.standing.Reset()
	s.metrics.lastSweep.Reset()
	s.health.Remove(condResults)
}

type engine struct {
	s      *server
	swept  map[string]sweep // nil until read
	retry  map[string]time.Time
	late   map[string]late // the scorecards measured without all facts
	purged time.Time
}

// late is when a scorecard is applied again for facts that were missing.
type late struct {
	at   time.Time
	wait time.Duration
}

// missed notes whether c was measured without what a source should have
// told. all is for a sweep, which settles what was missing before.
func (e *engine) missed(c *card, was, all bool, now time.Time) {
	l, had := e.late[c.ref]
	switch {
	case !was && all:
		delete(e.late, c.ref)
	case was && (all || !had):
		l.wait = min(max(2*l.wait, lateGap), sweepEvery)
		l.at = now.Add(l.wait)
		if e.late == nil {
			e.late = map[string]late{}
		}
		e.late[c.ref] = l
	}
}

// step looks once at what changed, and applies the scorecards that are due
// to the whole catalog.
func (e *engine) step(ctx context.Context) {
	err := e.work(ctx)
	switch {
	case ctx.Err() != nil:
	case err != nil:
		if c, ok := e.s.health.Get(condResults); !ok || c.Status == health.True { // once, not every step
			slog.WarnContext(ctx, "cannot bring results up to date; trying again", "err", err)
		}
		e.s.health.Set(condResults, false, "Late", "The latest changes aren't in the results yet: "+clip(err.Error(), maxMessageOut))
	default:
		e.s.health.Set(condResults, true, "Current", "")
	}
}

func (e *engine) work(ctx context.Context) error {
	s := e.s
	set, complete := s.sets.Load(ctx)
	if !complete || set == nil {
		// What is missing can still come: nothing drops for it.
		return errors.New("the catalog has not listed every scorecard yet")
	}
	if set.facts.unread {
		return errors.New("kigumi has not told which plugins offer facts yet")
	}
	if e.swept == nil {
		swept, err := s.rec.sweeps(ctx)
		if err != nil {
			return err
		}
		e.swept = swept
	}
	now := s.now()
	for ref := range e.swept {
		if set.ents[ref] == nil { // one that has a problem keeps its results until it is fixed
			if err := s.rec.forget(ctx, ref); err != nil {
				return err
			}
			delete(e.swept, ref)
			delete(e.late, ref)
			s.metrics.forget(ref)
		}
	}
	if now.Sub(e.purged) >= purgeEvery {
		if err := s.rec.purge(ctx, now); err != nil {
			return err
		}
		e.purged = now
	}
	asked, err := s.rec.asks(ctx)
	if err != nil {
		return err
	}
	refs, many, related, missed := s.pending.take()
	var errs []error
	manyLeft, relatedLeft := false, false
	// The one that waited longest goes first.
	cards := slices.SortedFunc(maps.Values(set.cards), func(a, b *card) int {
		return e.swept[a.ref].at.Compare(e.swept[b.ref].at)
	})
	for _, c := range cards {
		if ctx.Err() != nil {
			break
		}
		rule := set.rule(c, now)
		last, had := e.swept[c.ref]
		gap := now.Sub(last.at)
		wantsRelated := related && c.depends()
		l, isLate := e.late[c.ref]
		bulkGap := manyGap
		if isLate && l.wait <= toldUpTo {
			bulkGap = toldGap
		}
		switch {
		case now.Before(e.retry[c.ref]):
			manyLeft, relatedLeft = manyLeft || many || len(refs) > 0, relatedLeft || wantsRelated
			errs = append(errs, errors.New(c.title+" waits to be tried again"))
			continue
		case !had, last.rule != rule, asked[c.ref] != 0, isLate && !now.Before(l.at), gap >= sweepEvery, missed && gap >= missedGap, (many || wantsRelated) && gap >= bulkGap:
			start := time.Now()
			err := e.sweep(ctx, set, c, rule, now)
			s.metrics.swept(ctx, start, err)
			if err != nil {
				e.retry[c.ref] = now.Add(retryGap)
				manyLeft, relatedLeft = manyLeft || many || len(refs) > 0, relatedLeft || wantsRelated
				errs = append(errs, err)
			} else {
				delete(e.retry, c.ref)
				if at := asked[c.ref]; at != 0 {
					if err := s.rec.answered(ctx, c.ref, at); err != nil {
						errs = append(errs, err)
					}
				}
			}
			continue
		}
		manyLeft, relatedLeft = manyLeft || many, relatedLeft || wantsRelated
		if len(refs) > 0 {
			if err := e.some(ctx, set, c, rule, refs, now); err != nil {
				s.pending.add(refs...)
				errs = append(errs, err)
			}
		}
	}
	s.pending.mark(manyLeft, relatedLeft, false)
	return errors.Join(errs...)
}

// depends reports whether c reads what an entity's own JSON doesn't say.
func (c *card) depends() bool {
	tier, within := c.uses()
	return tier || within || c.match.Asks() != "" || slices.ContainsFunc(c.goals, func(g *goal) bool { return g.match.Asks() != "" })
}

// exemptionsOf are the exemptions from c that count now, in the order of
// their refs.
func (s *set) exemptionsOf(c *card, now time.Time) []*exemption {
	var out []*exemption
	for _, ref := range slices.Sorted(maps.Keys(s.exemptions)) {
		if x := s.exemptions[ref]; x.card == c.ref && x.active(now) {
			out = append(out, x)
		}
	}
	return out
}

// rule is a hash of all that c measures by, today: when it is another, the
// scorecard changed and every entity is measured again.
func (s *set) rule(c *card, now time.Time) string {
	type exempt struct {
		Checks []string
		Match  entitymatch.Match
	}
	in := struct {
		Spec    json.RawMessage
		Global  bool
		Levels  []level
		Coming  []string
		Exempts []exempt
		Facts   []facts.Fact
	}{Spec: s.ents[c.ref].Spec, Global: s.conf.global(c.namespace)}
	for _, l := range c.scale.levels {
		in.Levels = append(in.Levels, level{ID: l.ID, MinScore: l.MinScore}) // a new name or color moves nothing
	}
	for _, k := range c.checks {
		if k.startsOn.After(day(now)) {
			in.Coming = append(in.Coming, k.id)
		}
	}
	for _, x := range s.exemptionsOf(c, now) {
		in.Exempts = append(in.Exempts, exempt{x.checks, x.match})
	}
	for _, n := range c.facts() {
		in.Facts = append(in.Facts, facts.Fact{Name: n, Type: s.facts.facts[n].Type})
	}
	return hash(in)
}

func hash(v any) string {
	b, _ := json.Marshal(v) // sorts a map's keys
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:16])
}

// sweep applies c to the whole catalog.
func (e *engine) sweep(ctx context.Context, set *set, c *card, rule string, now time.Time) error {
	s := e.s
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	excused, err := s.excuses(ctx, set, c, now, 0)
	if err != nil {
		return err
	}
	aims, err := s.aims(ctx, set, c)
	if err != nil {
		return err
	}
	gone, err := s.rec.entities(ctx, c.ref)
	if err != nil {
		return err
	}
	w, missing := s.worldFor(ctx, c), false
	var moved hints
	defer func() { s.publish(context.WithoutCancel(ctx), c, &moved) }() // also of a sweep that got half way
	done, err := s.each(ctx, set.conf, c.namespace, c.match, 0, func(es []*entity) {
		for _, x := range es {
			delete(gone, x.ref())
		}
		was, err := s.measure(ctx, set, c, rule, w, es, excused, aims, now, &moved)
		if err != nil {
			cancel(err)
		}
		missing = missing || was
	})
	if cause := context.Cause(ctx); cause != nil {
		return cause
	}
	if err != nil {
		return err
	}
	if !done {
		return errors.New("the catalog has not listed every entity yet")
	}
	for refs := range slices.Chunk(slices.Sorted(maps.Keys(gone)), pageSize) {
		if err := s.rec.drop(ctx, c.ref, refs); err != nil {
			return err
		}
	}
	sw := sweep{rule, now}
	totals, err := s.rec.swept(ctx, c.ref, sw)
	if err != nil {
		return err
	}
	e.swept[c.ref] = sw
	e.missed(c, missing, true, now)
	s.metrics.stands(c.ref, totals, now)
	return nil
}

// some applies c to the entities refs name.
func (e *engine) some(ctx context.Context, set *set, c *card, rule string, refs []string, now time.Time) error {
	s := e.s
	var es []*entity
	var not []string
	excused, aims := map[string][]string{}, map[string][]string{}
	for _, ref := range refs {
		b, err := s.catalog.ReadAsPlugin(ctx, ref)
		if errors.Is(err, catalog.ErrNotFound) {
			not = append(not, ref)
			continue
		}
		if err != nil {
			return err
		}
		x, err := readEntity(b)
		if err != nil {
			not = append(not, ref)
			continue
		}
		about, err := entitymatch.FromJSON(b)
		if err != nil {
			return err
		}
		m, ok := scope(set.conf, c.namespace, c.match)
		if ok && x.rated() {
			ok, err = s.catalog.Selects(ctx, m, about)
		}
		if err != nil {
			return err
		}
		if !ok || !x.rated() {
			not = append(not, ref)
			continue
		}
		es = append(es, x)
		selects := func(m entitymatch.Match) (bool, error) {
			m, ok := scope(set.conf, c.namespace, m)
			if !ok {
				return false, nil
			}
			return s.catalog.Selects(ctx, m, about)
		}
		for _, ex := range set.exemptionsOf(c, now) {
			ok, err := selects(ex.match)
			if err != nil {
				return err
			}
			if ok {
				excused[ref] = append(excused[ref], ex.checks...)
			}
		}
		for _, g := range c.goals {
			if g.all() {
				continue
			}
			ok, err := selects(g.match)
			if err != nil {
				return err
			}
			if ok {
				aims[ref] = append(aims[ref], g.id)
			}
		}
	}
	w := s.worldFor(ctx, c)
	var moved hints
	defer func() { s.publish(ctx, c, &moved) }()
	for page := range slices.Chunk(es, pageSize) {
		was, err := s.measure(ctx, set, c, rule, w, page, excused, aims, now, &moved)
		if err != nil {
			return err
		}
		e.missed(c, was, false, now)
	}
	for page := range slices.Chunk(not, pageSize) {
		if err := s.rec.drop(ctx, c.ref, page); err != nil {
			return err
		}
	}
	return nil
}

// measure works out how es do on c, keeps what is new and adds it to moved.
// late says that a fact source couldn't tell all it should.
func (s *server) measure(ctx context.Context, set *set, c *card, rule string, w *world, es []*entity, excused, aims map[string][]string, now time.Time, moved *hints) (late bool, _ error) {
	refs := make([]string, len(es))
	for i, e := range es {
		refs[i] = e.ref()
	}
	known, late, err := s.factsOf(ctx, set.facts, refs, c.facts(), true)
	if err != nil {
		return late, err
	}
	was, err := s.rec.rows(ctx, c.ref, refs)
	if err != nil {
		return late, err
	}
	var cs []change
	for i, e := range es {
		r := c.evaluate(e.raw, known[refs[i]], excused[refs[i]], w)
		n := change{row: row{entity: refs[i], place: c.place(r), checks: r.keep(), rule: rule, hash: hash(e.raw), goals: strings.Join(aims[refs[i]], " "), since: now}, was: was[refs[i]], owner: e.owner()}
		if o := n.was; o != nil {
			if o.state == n.state && o.level == n.level {
				n.since = o.since
			}
			if o.place == n.place && o.checks == n.checks && o.rule == n.rule && o.hash == n.hash && o.goals == n.goals {
				continue
			}
			switch {
			case o.rule != n.rule:
				n.reason = becauseCard
			case o.hash != n.hash:
				n.reason = becauseEntity
			default:
				n.reason = becauseFact
			}
			n.tell = c.notify && person(n.owner) && o.state == rated && c.dropped(o.level, n.place)
		}
		cs = append(cs, n)
	}
	if err := s.rec.save(ctx, c.ref, cs, now); err != nil {
		return late, err
	}
	for _, n := range cs {
		moved.add(n)
	}
	s.metrics.measured(len(es), cs)
	return late, nil
}

func (c *card) place(r *result) place {
	p := place{state: r.state, score: r.score}
	if r.state == rated && r.level >= 0 {
		p.level = c.scale.levels[r.level].ID
	}
	return p
}

// keep is r's checks as they are kept.
func (r *result) keep() string {
	out := make([]keptCheck, len(r.checks))
	for i, k := range r.checks {
		out[i] = keptCheck{k.check.id, k.status, clip(k.why, maxMessage)}
	}
	b, _ := json.Marshal(out)
	return string(b)
}

// rated reports whether a scorecard can be for e: never people or their
// accounts, whatever a match says.
func (e *entity) rated() bool { return e.kindRef() != "user" && e.kindRef() != "serviceaccount" }

// excuses are the ids of the checks of c each entity is exempt from, by ref.
func (s *server) excuses(ctx context.Context, st *set, c *card, now time.Time, most int) (map[string][]string, error) {
	out := map[string][]string{}
	for _, x := range st.exemptionsOf(c, now) {
		done, err := s.each(ctx, st.conf, c.namespace, x.match, most, func(es []*entity) {
			for _, e := range es {
				out[e.ref()] = append(out[e.ref()], x.checks...)
			}
		})
		if err != nil {
			return nil, err
		}
		if !done && most == 0 {
			return nil, errors.New("the catalog has not listed every entity yet")
		}
	}
	return out, nil
}

// aims are the ids of the goals of c with a match of their own that count
// each entity, by ref.
func (s *server) aims(ctx context.Context, st *set, c *card) (map[string][]string, error) {
	out := map[string][]string{}
	for _, g := range c.goals {
		if g.all() {
			continue
		}
		m := g.match
		if len(m.Kinds) == 0 { // not the whole catalog, for a scorecard of some kinds
			m.Kinds = c.match.Kinds
		}
		done, err := s.each(ctx, st.conf, c.namespace, m, 0, func(es []*entity) {
			for _, e := range es {
				out[e.ref()] = append(out[e.ref()], g.id)
			}
		})
		if err != nil {
			return nil, err
		}
		if !done {
			return nil, errors.New("the catalog has not listed every entity yet")
		}
	}
	return out, nil
}
