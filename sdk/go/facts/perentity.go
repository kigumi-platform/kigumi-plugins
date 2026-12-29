package facts

import (
	"context"
	"errors"
	"log/slog"
	"maps"
	"slices"
	"sync"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/events"
)

const (
	defaultKeep   = 30 * time.Minute
	defaultAtOnce = 8
	maxKept       = 200_000
	// answerWithin leaves the scorecard.v1 provider, which waits 5 seconds,
	// time to get the answer.
	answerWithin = 4 * time.Second
	// defaultPause is how long a tool that hangs is left alone, and how long
	// Run waits before it reads again what could not be read.
	defaultPause = 30 * time.Second
	// maxTold is how many entities ChangedEvents names one by one.
	maxTold = 500
)

// Failed is an error of PerEntity.Read whose text people see: no secrets,
// addresses or errors as they came.
type Failed string

func (f Failed) Error() string { return string(f) }

// Away is a Failed that passes by itself, such as a tool that is down:
// Run reads the entity again.
type Away string

func (a Away) Error() string { return string(a) }

// errPaused is an entity not read because the tool hangs.
var errPaused = errors.New("not read: nothing answered in time just now")

// PerEntity answers queries for a plugin that looks entities up one at a
// time, such as by asking other plugins about each. It keeps what it read,
// so several scorecards don't read it again, until Keep is over or the
// plugin says that something changed:
//
//	per := &facts.PerEntity{Read: s.read}
//	src := &facts.Source{Facts: offered, Read: per.Answer}
//	...
//	publisher.Publish(facts.ChangedEvents(per.Changed(ref))...)
//	go per.Run(ctx, func(refs []string) { publisher.Publish(facts.ChangedEvents(refs)...) })
type PerEntity struct {
	// Read answers all the plugin's facts of one entity, and the refs of
	// the other entities it made them of. A fact that is not known is left
	// out. With an error the entity's facts can't be read now: people see
	// the text of a Failed or an Away, and any other error is only logged. A Value without
	// ObservedAt was observed when Read was called.
	Read func(ctx context.Context, ref string) (vs []Value, of []string, err error)
	// Keep is how long an answer is kept, 30 minutes when it is 0.
	Keep time.Duration
	// AtOnce is how many entities are read at once, 8 when it is 0.
	AtOnce int

	// Set in tests only.
	now           func() time.Time
	within, pause time.Duration

	mu      sync.Mutex
	kept    map[string]*keptFacts
	usedBy  map[string]map[string]bool // by ref, the kept entities made of it
	changes int                        // counts Changed and Reset, for reads under way
	later   map[string]bool            // what Run reads
	paused  time.Time                  // until when only Run reads
}

type keptFacts struct {
	facts []Value
	of    []string
	until time.Time
}

// Answer is a Source's Read. It answers in time, with failures for the
// entities it could not read by then; Run reads those later.
func (p *PerEntity) Answer(ctx context.Context, q Query) (*Answer, error) {
	ctx, cancel := context.WithTimeout(ctx, p.budget())
	defer cancel()
	got := p.all(ctx, q.Entities, false)
	ans := &Answer{}
	failed, first := 0, one{}
	for i, ref := range q.Entities {
		g := got[i]
		if g.err == nil {
			if len(g.facts) > 0 {
				ans.Items = append(ans.Items, EntityFacts{ref, slices.Clone(g.facts)})
			}
			continue
		}
		if failed++; failed == 1 {
			first = g
		}
		ans.Failures = append(ans.Failures, Failure{ref, g.said()})
	}
	if failed > 0 {
		slog.WarnContext(ctx, "cannot read the facts of some entities", "entities", failed, "first", ans.Failures[0].Entity, "err", first.err)
	}
	return ans, nil
}

type one struct {
	facts []Value
	err   error
}

// said is what people see of g's error, "" when it is not for them.
func (g one) said() string {
	var f Failed
	var a Away
	switch {
	case errors.As(g.err, &f):
		return string(f)
	case errors.As(g.err, &a):
		return string(a)
	}
	return ""
}

// again reports whether reading may work later without anything changing.
func (g one) again() bool {
	var f Failed
	return g.err != nil && !errors.As(g.err, &f)
}

// all reads refs, or takes what is kept of them. When not one that had to be
// read could be in ctx's time, the tool hangs: until pause is over, nothing
// but Run, which says probe, waits for it.
func (p *PerEntity) all(ctx context.Context, refs []string, probe bool) []one {
	got := make([]one, len(refs))
	p.mu.Lock()
	paused := !probe && p.clock().Before(p.paused)
	p.mu.Unlock()
	atOnce := p.AtOnce
	if atOnce <= 0 {
		atOnce = defaultAtOnce
	}
	sem := make(chan struct{}, atOnce)
	var wg sync.WaitGroup
	for i, ref := range refs {
		if vs, ok := p.get(ref); ok {
			got[i].facts = vs
			continue
		}
		if paused {
			got[i].err = errPaused
			continue
		}
		select {
		case sem <- struct{}{}:
		case <-ctx.Done():
			got[i].err = ctx.Err()
			continue
		}
		wg.Go(func() {
			defer func() { <-sem }()
			got[i].facts, got[i].err = p.read(ctx, ref)
		})
	}
	wg.Wait()
	p.mu.Lock()
	defer p.mu.Unlock()
	worked := false
	for i, g := range got {
		worked = worked || !g.again()
		if !g.again() {
			delete(p.later, refs[i])
		} else if len(p.later) < maxKept {
			if p.later == nil {
				p.later = map[string]bool{}
			}
			p.later[refs[i]] = true
		}
	}
	switch {
	case errors.Is(ctx.Err(), context.DeadlineExceeded) && !worked:
		p.paused = p.clock().Add(p.pauseFor())
	case worked && probe:
		p.paused = time.Time{}
	}
	return got
}

// Run reads the entities that could not be read when they were asked for, as
// when a tool was away, until ctx ends. changed is told of those it read, to
// publish ChangedEvents.
func (p *PerEntity) Run(ctx context.Context, changed func(refs []string)) {
	for {
		wait := p.pauseFor()
		if refs := p.missed(); len(refs) > 0 {
			rctx, cancel := context.WithTimeout(ctx, p.budget())
			got := p.all(rctx, refs, true)
			cancel()
			var read []string
			for i, g := range got {
				if !g.again() {
					read = append(read, refs[i])
				}
			}
			if len(read) > 0 {
				changed(read)
				wait = p.pauseFor() / 30
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
	}
}

// missed are some of the entities to read later; a map gives others each
// time.
func (p *PerEntity) missed() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	var out []string
	for ref := range p.later {
		if out = append(out, ref); len(out) == MaxEntities {
			break
		}
	}
	return out
}

func (p *PerEntity) budget() time.Duration {
	if p.within > 0 {
		return p.within
	}
	return answerWithin
}

func (p *PerEntity) pauseFor() time.Duration {
	if p.pause > 0 {
		return p.pause
	}
	return defaultPause
}

func (p *PerEntity) clock() time.Time {
	if p.now != nil {
		return p.now()
	}
	return time.Now()
}

func (p *PerEntity) get(ref string) ([]Value, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	k := p.kept[ref]
	if k == nil || !p.clock().Before(k.until) {
		return nil, false
	}
	return k.facts, true
}

func (p *PerEntity) read(ctx context.Context, ref string) ([]Value, error) {
	p.mu.Lock()
	changes := p.changes
	p.mu.Unlock()
	at := p.clock()
	vs, of, err := p.Read(ctx, ref)
	if err != nil {
		return nil, err
	}
	for i := range vs {
		if vs[i].ObservedAt.IsZero() {
			vs[i].ObservedAt = at
		}
	}
	keep := p.Keep
	if keep <= 0 {
		keep = defaultKeep
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if changes != p.changes {
		return vs, nil // it may be of before the change
	}
	if len(p.kept) >= maxKept {
		p.kept, p.usedBy = nil, nil
	}
	if p.kept == nil {
		p.kept, p.usedBy = map[string]*keptFacts{}, map[string]map[string]bool{}
	}
	p.drop(ref)
	k := &keptFacts{vs, append([]string{ref}, of...), at.Add(keep)}
	p.kept[ref] = k
	for _, r := range k.of {
		if p.usedBy[r] == nil {
			p.usedBy[r] = map[string]bool{}
		}
		p.usedBy[r][ref] = true
	}
	return vs, nil
}

// drop forgets ref's facts; p.mu is held.
func (p *PerEntity) drop(ref string) {
	k := p.kept[ref]
	if k == nil {
		return
	}
	delete(p.kept, ref)
	for _, r := range k.of {
		delete(p.usedBy[r], ref)
		if len(p.usedBy[r]) == 0 {
			delete(p.usedBy, r)
		}
	}
}

// Changed says that something about refs changed: what was made of them is
// read again when it is next asked for. It answers the entities whose facts
// that may change, sorted: refs, and those kept that were made of one.
func (p *PerEntity) Changed(refs ...string) []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.changes++
	out := map[string]bool{}
	for _, r := range refs {
		out[r] = true
		for ref := range maps.Clone(p.usedBy[r]) {
			out[ref] = true
			p.drop(ref)
		}
	}
	return slices.Sorted(maps.Keys(out))
}

// Reset forgets everything, as when changes may have been missed.
func (p *PerEntity) Reset() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.changes++
	p.kept, p.usedBy = nil, nil
}

// ChangedEvents are the events that say the facts of the entities refs
// changed: one for each or, for more than 500, one without a subject.
func ChangedEvents(refs []string) []events.Event {
	if len(refs) > maxTold {
		return []events.Event{{Type: Changed}}
	}
	out := make([]events.Event, len(refs))
	for i, r := range refs {
		out[i] = events.Event{Type: Changed, Subject: r}
	}
	return out
}
