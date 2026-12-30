package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/catalog"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/core"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/facts"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/health"
)

const (
	factsTTL = time.Minute
	askTime  = 5 * time.Second // the most a fact source has to answer
	// condSources is the health condition about the fact sources.
	condSources = "FactSourcesReady"
)

// registry is what the fact-source.v1 providers offer.
type registry struct {
	facts map[string]facts.Fact
	// sources are the providers that offer each fact, as its type says, in
	// kigumi.yml's order.
	sources map[string][]string
	unread  bool     // which providers there are is not known yet
	down    []string // the providers that did not say what they offer, and never have

	mu       sync.Mutex
	compiled map[string]*expr // by source
}

// maxCompiled bounds the expressions kept, which proposed changes add to.
const maxCompiled = 5000

// compile is compile with the facts r has. It keeps what it compiled, as the
// scorecards are read again every few seconds.
func (r *registry) compile(src string) (*expr, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if x := r.compiled[src]; x != nil {
		return x, nil
	}
	x, err := compile(src, r.facts)
	if err != nil {
		return nil, err
	}
	if r.compiled == nil || len(r.compiled) >= maxCompiled {
		r.compiled = map[string]*expr{}
	}
	r.compiled[src] = x
	return x, nil
}

// fetchRegistry asks every provider what it offers. One that does not answer
// keeps offering what it last did.
func (s *server) fetchRegistry(ctx context.Context) (*registry, bool, error) {
	ps, err := s.calls().Providers(ctx, facts.Capability, "")
	if err != nil {
		return nil, false, err
	}
	got := make([][]facts.Fact, len(ps))
	var wg sync.WaitGroup
	for i, p := range ps {
		if !p.Ready() {
			continue
		}
		wg.Go(func() {
			ctx, cancel := context.WithTimeout(ctx, askTime)
			defer cancel()
			var ans struct{ Items []facts.Fact }
			if err := s.calls().JSON(ctx, core.Request{Path: core.Path(facts.Capability, p.Name, "/facts")}, &ans); err != nil {
				slog.WarnContext(ctx, "a plugin doesn't say which facts it offers", "plugin", p.Name, "err", err)
				return
			}
			got[i] = append([]facts.Fact{}, ans.Items...)
		})
	}
	wg.Wait()
	if s.lastFacts == nil {
		// After a start: what a plugin that is away offered before it.
		if s.lastFacts, err = s.rec.sources(ctx); err != nil {
			s.lastFacts = nil
			return nil, false, err
		}
		s.keptFacts = s.lastFacts
	}
	reg := &registry{facts: map[string]facts.Fact{}, sources: map[string][]string{}}
	last := map[string][]facts.Fact{}
	var away, wrong []string
	for i, p := range ps {
		fs := got[i]
		if fs == nil {
			away = append(away, p.Label())
			var ok bool
			if fs, ok = s.lastFacts[p.Name]; !ok {
				reg.down = append(reg.down, p.Label())
				continue
			}
		}
		last[p.Name] = fs
		for _, f := range fs {
			if err := f.Check(); err != nil {
				wrong = append(wrong, fmt.Sprintf("%s: %v", p.Label(), err))
				continue
			}
			first, ok := reg.facts[f.Name]
			switch {
			case !ok:
				reg.facts[f.Name] = f
			case first.Type != f.Type:
				wrong = append(wrong, fmt.Sprintf("%s offers %s as %s, but %s offers it as %s, which counts", p.Label(), f.Name, f.Type, reg.sources[f.Name][0], first.Type))
				continue
			default:
				// Whoever offers it, it is as sensitive as any of them says.
				first.Sensitive = first.Sensitive || f.Sensitive
				reg.facts[f.Name] = first
			}
			reg.sources[f.Name] = append(reg.sources[f.Name], p.Name)
		}
	}
	s.lastFacts = last
	if !reflect.DeepEqual(s.keptFacts, last) {
		if err := s.rec.keepSources(ctx, last); err != nil {
			slog.WarnContext(ctx, "cannot keep which facts the plugins offer", "err", err)
		} else {
			s.keptFacts = last
		}
	}
	if len(reg.down) > 0 {
		// Not for a minute: as kigumi starts, it is about to answer.
		time.AfterFunc(catalog.DefaultRetry, s.registry.Invalidate)
	}
	switch {
	case len(wrong) > 0:
		s.health.Set(condSources, false, "WrongFacts", clip(strings.Join(wrong, "; "), maxMessageOut))
	case len(away) > 0:
		s.health.Set(condSources, false, "Unavailable", "These plugins don't answer, so facts only they have go unknown once the last ones are too old: "+strings.Join(away, ", "))
	default:
		s.health.Set(condSources, true, "Ready", "")
	}
	if old := s.lastRegistry; old != nil && reflect.DeepEqual(old.facts, reg.facts) && reflect.DeepEqual(old.sources, reg.sources) && slices.Equal(old.down, reg.down) {
		return old, true, nil // with what it compiled
	}
	s.lastRegistry = reg
	return reg, true, nil
}

// told is what one source answered.
type told struct {
	ok     bool // it did
	values map[factKey]heard
	failed map[string]bool // the entities it could not read now
}

// factsOf asks the sources for facts of up to facts.MaxEntities entities.
// What is not known or too old is not there. For a source that can't tell
// now, what it last said counts, until that is too old. keep has what they
// say kept for that.
//
// late says that a source couldn't tell, so it is worth asking again soon.
// The error is that of the records, with what is known without them.
func (s *server) factsOf(ctx context.Context, reg *registry, refs, names []string, keep bool) (_ map[string]map[string]factValue, late bool, _ error) {
	if len(refs) == 0 {
		return nil, false, nil
	}
	ask := map[string][]string{} // by plugin
	for _, n := range names {
		for _, p := range reg.sources[n] {
			ask[p] = append(ask[p], n)
		}
	}
	var mu sync.Mutex
	got := map[string]told{}
	var wg sync.WaitGroup
	for _, p := range slices.Sorted(maps.Keys(ask)) {
		wg.Go(func() {
			t, err := s.askSource(ctx, p, refs, ask[p])
			s.metrics.asked(p, err)
			if err != nil {
				slog.WarnContext(ctx, "cannot read facts; using the last ones", "plugin", p, "err", err)
			}
			mu.Lock()
			defer mu.Unlock()
			got[p] = t
			late = late || !t.ok || len(t.failed) > 0
		})
	}
	wg.Wait()
	last, err := s.rec.facts(ctx, refs, names)
	now := s.now()
	fresh, gone := map[factKey]heard{}, []factKey{}
	out := map[string]map[string]factValue{}
	for _, ref := range refs {
		out[ref] = map[string]factValue{}
		for _, n := range names {
			d := reg.facts[n]
			// The first with a value counts, and none (nil) only when no
			// source has a value.
			for _, p := range reg.sources[n] {
				k, t := factKey{ref, n, p}, got[p]
				old, had := last[k]
				h, ok := t.values[k]
				if ok {
					if had && h.value == old.value && h.url == old.url && h.observedAt.Sub(old.observedAt) < d.MaxAge/4 {
						// Not worth writing down again.
					} else {
						fresh[k] = h
					}
				} else if !t.ok || t.failed[ref] {
					h, ok = old, had
				} else if had {
					gone = append(gone, k)
				}
				if !ok || now.Sub(h.observedAt) > d.MaxAge {
					continue
				}
				v, verr := facts.Decode(d.Type, json.RawMessage(h.value))
				if verr != nil {
					delete(fresh, k)
					slog.WarnContext(ctx, "ignoring a fact's value", "plugin", p, "fact", n, "entity", ref, "err", verr)
					continue
				}
				if have, had := out[ref][n]; !had || have.value == nil && v != nil {
					out[ref][n] = factValue{v, h.observedAt, h.url}
				}
			}
		}
	}
	if keep && err == nil {
		err = s.rec.keepFacts(ctx, fresh, gone)
	}
	return out, late, err
}

func (s *server) askSource(ctx context.Context, plugin string, refs, names []string) (told, error) {
	ctx, cancel := context.WithTimeout(ctx, askTime)
	defer cancel()
	out := told{values: map[factKey]heard{}, failed: map[string]bool{}}
	for names := range slices.Chunk(names, facts.MaxFacts) {
		var ans struct {
			Items []struct {
				Entity string
				Facts  []struct {
					Name       string
					Value      json.RawMessage
					ObservedAt time.Time
					URL        string
				}
			}
			Failures []facts.Failure
		}
		err := s.calls().JSON(ctx, core.Request{Method: http.MethodPost, Path: core.Path(facts.Capability, plugin, "/facts/query"),
			Body: facts.Query{Entities: refs, Facts: names}, Repeatable: true}, &ans)
		if err != nil {
			return told{}, err
		}
		for _, it := range ans.Items {
			for _, f := range it.Facts {
				v := string(f.Value)
				if v == "" {
					v = "null"
				}
				out.values[factKey{it.Entity, f.Name, plugin}] = heard{v, f.ObservedAt, f.URL}
			}
		}
		for _, f := range ans.Failures {
			out.failed[f.Entity] = true
		}
	}
	out.ok = true
	return out, nil
}

// calls is the client of core and of other plugins' capabilities.
func (s *server) calls() *core.Client {
	return &core.Client{URL: s.catalog.Core, Token: s.catalog.Token, HTTP: s.catalog.HTTP}
}

// watchHealth says how the conditions about fact sources and results count: without them,
// scorecards still work, with fewer facts, so it is for admins to see and
// never takes the plugin out of use.
func (s *server) watchHealth() {
	s.health.SetSeverity(condResults, health.SeverityWarning)
	s.health.SetSeverity(condSources, health.SeverityWarning)
	s.health.ReadyWhen(health.Configured)
}
