package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"math/rand/v2"
	"slices"
	"strings"
	"sync"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/catalog"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/core"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/events"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/facts"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/health"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/software"
)

// The engine keeps what runs where, and what it contains, up to date. Every
// replica hears of changes, so that any can take over; one works.

const (
	workEvery = 2 * time.Second
	// restLeast is the least pause between two steps while more is due.
	restLeast = 100 * time.Millisecond
	// listEvery is how often the catalog is listed again, which heals
	// whatever no event told of.
	listEvery = time.Hour
	// missedGap is the least time between two looks at everything because
	// events may have been missed.
	missedGap = 10 * time.Minute
	// lookEvery is how often an entity is looked at without an event, and
	// rereadEvery an image whose software is known: a better SBOM can be
	// added. Both get up to a quarter more, so that not all come at once.
	lookEvery   = 6 * time.Hour
	rereadEvery = 7 * 24 * time.Hour
	// sourcesEvery is how often it is checked which plugins there are to ask.
	sourcesEvery = time.Minute

	entitiesAtOnce = 8
	entitiesAStep  = 200
	readsAtOnce    = 3
	imagesAStep    = 60

	// unusedFor is how long an image nobody runs is kept, and goneFor what
	// is gone, for the replicas to see.
	unusedFor = 30 * 24 * time.Hour
	goneFor   = 24 * time.Hour

	condResults = "ResultsCurrent"
)

// pending is what events told of and no step has looked at yet.
type pending struct {
	mu       sync.Mutex
	entities map[string]bool // to read from the catalog again, and look at
	runs     map[string]bool // to look at
	images   map[string]bool
	missed   bool // anything may have changed
}

func (p *pending) add(to *map[string]bool, refs ...string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if *to == nil {
		*to = map[string]bool{}
	}
	for _, r := range refs {
		(*to)[r] = true
	}
	if len(*to) > 5000 {
		*to, p.missed = nil, true
	}
}

func (p *pending) miss() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.missed = true
}

func (p *pending) take() (entities, runs, images map[string]bool, missed bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	entities, runs, images, missed = p.entities, p.runs, p.images, p.missed
	p.entities, p.runs, p.images, p.missed = nil, nil, nil, false
	return
}

// hear listens for what changes until ctx ends.
func (s *server) hear(ctx context.Context, w *catalog.Watcher, wg *sync.WaitGroup) {
	w.On(append([]string{"repository"}, runKinds...), func(c catalog.Change) {
		if c.Name == "" {
			s.pending.miss()
			return
		}
		s.pending.add(&s.pending.entities, strings.ToLower(c.Ref()))
	})
	inf := events.NewInformer(s.catalog.Core, s.catalog.Token, events.InformerOptions{
		Name: "software", Types: []string{deploymentChanged, imagePushed, software.Changed},
		List:    func(context.Context) error { s.pending.miss(); return nil },
		OnEvent: s.heard,
	})
	wg.Go(func() { inf.Run(ctx) })
}

// heard takes an event about what runs, or what is in it.
func (s *server) heard(ev events.Received) {
	switch {
	case ev.Type == imagePushed:
		s.pushed(ev)
	case ev.Subject == "":
		s.pending.miss()
	case ev.Type == software.Changed && strings.Contains(ev.Subject, "@"):
		s.pending.add(&s.pending.images, ev.Subject)
	default: // an entity's deployments, or its own software
		s.pending.add(&s.pending.runs, strings.ToLower(ev.Subject))
	}
}

// pushed takes an image pushed to Repositories: it can be the newest, or the
// one a version stands for.
func (s *server) pushed(ev events.Received) {
	var push struct {
		Repositories []string `json:"repositories"`
	}
	if json.Unmarshal(ev.Data, &push) != nil {
		return
	}
	for _, r := range push.Repositories {
		s.pending.add(&s.pending.entities, strings.ToLower(r))
	}
}

// engine is the work of the one replica that does it.
type engine struct {
	s        *server
	targets  map[string]*target
	repos    map[string]*repository
	complete bool
	listed   time.Time
	looked   map[string]time.Time // when this replica last did
	missedAt time.Time            // everything looked at before is looked at again
	purged   time.Time
	told     *view
	more     bool // whether something due had to wait for the next step

	tools, sources []core.Provider // that tell deployments, and software
	asked          time.Time       // when they were read
}

func (s *server) lead(ctx context.Context) {
	// What the last one heard and did not get to is not known here.
	s.pending.miss()
	e := &engine{s: s, looked: map[string]time.Time{}}
	for ctx.Err() == nil {
		began, ok := time.Now(), true
		if s.configured.Load() {
			ok = e.step(ctx)
		}
		select {
		case <-ctx.Done():
		case <-time.After(rest(time.Since(began), ok && e.more)):
		}
	}
	s.metrics.standing.Reset()
	s.metrics.images.Reset()
	s.metrics.waiting.Reset()
	s.health.Remove(condResults)
}

// rest is how long to wait after a step that took this long. While more is
// due it is as long as the step, so that a big company is done soon, and at
// least half the time is left for everything else.
func rest(took time.Duration, more bool) time.Duration {
	if more {
		return min(max(took, restLeast), workEvery)
	}
	return max(workEvery-took, restLeast)
}

// step answers whether it did what it could.
func (e *engine) step(ctx context.Context) bool {
	err := e.work(ctx)
	switch {
	case ctx.Err() != nil:
	case err != nil:
		if c, ok := e.s.health.Get(condResults); !ok || c.Status == health.True { // once, not every step
			slog.WarnContext(ctx, "can't bring the results up to date; trying again", "err", err)
		}
		e.s.health.Set(condResults, false, "Late", "The latest changes aren't in the results yet: "+clip(err.Error(), maxMessage))
	default:
		e.s.health.Set(condResults, true, "Current", "")
	}
	return err == nil
}

func (e *engine) work(ctx context.Context) error {
	s := e.s
	now := s.now()
	e.more = false
	changed, runs, images, missed := s.pending.take()
	again := func(err error) error { // what was taken isn't lost
		s.pending.add(&s.pending.entities, slices.Collect(maps.Keys(changed))...)
		s.pending.add(&s.pending.runs, slices.Collect(maps.Keys(runs))...)
		s.pending.add(&s.pending.images, slices.Collect(maps.Keys(images))...)
		if missed {
			s.pending.miss()
		}
		return err
	}
	if now.Sub(e.asked) >= sourcesEvery {
		added, err := e.whoToAsk(ctx)
		if err != nil {
			return again(err)
		}
		if e.asked = now; added {
			missed = true // it can have what nobody had
		}
	}
	if runs == nil {
		runs = map[string]bool{}
	}
	if missed && now.Sub(e.missedAt) < missedGap && !e.missedAt.IsZero() {
		s.pending.miss() // later
		missed = false
	}
	if missed || !e.complete || now.Sub(e.listed) >= listEvery {
		targets, repos, complete, err := s.readAll(ctx)
		if err != nil {
			return again(fmt.Errorf("the catalog can't be listed: %w", err))
		}
		e.targets, e.repos, e.complete, e.listed = targets, repos, complete, now
		for ref := range e.looked {
			if targets[ref] == nil {
				delete(e.looked, ref)
			}
		}
	}
	if missed {
		e.missedAt = now
	}
	if err := e.reread(ctx, changed, runs); err != nil {
		return again(err)
	}
	have, err := s.snapshot(ctx)
	if err != nil {
		return again(err)
	}
	errs := []error{e.entities(ctx, have, runs, now)}
	if have, err = s.snapshot(ctx); err != nil {
		return again(err)
	}
	errs = append(errs, e.images(ctx, have, images, now))
	if now.Sub(e.purged) >= goneFor {
		if err := s.purge(ctx, now.Add(-goneFor)); err != nil {
			errs = append(errs, err)
		} else {
			e.purged = now
		}
	}
	errs = append(errs, e.tell(ctx))
	if err := errors.Join(errs...); err != nil {
		return again(err)
	}
	if !e.complete {
		return errors.New("the catalog has not listed everything yet")
	}
	return nil
}

// whoToAsk reads which plugins tell what runs and what it contains, and
// whether there is a new one since the last time.
func (e *engine) whoToAsk(ctx context.Context) (added bool, err error) {
	tools, err := e.s.providers(ctx, deploymentCapability)
	if err != nil {
		return false, fmt.Errorf("can't tell which plugins know deployments: %w", err)
	}
	sources, err := e.s.providers(ctx, software.Capability)
	if err != nil {
		return false, fmt.Errorf("can't tell which plugins know what runs or images contain: %w", err)
	}
	isNew := func(before, now []core.Provider) bool {
		return slices.ContainsFunc(now, func(p core.Provider) bool {
			return !slices.ContainsFunc(before, func(o core.Provider) bool { return o.Name == p.Name })
		})
	}
	added = !e.asked.IsZero() && (isNew(e.tools, tools) || isNew(e.sources, sources))
	e.tools, e.sources = tools, sources
	return added, nil
}

// reread reads the entities the catalog says changed, and adds those to
// look at to runs.
func (e *engine) reread(ctx context.Context, changed, runs map[string]bool) error {
	for ref := range changed {
		b, err := e.s.catalog.ReadAsPlugin(ctx, ref)
		var t *target
		var r *repository
		switch {
		case errors.Is(err, catalog.ErrNotFound):
		case err != nil:
			return fmt.Errorf("the catalog can't be read: %w", err)
		default:
			if t, r, err = readTarget(b); err != nil {
				continue
			}
		}
		delete(e.targets, ref)
		delete(e.repos, ref)
		if t != nil {
			e.targets[ref] = t
			runs[ref] = true
		}
		if r != nil {
			e.repos[ref] = r
		}
		if strings.HasPrefix(ref, "repository:") {
			for _, t := range e.targets {
				if slices.Contains(e.repositories(t), ref) {
					runs[t.ref] = true
				}
			}
		}
	}
	return nil
}

// repositories are the refs of t's Repositories: its own and, for an
// instance, those of what it is one of.
func (e *engine) repositories(t *target) []string {
	if p := e.targets[t.parent]; p != nil {
		return append(slices.Clone(t.repositories), p.repositories...)
	}
	return t.repositories
}

func (e *engine) ociOf(t *target) []*repository {
	var out []*repository
	for _, ref := range e.repositories(t) {
		if r := e.repos[ref]; r != nil && !r.archived && !slices.Contains(out, r) {
			out = append(out, r)
		}
	}
	return out
}

// leftOut says that t is archived, or an instance of what is.
func (e *engine) leftOut(t *target) bool {
	p := e.targets[t.parent]
	return t.archived || p != nil && p.archived
}

// entities looks at those that are due, the ones events told of first.
func (e *engine) entities(ctx context.Context, have records, runs map[string]bool, now time.Time) error {
	s := e.s
	type job struct {
		t      *target
		was    *kept
		urgent bool
	}
	m, _, err := s.matcher(ctx)
	if err != nil {
		return err
	}
	print := m.fingerprint()
	var jobs []job
	var c change
	for ref, t := range e.targets {
		if e.leftOut(t) {
			continue
		}
		was := have.entities[ref]
		if runs[ref] || was == nil || !was.next.After(now) || e.looked[ref].Before(e.missedAt) || was.reported != nil && was.reported.Known && was.reported.Tries == 0 && was.reported.Fingerprint != print {
			jobs = append(jobs, job{t, was, runs[ref] || was == nil})
		}
	}
	// Nothing goes until the catalog has listed everything.
	for ref, k := range have.entities {
		if t := e.targets[ref]; e.complete && t == nil || t != nil && e.leftOut(t) {
			gone := *k
			gone.gone, gone.next = true, now
			c.entities = append(c.entities, &gone)
		}
	}
	slices.SortFunc(jobs, func(a, b job) int {
		return cmp.Or(cmp.Compare(bit(b.urgent), bit(a.urgent)), e.looked[a.t.ref].Compare(e.looked[b.t.ref]), strings.Compare(a.t.ref, b.t.ref))
	})
	s.metrics.waiting.WithLabelValues("entities").Set(float64(max(0, len(jobs)-entitiesAStep)))
	if len(jobs) > entitiesAStep {
		e.more = true
		var later []string
		for _, j := range jobs[entitiesAStep:] {
			if runs[j.t.ref] {
				later = append(later, j.t.ref)
			}
		}
		s.pending.add(&s.pending.runs, later...)
		jobs = jobs[:entitiesAStep]
	}
	if len(jobs) == 0 {
		return s.save(ctx, c)
	}
	done := make([]*kept, len(jobs))
	parts := slices.Collect(slices.Chunk(jobs, software.MaxSubjects))
	each(len(parts), readsAtOnce, func(n int) {
		var refs []string
		for _, j := range parts[n] {
			refs = append(refs, j.t.ref)
		}
		got, failed := s.contentsOf(ctx, e.sources, aboutEntities, refs)
		for i, j := range parts[n] {
			var was *reported
			if j.was != nil {
				was = j.was.reported
			}
			f, ok := failed[j.t.ref]
			done[n*software.MaxSubjects+i] = &kept{reported: report(m, print, was, got[j.t.ref], f, ok, now.AddDate(0, 0, -*s.config().MaxAgeDays))}
		}
	})
	each(len(jobs), entitiesAtOnce, func(i int) {
		j := jobs[i]
		rep := done[i].reported
		k, err := s.look(ctx, e.tools, j.t, e.ociOf(j.t), j.was)
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			// What was known stays, for as long as maxAgeDays.
			k = &kept{entity: j.t.ref, uses: []use{}}
			if j.was != nil {
				*k = *j.was
			}
			k.parent, k.environment = j.t.parent, j.t.environment
			k.message, k.tries, k.next = err.Error(), k.tries+1, now.Add(backoff(k.tries))
			s.metrics.looks.WithLabelValues("error").Inc()
		} else {
			k.looked, k.next = now, now.Add(spread(lookEvery))
			s.metrics.looks.WithLabelValues(cmp.Or(k.how, "none")).Inc()
		}
		if k.reported = rep; rep != nil && rep.Tries > 0 {
			if again := now.Add(backoff(rep.Tries - 1)); again.Before(k.next) {
				k.next = again
			}
		}
		done[i] = k
	})
	if ctx.Err() != nil {
		return ctx.Err()
	}
	c.entities = append(c.entities, done...)
	if err := s.save(ctx, c); err != nil {
		return err
	}
	for _, j := range jobs {
		e.looked[j.t.ref] = now
	}
	return nil
}

// report is what to keep of an entity's own software after asking for it: c,
// or that asking failed with f, or neither when no source has it. What was
// known stays until it was last seen before oldest: a database that is off
// has no metrics, and still has its version.
func report(m *matcher, fingerprint string, was *reported, c *software.Contents, f failure, failed bool, oldest time.Time) *reported {
	if c != nil {
		return &reported{Known: true, Hits: m.identify(c), Parts: len(c.Software), Method: c.Method, Tool: c.Tool, SentBy: c.SentBy, Observed: c.ObservedAt, Fingerprint: fingerprint,
			// Another source that failed can have more.
			Reason: string(f.Reason), Message: f.Message, Tries: tried(nil, f.Reason)}
	}
	if !failed {
		return nil
	}
	k := &reported{Unasked: f.unasked}
	if was != nil && was.Known && !was.Observed.Before(oldest) {
		*k = *was
	}
	k.Reason, k.Message, k.Tries = string(f.Reason), f.Message, tried(was, f.Reason)
	return k
}

// tried counts the failures in a row that trying again soon can help.
func tried(was *reported, r software.Reason) int {
	switch {
	case r != software.Pending && r != software.Unavailable:
		return 0
	case was == nil:
		return 1
	}
	return was.Tries + 1
}

// images reads the software of those that are due.
func (e *engine) images(ctx context.Context, have records, told map[string]bool, now time.Time) error {
	s := e.s
	m, _, err := s.matcher(ctx)
	if err != nil {
		return err
	}
	print := m.fingerprint()
	used := map[string]bool{}
	for _, k := range have.entities {
		for _, u := range k.uses {
			if i := u.pinned(); i != "" {
				used[i] = true
			}
		}
	}
	var c change
	var due []string
	for i := range used {
		k := have.images[i]
		if k == nil || told[i] || !k.next.After(now) || k.known && k.tries == 0 && k.fingerprint != print {
			due = append(due, i)
		} else if now.Sub(k.used) >= 24*time.Hour {
			n := *k
			n.used = now
			c.images = append(c.images, &n)
		}
	}
	for i, k := range have.images {
		if !used[i] && now.Sub(k.used) >= unusedFor {
			gone := *k
			gone.gone, gone.next = true, now
			c.images = append(c.images, &gone)
		}
	}
	// New ones first, then those that waited longest.
	next := func(i string) time.Time {
		if k := have.images[i]; k != nil {
			return k.next
		}
		return time.Time{}
	}
	slices.SortFunc(due, func(a, b string) int { return cmp.Or(next(a).Compare(next(b)), strings.Compare(a, b)) })
	s.metrics.waiting.WithLabelValues("images").Set(float64(max(0, len(due)-imagesAStep)))
	if len(due) > imagesAStep {
		e.more = true
		var later []string
		for _, i := range due[imagesAStep:] {
			if told[i] {
				later = append(later, i)
			}
		}
		s.pending.add(&s.pending.images, later...)
		due = due[:imagesAStep]
	}
	if len(due) == 0 {
		return s.save(ctx, c)
	}
	parts := slices.Collect(slices.Chunk(due, software.MaxSubjects))
	done := make([][]*keptImage, len(parts))
	each(len(parts), readsAtOnce, func(i int) {
		got, failed := s.contentsOf(ctx, e.sources, aboutImages, parts[i])
		for _, image := range parts[i] {
			done[i] = append(done[i], e.keep(m, print, image, have.images[image], got[image], failed[image], now))
		}
	})
	if ctx.Err() != nil {
		return ctx.Err()
	}
	c.images = append(c.images, slices.Concat(done...)...)
	return s.save(ctx, c)
}

// keep is what to keep of image after asking for its software.
func (e *engine) keep(m *matcher, fingerprint, image string, was *keptImage, c *software.Contents, f failure, now time.Time) *keptImage {
	k := &keptImage{image: image, hits: []hit{}, first: now}
	if was != nil {
		*k = *was
	}
	k.used = now
	if c != nil && c.SentBy != "" && f.Reason != "" && k.known && k.sentBy == "" {
		c = nil // what the registry had stays while it is away
	}
	if c != nil {
		k.known, k.hits, k.parts, k.method, k.tool, k.sentBy, k.observed = true, m.identify(c), len(c.Software), c.Method, c.Tool, c.SentBy, c.ObservedAt
		if k.hits == nil {
			k.hits = []hit{}
		}
		k.reason, k.message, k.tries, k.fingerprint, k.next = "", "", 0, fingerprint, now.Add(spread(rereadEvery))
		if c.SentBy != "" && (f.Reason == software.Pending || f.Reason == software.Unavailable) {
			k.next = now.Add(backoff(0)) // its registry can have one that counts more
		}
		e.s.metrics.reads.WithLabelValues("ok").Inc()
		return k
	}
	// An image by its digest never changes, so what was known still is.
	k.reason, k.message = string(f.Reason), f.Message
	switch f.Reason {
	case software.Pending, software.Unavailable:
		k.next = now.Add(backoff(k.tries))
	default:
		// A build's SBOM often follows the image.
		if now.Sub(k.first) < 24*time.Hour {
			k.next = now.Add(spread(time.Hour))
		} else {
			k.next = now.Add(spread(24 * time.Hour))
		}
	}
	k.tries++
	e.s.metrics.reads.WithLabelValues(k.reason).Inc()
	return k
}

// tell tells scorecards whose facts changed.
func (e *engine) tell(ctx context.Context) error {
	v, err := e.s.current(ctx)
	if err != nil {
		return err
	}
	if v == e.told {
		return nil
	}
	if err := e.s.save(ctx, change{states: e.s.moved(v)}); err != nil {
		return err
	}
	if e.told != nil {
		var refs []string
		for ref, st := range v.entities {
			if was := e.told.entities[ref]; was == nil || was.sum != st.sum {
				refs = append(refs, ref)
			}
		}
		for ref := range e.told.entities {
			if v.entities[ref] == nil {
				refs = append(refs, ref)
			}
		}
		slices.Sort(refs)
		if len(refs) > 0 {
			e.s.events.Publish(facts.ChangedEvents(refs)...)
		}
	}
	e.told = v
	e.s.metrics.results(v)
	return nil
}

// moved are the entities of v that don't stand as last noted.
func (s *server) moved(v *view) (out []stood) {
	s.recMu.Lock()
	defer s.recMu.Unlock()
	for ref, st := range v.entities {
		h := s.records.history[ref]
		if st.waiting || len(h) > 0 && h[len(h)-1].state == st.state {
			continue
		}
		out = append(out, stood{ref, v.key.today, st.state})
	}
	return out
}

// backoff is how long to wait after a failure that wasn't the first.
func backoff(tries int) time.Duration {
	return spread(min(30*time.Second<<min(tries, 10), time.Hour))
}

func spread(d time.Duration) time.Duration { return d + rand.N(d/4) }

// each runs f for 0..n-1, at most atOnce at a time, and waits.
func each(n, atOnce int, f func(int)) {
	var wg sync.WaitGroup
	slots := make(chan struct{}, atOnce)
	for i := range n {
		slots <- struct{}{}
		wg.Go(func() {
			defer func() { <-slots }()
			f(i)
		})
	}
	wg.Wait()
}
