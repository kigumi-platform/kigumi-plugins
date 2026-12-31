package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/catalog"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/core"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/events"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/facts"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/health"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/running"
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

// hear listens for what changes until ctx ends.
func (s *server) hear(ctx context.Context, w *catalog.Watcher, wg *sync.WaitGroup) {
	w.On(running.WatchKinds, func(c catalog.Change) {
		if c.Name == "" {
			s.pending.Miss()
			return
		}
		s.pending.Entity(c.Ref())
	})
	inf := events.NewInformer(s.catalog.Core, s.catalog.Token, events.InformerOptions{
		Name: "software", Types: []string{deploymentChanged, imagePushed, software.Changed},
		List:    func(context.Context) error { s.pending.Miss(); return nil },
		OnEvent: s.heard,
	})
	wg.Go(func() { inf.Run(ctx) })
}

// heard takes an event about what runs, or what is in it.
func (s *server) heard(ev events.Received) { s.pending.Heard(ev, software.Changed) }

// engine is the work of the one replica that does it.
type engine struct {
	s        *server
	what     running.Map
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
	s.pending.Miss()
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
	h := s.pending.Take()
	again := func(err error) error { // what was taken isn't lost
		s.pending.Add(h)
		return err
	}
	if now.Sub(e.asked) >= sourcesEvery {
		added, err := e.whoToAsk(ctx)
		if err != nil {
			return again(err)
		}
		if e.asked = now; added {
			h.Missed = true // it can have what nobody had
		}
	}
	if h.Runs == nil {
		h.Runs = map[string]bool{}
	}
	if h.Missed && now.Sub(e.missedAt) < missedGap && !e.missedAt.IsZero() {
		s.pending.Miss() // later
		h.Missed = false
	}
	if h.Missed || !e.what.Complete || now.Sub(e.what.Listed) >= listEvery {
		if err := e.what.List(ctx, s.catalog, now); err != nil {
			return again(err)
		}
		for ref := range e.looked {
			if e.what.Targets[ref] == nil {
				delete(e.looked, ref)
			}
		}
	}
	if h.Missed {
		e.missedAt = now
	}
	if err := e.what.Reread(ctx, s.catalog, h.Entities, h.Runs); err != nil {
		return again(err)
	}
	have, err := s.snapshot(ctx)
	if err != nil {
		return again(err)
	}
	errs := []error{e.entities(ctx, have, h.Runs, now)}
	if have, err = s.snapshot(ctx); err != nil {
		return again(err)
	}
	errs = append(errs, e.images(ctx, have, h.Images, now))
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
	if !e.what.Complete {
		return errors.New("the catalog has not listed everything yet")
	}
	return nil
}

// whoToAsk reads which plugins tell what runs and what it contains, and
// whether there is a new one since the last time.
func (e *engine) whoToAsk(ctx context.Context) (added bool, err error) {
	tools, err := e.s.finder().Providers(ctx, deploymentCapability)
	if err != nil {
		return false, fmt.Errorf("can't tell which plugins know deployments: %w", err)
	}
	sources, err := e.s.finder().Providers(ctx, software.Capability)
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

// entities looks at those that are due, the ones events told of first.
func (e *engine) entities(ctx context.Context, have records, runs map[string]bool, now time.Time) error {
	s := e.s
	type job struct {
		t      *running.Target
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
	for ref, t := range e.what.Targets {
		if e.what.LeftOut(t) {
			continue
		}
		was := have.entities[ref]
		if runs[ref] || was == nil || !was.next.After(now) || e.looked[ref].Before(e.missedAt) || was.reported != nil && was.reported.Known && was.reported.Tries == 0 && was.reported.Fingerprint != print {
			jobs = append(jobs, job{t, was, runs[ref] || was == nil})
		}
	}
	// Nothing goes until the catalog has listed everything.
	for ref, k := range have.entities {
		if t := e.what.Targets[ref]; e.what.Complete && t == nil || t != nil && e.what.LeftOut(t) {
			gone := *k
			gone.gone, gone.next = true, now
			c.entities = append(c.entities, &gone)
		}
	}
	slices.SortFunc(jobs, func(a, b job) int {
		return cmp.Or(cmp.Compare(bit(b.urgent), bit(a.urgent)), e.looked[a.t.Ref].Compare(e.looked[b.t.Ref]), strings.Compare(a.t.Ref, b.t.Ref))
	})
	s.metrics.waiting.WithLabelValues("entities").Set(float64(max(0, len(jobs)-entitiesAStep)))
	if len(jobs) > entitiesAStep {
		e.more = true
		for _, j := range jobs[entitiesAStep:] {
			if runs[j.t.Ref] {
				s.pending.Run(j.t.Ref)
			}
		}
		jobs = jobs[:entitiesAStep]
	}
	if len(jobs) == 0 {
		return s.save(ctx, c)
	}
	done := make([]*kept, len(jobs))
	parts := slices.Collect(slices.Chunk(jobs, software.MaxSubjects))
	running.Each(len(parts), readsAtOnce, func(n int) {
		var refs []string
		for _, j := range parts[n] {
			refs = append(refs, j.t.Ref)
		}
		got, failed := s.contentsOf(ctx, e.sources, aboutEntities, refs)
		for i, j := range parts[n] {
			var was *reported
			if j.was != nil {
				was = j.was.reported
			}
			f, ok := failed[j.t.Ref]
			done[n*software.MaxSubjects+i] = &kept{reported: report(m, print, was, got[j.t.Ref], f, ok, now.AddDate(0, 0, -*s.config().MaxAgeDays))}
		}
	})
	running.Each(len(jobs), entitiesAtOnce, func(i int) {
		j := jobs[i]
		rep := done[i].reported
		k := &kept{entity: j.t.Ref, uses: []use{}}
		var before []use
		if j.was != nil {
			before = j.was.uses
		}
		found, err := s.finder().Look(ctx, e.tools, j.t, e.what.Images(j.t), before)
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			// What was known stays, for as long as maxAgeDays.
			if j.was != nil {
				*k = *j.was
			}
			k.message, k.tries, k.next = err.Error(), k.tries+1, now.Add(running.Backoff(k.tries))
			s.metrics.looks.WithLabelValues("error").Inc()
		} else {
			k.uses, k.how, k.message = found.Uses, found.How, found.Message
			k.looked, k.next = now, now.Add(running.Spread(lookEvery))
			s.metrics.looks.WithLabelValues(cmp.Or(k.how, "none")).Inc()
		}
		k.parent, k.environment = j.t.Parent, j.t.Environment
		if k.reported = rep; rep != nil && rep.Tries > 0 {
			if again := now.Add(running.Backoff(rep.Tries - 1)); again.Before(k.next) {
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
		e.looked[j.t.Ref] = now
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
			if i := u.Pinned(); i != "" {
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
		for _, i := range due[imagesAStep:] {
			if told[i] {
				s.pending.Image(i)
			}
		}
		due = due[:imagesAStep]
	}
	if len(due) == 0 {
		return s.save(ctx, c)
	}
	parts := slices.Collect(slices.Chunk(due, software.MaxSubjects))
	done := make([][]*keptImage, len(parts))
	running.Each(len(parts), readsAtOnce, func(i int) {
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
		k.reason, k.message, k.tries, k.fingerprint, k.next = "", "", 0, fingerprint, now.Add(running.Spread(rereadEvery))
		if c.SentBy != "" && (f.Reason == software.Pending || f.Reason == software.Unavailable) {
			k.next = now.Add(running.Backoff(0)) // its registry can have one that counts more
		}
		e.s.metrics.reads.WithLabelValues("ok").Inc()
		return k
	}
	// An image by its digest never changes, so what was known still is.
	k.reason, k.message = string(f.Reason), f.Message
	switch f.Reason {
	case software.Pending, software.Unavailable:
		k.next = now.Add(running.Backoff(k.tries))
	default:
		// A build's SBOM often follows the image.
		if now.Sub(k.first) < 24*time.Hour {
			k.next = now.Add(running.Spread(time.Hour))
		} else {
			k.next = now.Add(running.Spread(24 * time.Hour))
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
