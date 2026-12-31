package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/catalog"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/core"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/events"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/facts"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/findings"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/health"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/running"
)

// The engine keeps what runs where, what was found in it and how it stands
// up to date. Every replica hears of changes, so that any can take over; one
// works.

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
	// askEvery how often sources are asked again about a subject. Both get
	// up to a quarter more, so that not all come at once.
	lookEvery = 6 * time.Hour
	askEvery  = 19 * time.Hour
	// sourcesEvery is how often it is checked which plugins there are to ask.
	sourcesEvery = time.Minute

	entitiesAtOnce = 8
	entitiesAStep  = 200
	askedAtOnce    = 4
	subjectsAStep  = 80
	workedAtOnce   = 4
	// workFor is about how long one step works out standings.
	workFor = time.Second

	// unusedFor is how long a subject nothing needs is kept, and goneFor what
	// is gone, for the replicas to see.
	unusedFor = 30 * 24 * time.Hour
	goneFor   = 24 * time.Hour

	condResults = "ResultsCurrent"
	condSources = "SourcesAnswer"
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
		Name: "findings", Types: []string{running.DeploymentChanged, running.ImagePushed, findings.Changed},
		List:    func(context.Context) error { s.pending.Miss(); return nil },
		OnEvent: s.heard,
	})
	wg.Go(func() { inf.Run(ctx) })
}

// heard takes an event about what runs, or what was found in it. A source
// tells of an entity's problems by its ref.
func (s *server) heard(ev events.Received) {
	if ev.Type == findings.Changed && ev.Subject != "" && !strings.Contains(ev.Subject, "@") {
		s.pending.Image(strings.ToLower(ev.Subject))
		return
	}
	s.pending.Heard(ev, findings.Changed)
}

// engine is the work of the one replica that does it.
type engine struct {
	s        *server
	what     running.Map
	looked   map[string]time.Time // when this replica last did
	missedAt time.Time            // everything looked at before is looked at again
	purged   time.Time
	more     bool // whether something due had to wait for the next step

	tools, sources []core.Provider // that tell deployments, and problems
	asked          time.Time       // when they were read
	failing        map[string]string

	// What has to be worked out again: places first, then families.
	places, families map[string]bool
	basis            basis

	accepted map[string]*acceptance // nil before they were read
	seen     acceptedFrom
	groups   *catalog.Outline
}

// basis is what all standings go by. With another one all are worked out
// again.
type basis struct {
	today  day
	lists  *lists
	config *config
	tiers  string
}

func (s *server) newEngine() *engine {
	return &engine{s: s, looked: map[string]time.Time{}, places: map[string]bool{}, families: map[string]bool{}, failing: map[string]string{}}
}

func (s *server) lead(ctx context.Context) {
	// What the last one heard and did not get to is not known here.
	s.pending.Miss()
	e := s.newEngine()
	for ctx.Err() == nil {
		began, ok := time.Now(), true
		if s.configured.Load() && s.listsTried.Load() {
			ok = e.step(ctx)
		}
		select {
		case <-ctx.Done():
		case <-time.After(rest(time.Since(began), ok && e.more)):
		}
	}
	s.metrics.forget()
	s.health.Remove(condResults)
	s.health.Remove(condSources)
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
	for ref := range h.Entities { // its folders or environment can be others
		e.places[ref] = true
		if t := e.what.Targets[ref]; t != nil {
			e.families[cmp.Or(t.Parent, ref)] = true
			for _, f := range t.Folders {
				e.families[f.Repository] = true
			}
		}
	}
	have, err := s.snapshot(ctx)
	if err != nil {
		return again(err)
	}
	errs := []error{e.accept(ctx, now), e.entities(ctx, have, h.Runs, now)}
	if have, err = s.snapshot(ctx); err != nil {
		return again(err)
	}
	errs = append(errs, e.ask(ctx, have, h.Images, now))
	if have, err = s.snapshot(ctx); err != nil {
		return again(err)
	}
	errs = append(errs, e.stand(ctx, have, now))
	if now.Sub(e.purged) >= goneFor {
		if err := s.purge(ctx, now.Add(-goneFor)); err != nil {
			errs = append(errs, err)
		} else {
			e.purged = now
		}
	}
	if err := errors.Join(errs...); err != nil {
		return again(err)
	}
	if !e.what.Complete {
		return errors.New("the catalog has not listed everything yet")
	}
	return nil
}

// whoToAsk reads which plugins tell what runs and what was found in it, and
// whether another one tells deployments since the last time.
func (e *engine) whoToAsk(ctx context.Context) (added bool, err error) {
	tools, err := e.s.finder().Providers(ctx, running.Deployments)
	if err != nil {
		return false, fmt.Errorf("can't tell which plugins know deployments: %w", err)
	}
	sources, err := e.s.finder().Providers(ctx, findings.Capability)
	if err != nil {
		return false, fmt.Errorf("can't tell which plugins know security problems: %w", err)
	}
	added = !e.asked.IsZero() && slices.ContainsFunc(tools, func(p core.Provider) bool {
		return !slices.ContainsFunc(e.tools, func(o core.Provider) bool { return o.Name == p.Name })
	})
	e.tools, e.sources = tools, sources
	return added, nil
}

// entities looks at what runs of those that are due, the ones events told of
// first.
func (e *engine) entities(ctx context.Context, have records, urgent map[string]bool, now time.Time) error {
	s := e.s
	type job struct {
		t     *running.Target
		was   *kept
		first bool
	}
	var jobs []job
	c := &change{}
	for ref, t := range e.what.Targets {
		if e.what.LeftOut(t) {
			continue
		}
		was := have.entities[ref]
		if urgent[ref] || was == nil || !was.next.After(now) || e.looked[ref].Before(e.missedAt) {
			jobs = append(jobs, job{t, was, urgent[ref] || was == nil})
		} else if !slices.Equal(was.owners, t.Owners) || !slices.Equal(was.folders, t.Folders) {
			n := *was
			n.owners, n.folders = t.Owners, t.Folders
			c.entities = append(c.entities, &n)
		}
	}
	// Nothing goes until the catalog has listed everything.
	for ref, k := range have.entities {
		var there, out bool
		if strings.HasPrefix(ref, "repository:") {
			r := e.what.Repositories[ref]
			there, out = r != nil, r != nil && (r.Archived || r.Image != "")
		} else if t := e.what.Targets[ref]; t != nil {
			there, out = true, e.what.LeftOut(t)
		}
		if out || !there && e.what.Complete {
			gone := *k
			gone.gone, gone.next = true, now
			c.entities = append(c.entities, &gone)
			if k.parent != "" {
				e.families[k.parent] = true
			}
		}
	}
	slices.SortFunc(jobs, func(a, b job) int {
		return cmp.Or(cmp.Compare(bit(b.first), bit(a.first)), e.looked[a.t.Ref].Compare(e.looked[b.t.Ref]), strings.Compare(a.t.Ref, b.t.Ref))
	})
	s.metrics.waiting.WithLabelValues("entities").Set(float64(max(0, len(jobs)-entitiesAStep)))
	if len(jobs) > entitiesAStep {
		e.more = true
		for _, j := range jobs[entitiesAStep:] {
			if urgent[j.t.Ref] {
				s.pending.Run(j.t.Ref)
			}
		}
		jobs = jobs[:entitiesAStep]
	}
	done := make([]*kept, len(jobs))
	running.Each(len(jobs), entitiesAtOnce, func(i int) {
		j := jobs[i]
		k := &kept{entity: j.t.Ref, uses: []running.Use{}}
		if j.was != nil {
			*k = *j.was
		}
		found, err := s.finder().Look(ctx, e.tools, j.t, e.what.Images(j.t), k.uses)
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			// What was known stays, for as long as maxAgeDays.
			k.message, k.tries, k.next = err.Error(), k.tries+1, now.Add(running.Backoff(k.tries))
			s.metrics.looks.WithLabelValues("error").Inc()
		} else {
			k.uses, k.how, k.message, k.tries = found.Uses, found.How, found.Message, 0
			k.looked, k.next = now, now.Add(running.Spread(lookEvery))
			s.metrics.looks.WithLabelValues(cmp.Or(k.how, "none")).Inc()
		}
		k.parent, k.environment, k.owners, k.folders = j.t.Parent, j.t.Environment, j.t.Owners, j.t.Folders
		done[i] = k
	})
	if ctx.Err() != nil {
		return ctx.Err()
	}
	c.entities = append(c.entities, done...)
	if err := s.save(ctx, c); err != nil {
		return err
	}
	for i, j := range jobs {
		e.looked[j.t.Ref] = now
		k := done[i]
		if j.was == nil || j.was.how != k.how || j.was.environment != k.environment || j.was.parent != k.parent || !slices.Equal(j.was.uses, k.uses) || (j.was.tries == 0) != (k.tries == 0) {
			e.families[cmp.Or(k.parent, k.entity)] = true
			if j.was != nil && j.was.parent != "" {
				e.families[j.was.parent] = true
			}
			for _, u := range k.uses {
				e.places[u.Name()] = true
			}
		}
	}
	return nil
}

// due says whether the sources are to be asked about k now.
func (e *engine) due(k *subject, now time.Time) bool {
	return k == nil || !k.next.After(now) || slices.ContainsFunc(e.sources, func(p core.Provider) bool { return !strings.Contains(k.asked, ","+p.Name+",") })
}

// needed are the subjects that matter, and for an image its name with the
// tag it runs by.
func (e *engine) needed(have records) map[string]string {
	out := map[string]string{}
	for _, k := range have.entities {
		for _, u := range k.uses {
			if p := u.Pinned(); p != "" {
				tagged, _, _ := strings.Cut(u.Image, "@")
				out[p] = tagged + "@" + u.Digest
			}
		}
	}
	for ref, t := range e.what.Targets {
		if !e.what.LeftOut(t) {
			out[ref] = ref
		}
	}
	for ref, r := range e.what.Repositories {
		if r.Image == "" && !r.Archived {
			out[ref] = ref
		}
	}
	return out
}

// ask asks the sources about the subjects that are due.
func (e *engine) ask(ctx context.Context, have records, told map[string]bool, now time.Time) error {
	s := e.s
	needed := e.needed(have)
	c := &change{about: map[string]about{}}
	var due []string
	var highest int64
	for name, k := range have.subjects {
		highest = max(highest, k.num)
		if _, ok := needed[name]; !ok && now.Sub(k.used) >= unusedFor {
			gone := *k
			gone.gone, gone.next = true, now
			c.subjects = append(c.subjects, &gone)
		}
	}
	for name := range needed {
		k := have.subjects[name]
		if told[name] || e.due(k, now) {
			due = append(due, name)
		} else if now.Sub(k.used) >= 24*time.Hour {
			n := *k
			n.used = now
			c.subjects = append(c.subjects, &n)
		}
	}
	// New ones and those events told of first, then those that waited longest.
	next := func(name string) time.Time {
		if k := have.subjects[name]; k != nil && !told[name] {
			return k.next
		}
		return time.Time{}
	}
	slices.SortFunc(due, func(a, b string) int { return cmp.Or(next(a).Compare(next(b)), strings.Compare(a, b)) })
	s.metrics.waiting.WithLabelValues("subjects").Set(float64(max(0, len(due)-subjectsAStep)))
	if len(due) > subjectsAStep {
		e.more = true
		for _, name := range due[subjectsAStep:] {
			if told[name] {
				s.pending.Image(name)
			}
		}
		due = due[:subjectsAStep]
	}
	if len(due) == 0 {
		return s.save(ctx, c)
	}
	// A request is about images or about entities, never both.
	var images, entities []string
	for _, name := range due {
		if strings.Contains(name, "@") {
			images = append(images, name)
		} else {
			entities = append(entities, name)
		}
	}
	parts := slices.Concat(slices.Collect(slices.Chunk(images, findings.MaxSubjects)), slices.Collect(slices.Chunk(entities, findings.MaxSubjects)))
	type answered struct {
		k     *subject
		blobs []blob
	}
	done, errs := make([][]answered, len(parts)), make([]error, len(parts))
	var mu sync.Mutex // c.about and e.failing
	running.Each(len(parts), askedAtOnce, func(i int) {
		names := parts[i]
		isImages := strings.Contains(names[0], "@")
		got := s.ask(ctx, e.sources, isImages, names)
		related := map[string]*relation{}
		if isImages {
			related, errs[i] = e.related(ctx, have, names, needed, got) // without, the rest counts anyway
		}
		if ctx.Err() != nil {
			return
		}
		abouts := map[string]about{}
		for _, name := range names {
			k, blobs, err := e.keep(have.subjects[name], name, got[name], abouts, now)
			if err != nil {
				errs[i] = errors.Join(errs[i], err)
				continue
			}
			if r := related[name]; r != nil {
				k.related = r
			}
			done[i] = append(done[i], answered{k, blobs})
		}
		mu.Lock()
		defer mu.Unlock()
		for id, a := range abouts {
			if was, ok := c.about[id]; !ok || was.description == "" {
				c.about[id] = a
			}
		}
		for _, of := range got {
			for source, a := range of {
				if a.unasked {
					e.failing[source] = a.message
				} else {
					delete(e.failing, source)
				}
			}
		}
	})
	if ctx.Err() != nil {
		return ctx.Err()
	}
	var changed []string
	for _, a := range slices.Concat(done...) {
		if a.k.num == 0 {
			highest++
			a.k.num = highest
		}
		c.subjects = append(c.subjects, a.k)
		for _, b := range a.blobs {
			b.num = a.k.num
			c.blobs = append(c.blobs, b)
		}
		if was := have.subjects[a.k.name]; len(a.blobs) > 0 || was == nil || !sameAnswers(was.answers, a.k.answers) {
			changed = append(changed, a.k.name)
		}
	}
	if err := s.save(ctx, c); err != nil {
		return err
	}
	for _, name := range changed {
		place, _, _ := strings.Cut(name, "@")
		e.places[place] = true
	}
	e.answering()
	return errors.Join(errs...)
}

func sameAnswers(a, b map[string]*known) bool {
	x, _ := json.Marshal(a)
	y, _ := json.Marshal(b)
	return string(x) == string(y)
}

// answering says in the health which sources don't answer.
func (e *engine) answering() {
	var msgs []string
	for _, p := range e.sources {
		if m := e.failing[p.Name]; m != "" {
			msgs = append(msgs, m)
		}
	}
	if len(msgs) > 0 {
		e.s.health.Set(condSources, false, "Failing", clip(strings.Join(msgs, " "), maxMessage))
		return
	}
	e.s.health.Set(condSources, true, "Answering", "")
}

// related looks at the other digests of the images that no source has a scan
// of, and puts what is known of those in got.
func (e *engine) related(ctx context.Context, have records, names []string, tagged map[string]string, got map[string]toldOf) (map[string]*relation, error) {
	out := map[string]*relation{}
	var bare, unknown []string
	for _, name := range names {
		if slices.ContainsFunc(slices.Collect(maps.Values(got[name])), func(a *sourceAnswer) bool { return a.item != nil }) {
			continue
		}
		bare = append(bare, name)
		if k := have.subjects[name]; k != nil && k.related != nil {
			out[name] = k.related
		} else {
			unknown = append(unknown, tagged[name])
		}
	}
	if len(unknown) > 0 {
		answers, err := e.s.relate(ctx, unknown)
		if err != nil {
			return out, fmt.Errorf("can't read which images belong together: %w", err)
		}
		for _, name := range bare {
			if r := answers[tagged[name]]; r != nil {
				out[name] = r
			}
		}
	}
	for _, name := range bare {
		r := out[name]
		if r == nil {
			continue
		}
		others := r.others(name)
		if len(others) == 0 {
			continue
		}
		theirs := e.s.ask(ctx, e.sources, true, others)
		for _, other := range others { // the first that a source has counts
			for source, a := range theirs[other] {
				if was := got[name][source]; a.item != nil && (was == nil || was.item == nil) && r.fits(name, other, a.item) {
					a.of = other
					got[name][source] = a
				}
			}
		}
	}
	return out, nil
}

// keep is what to keep of a subject after asking about it. What a source had
// stays while it is away, and goes when it says that there is nothing.
func (e *engine) keep(was *subject, name string, got toldOf, abouts map[string]about, now time.Time) (*subject, []blob, error) {
	k := &subject{name: name}
	if was != nil {
		*k = *was
	}
	k.used, k.answers = now, map[string]*known{}
	before := map[string]*known{}
	if was != nil {
		before = was.answers
	}
	var blobs []blob
	names, soon, none := ",", false, false
	for _, p := range e.sources {
		names += p.Name + ","
		a, had := got[p.Name], before[p.Name]
		if a == nil {
			continue // nothing to do with it
		}
		if a.item != nil {
			b, err := packFindings(a.item.Findings, abouts)
			if err != nil {
				return nil, nil, err
			}
			k.answers[p.Name] = &known{Scans: a.item.Scans, Of: a.of, Count: len(a.item.Findings), Truncated: a.item.Truncated, Hash: b.hash}
			if had == nil || had.Hash != b.hash {
				b.source = p.Name
				blobs = append(blobs, b)
			}
			continue
		}
		n := &known{Reason: a.reason, Message: a.message}
		switch a.reason {
		case findings.NotScanned, findings.NotFound:
			none = true
		default:
			if had != nil && len(had.Scans) > 0 {
				*n = *had
				n.Reason, n.Message = a.reason, a.message
			}
			soon = soon || a.reason == findings.Pending || a.reason == findings.Unavailable
		}
		k.answers[p.Name] = n
	}
	k.asked = names
	for source, had := range before {
		if n := k.answers[source]; had.Hash != "" && (n == nil || n.Hash == "") {
			blobs = append(blobs, blob{source: source})
		}
	}
	switch {
	case soon:
		k.next = now.Add(running.Backoff(k.tries))
		k.tries++
	case none && k.tries < 24 && strings.Contains(name, "@"): // a build's scan often follows the image
		k.next = now.Add(running.Spread(time.Hour))
		k.tries++
	default:
		k.next = now.Add(running.Spread(askEvery))
		if !none {
			k.tries = 0
		}
	}
	return k, blobs, nil
}

// stand works out again how what changed stands: the clocks of its places
// first, and then the families that have something of them.
func (e *engine) stand(ctx context.Context, have records, now time.Time) error {
	s := e.s
	tiers, _ := s.tiers.Load(ctx)
	if tiers == nil {
		return errors.New("the catalog has not listed the Environments yet")
	}
	print, _ := json.Marshal(tiers)
	b := basis{dayOf(now), s.lists.Load(), s.config(), string(print)}
	if len(e.places)+len(e.families) == 0 && b == e.basis {
		return nil
	}
	w := newWorld(have, &e.what, tiers, e.accepted, b.config, b.lists, now)
	if b != e.basis {
		for place := range w.places {
			e.places[place] = true
		}
		for _, families := range w.usedBy {
			maps.Copy(e.families, families)
		}
		// Also places nobody has anything from any more, so that their clocks
		// end.
		err := s.db.Each(ctx, `SELECT place FROM clocks`, nil, func(scan func(...any) error) error {
			var place string
			err := scan(&place)
			e.places[place] = true
			return err
		})
		if err != nil {
			return err
		}
		e.basis = b
	}
	until := time.Now().Add(workFor)
	for part := range slices.Chunk(slices.Sorted(maps.Keys(e.places)), 2*workedAtOnce) {
		if err := e.tickAll(ctx, w, part); err != nil {
			return err
		}
		for _, place := range part {
			delete(e.places, place)
			maps.Copy(e.families, w.usedBy[place])
		}
		if time.Now().After(until) {
			break
		}
	}
	for part := range slices.Chunk(slices.Sorted(maps.Keys(e.families)), 2*workedAtOnce) {
		if len(e.places) > 0 || time.Now().After(until) {
			break
		}
		if err := e.settleAll(ctx, w, part); err != nil {
			return err
		}
		for _, ref := range part {
			delete(e.families, ref)
		}
	}
	s.metrics.waiting.WithLabelValues("places").Set(float64(len(e.places)))
	s.metrics.waiting.WithLabelValues("standings").Set(float64(len(e.families)))
	if len(e.places)+len(e.families) > 0 {
		e.more = true
		return nil
	}
	have, err := s.snapshot(ctx)
	if err != nil {
		return err
	}
	s.metrics.results(have, dayOf(now))
	s.metrics.applied.WithLabelValues().Set(float64(len(e.accepted)))
	return nil
}

// tickAll brings the clocks of places up to date.
func (e *engine) tickAll(ctx context.Context, w *world, places []string) error {
	done, errs := make([][]byte, len(places)), make([]error, len(places))
	same := make([]bool, len(places))
	running.Each(len(places), workedAtOnce, func(i int) {
		cs, was, err := e.s.clocks(ctx, places[i])
		if err != nil {
			errs[i] = err
			return
		}
		var all [][]*problem
		for name := range w.places[places[i]] {
			ps, err := e.s.problems(ctx, w.subjects[name])
			if err != nil {
				errs[i] = err
				return
			}
			all = append(all, ps)
		}
		if len(cs) == 0 && len(all) == 0 {
			same[i] = true
			return
		}
		tick(cs, all, w.today, w.lists, w.config)
		if len(cs) == 0 {
			same[i] = was == nil
			return
		}
		done[i], errs[i] = pack(cs)
		same[i] = bytes.Equal(was, done[i])
	})
	if err := errors.Join(errs...); err != nil {
		return err
	}
	c := &change{clocks: map[string][]byte{}}
	for i, place := range places {
		if !same[i] {
			c.clocks[place] = done[i]
		}
	}
	return e.s.save(ctx, c)
}

// settleAll works out how families stand, and tells scorecards what changed.
func (e *engine) settleAll(ctx context.Context, w *world, families []string) error {
	done, errs := make([][]*kept, len(families)), make([]error, len(families))
	running.Each(len(families), workedAtOnce, func(i int) {
		// Its instances most often run the same images.
		problems, clocks := map[int64][]*problem{}, map[string]map[string]*clock{}
		own := *w
		own.problems = func(ctx context.Context, k *subject) (ps []*problem, err error) {
			ps, ok := problems[k.num]
			if !ok {
				if ps, err = e.s.problems(ctx, k); err == nil {
					problems[k.num] = ps
				}
			}
			return ps, err
		}
		own.clocks = func(ctx context.Context, place string) (cs map[string]*clock, err error) {
			cs, ok := clocks[place]
			if !ok {
				if cs, _, err = e.s.clocks(ctx, place); err == nil {
					clocks[place] = cs
				}
			}
			return cs, err
		}
		done[i], errs[i] = own.work(ctx, families[i])
	})
	if err := errors.Join(errs...); err != nil {
		return err
	}
	c := &change{}
	var told []string
	for _, k := range slices.Concat(done...) {
		c.entities = append(c.entities, k)
		was := w.entities[k.entity]
		if was != nil && was.standing != nil && was.standing.sum() == k.standing.sum() {
			continue
		}
		if !strings.HasPrefix(k.entity, "repository:") {
			told = append(told, k.entity)
		}
		late, _ := k.standing.late(w.today)
		counts, _ := json.Marshal(dayCounts{k.standing.counts, late, k.standing.Scanned})
		c.days = append(c.days, stood{k.entity, w.today, string(counts)})
	}
	if err := e.s.save(ctx, c); err != nil {
		return err
	}
	for part := range slices.Chunk(told, facts.MaxEntities) {
		e.s.events.Publish(facts.ChangedEvents(part)...)
	}
	return nil
}

// dayCounts are what is kept of a day.
type dayCounts struct {
	counts
	Late    int  `json:"late,omitempty"`
	Scanned bool `json:"scanned,omitempty"`
}
