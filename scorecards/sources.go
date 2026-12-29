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

// factsOf asks the sources for facts of up to facts.MaxEntities entities.
// What is not known, too old or could not be read is not there.
func (s *server) factsOf(ctx context.Context, reg *registry, refs, names []string) map[string]map[string]factValue {
	ask := map[string][]string{} // by plugin
	for _, n := range names {
		for _, p := range reg.sources[n] {
			ask[p] = append(ask[p], n)
		}
	}
	var mu sync.Mutex
	got := map[string]map[string]map[string]factValue{} // plugin, entity, fact
	var wg sync.WaitGroup
	for _, p := range slices.Sorted(maps.Keys(ask)) {
		wg.Go(func() {
			vs, err := s.askSource(ctx, reg, p, refs, ask[p])
			s.metrics.asked(p, err)
			if err != nil {
				slog.WarnContext(ctx, "cannot read facts", "plugin", p, "err", err)
				return
			}
			mu.Lock()
			defer mu.Unlock()
			got[p] = vs
		})
	}
	wg.Wait()
	out := map[string]map[string]factValue{}
	for _, ref := range refs {
		out[ref] = map[string]factValue{}
		for _, n := range names {
			// The first with a value counts, and none (nil) only when no
			// source has a value.
			for _, p := range reg.sources[n] {
				v, ok := got[p][ref][n]
				if have, had := out[ref][n]; ok && (!had || have.value == nil && v.value != nil) {
					out[ref][n] = v
				}
			}
		}
	}
	return out
}

func (s *server) askSource(ctx context.Context, reg *registry, plugin string, refs, names []string) (map[string]map[string]factValue, error) {
	ctx, cancel := context.WithTimeout(ctx, askTime)
	defer cancel()
	out := map[string]map[string]factValue{}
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
		}
		err := s.calls().JSON(ctx, core.Request{Method: http.MethodPost, Path: core.Path(facts.Capability, plugin, "/facts/query"),
			Body: facts.Query{Entities: refs, Facts: names}, Repeatable: true}, &ans)
		if err != nil {
			return nil, err
		}
		now := s.now()
		for _, it := range ans.Items {
			if out[it.Entity] == nil {
				out[it.Entity] = map[string]factValue{}
			}
			for _, f := range it.Facts {
				d, ok := reg.facts[f.Name]
				if !ok || now.Sub(f.ObservedAt) > d.MaxAge {
					continue
				}
				v, err := facts.Decode(d.Type, f.Value)
				if err != nil {
					slog.WarnContext(ctx, "ignoring a fact's value", "plugin", plugin, "fact", f.Name, "entity", it.Entity, "err", err)
					continue
				}
				out[it.Entity][f.Name] = factValue{v, f.ObservedAt, f.URL}
			}
		}
	}
	return out, nil
}

// calls is the client of core and of other plugins' capabilities.
func (s *server) calls() *core.Client {
	return &core.Client{URL: s.catalog.Core, Token: s.catalog.Token, HTTP: s.catalog.HTTP}
}

// watchSources says how the fact sources' condition counts: without them,
// scorecards still work, with fewer facts, so it is for admins to see and
// never takes the plugin out of use.
func (s *server) watchSources() {
	s.health.SetSeverity(condSources, health.SeverityWarning)
	s.health.ReadyWhen(health.Configured)
}
