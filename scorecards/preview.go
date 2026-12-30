package main

import (
	"cmp"
	"context"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/catalog"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/entitymatch"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/glob"
)

const (
	// maxPreview bounds the entities a changed scorecard is tried on.
	maxPreview = 20000
	// maxNamespaces bounds the namespaces a message names.
	maxNamespaces = 5
	// previewTime is the most trying a whole change takes: the catalog
	// waits 15 seconds for a validator.
	previewTime = 9 * time.Second
	pageSize    = 100
)

// preview tells what merging a change would do. It names counts and
// namespaces, never entities, since a check's output goes to whoever reads
// the pipeline's log. Facts marked sensitive are not tried: a change could
// else ask for their values, one count at a time.
type preview struct {
	s         *server
	ctx       context.Context
	now, next *set
	sent      map[string]bool // the refs of the change, which is checked itself
}

func (s *server) newPreview(ctx context.Context, now, next *set, sent map[string]bool) (*preview, context.CancelFunc) {
	ctx, cancel := context.WithTimeout(ctx, previewTime)
	return &preview{s, ctx, now, next, sent}, cancel
}

// of is what merging e would do, as warnings on it: the change can still
// merge.
func (p *preview) of(e *entity) []problem {
	ref := e.ref()
	switch e.kindRef() {
	case cardKind:
		out := p.broken("exemption", "exemptions", func(yield func(string) bool) {
			for _, r := range slices.Sorted(maps.Keys(p.now.exemptions)) {
				if p.now.exemptions[r].card == ref && p.next.exemptions[r] == nil && !yield(r) {
					return
				}
			}
		})
		return append(out, p.levels([]string{ref}, "this scorecard")...)
	case scaleKind:
		var using []string
		for _, r := range slices.Sorted(maps.Keys(p.now.cards)) {
			if p.now.cards[r].scaleRef == ref && !p.sent[r] {
				using = append(using, r)
			}
		}
		out := p.broken("scorecard", "scorecards", func(yield func(string) bool) {
			for _, r := range using {
				if p.next.cards[r] == nil && !yield(r) {
					return
				}
			}
		})
		// Only the scores the levels start at move anything.
		using = slices.DeleteFunc(using, func(r string) bool { return p.next.cards[r] == nil || p.now.cards[r].method != byScore })
		if len(using) > 0 && !sameScores(p.now.scales[ref], p.next.scales[ref]) {
			out = append(out, p.levels(using, plural(len(using), "scorecard that uses this scale", "scorecards that use this scale"))...)
		}
		return out
	}
	return nil
}

func sameScores(a, b *scale) bool {
	return slices.EqualFunc(a.levels, b.levels, func(x, y level) bool {
		return x.ID == y.ID && (x.MinScore == nil) == (y.MinScore == nil) && (x.MinScore == nil || *x.MinScore == *y.MinScore)
	})
}

// broken says that merging the change stops refs from being applied, which
// is an error: they are in the catalog and not in the change.
func (p *preview) broken(one, many string, refs func(yield func(string) bool)) []problem {
	spaces, n, why := map[string]int{}, 0, ""
	for r := range refs {
		if p.sent[r] {
			continue // it has the problem itself
		}
		n++
		spaces[p.now.ents[r].Metadata.Namespace]++
		if why == "" {
			for _, f := range p.next.findings[r] {
				if f.stops {
					why = f.msg
					break
				}
			}
		}
	}
	if n == 0 {
		return nil
	}
	return []problem{{Severity: "error", Message: clip(fmt.Sprintf("merged, %s now in the catalog would no longer be applied, %s: %s. Change them in the same pull request, or first",
		plural(n, one, many), where(spaces), why), maxMessageOut)}}
}

// where names the namespaces with the most first.
func where(spaces map[string]int) string {
	names := slices.SortedFunc(maps.Keys(spaces), func(a, b string) int { return cmp.Or(spaces[b]-spaces[a], strings.Compare(a, b)) })
	var out []string
	for _, ns := range names[:min(len(names), maxNamespaces)] {
		out = append(out, fmt.Sprintf("%d in %s", spaces[ns], ns))
	}
	if more := len(names) - maxNamespaces; more > 0 {
		out = append(out, plural(more, "more namespace", "more namespaces"))
	}
	return strings.Join(out, ", ")
}

// standing is an entity's place on a scorecard.
type standing struct {
	key, label, namespace string
	level                 int
	unknown               bool // some check is
}

// levels says how the levels of what the scorecards refs rate would change.
func (p *preview) levels(refs []string, what string) []problem {
	var (
		newOnes                               = map[string]int{} // by label, for a scorecard the catalog has not
		labels                                []string           // of newOnes, lowest first
		spaces                                = map[string]int{}
		changed, up, down, more, fewer, tried int
		unsure                                int
		partial, hidden, isNew                bool
	)
	warn := func(format string, a ...any) []problem {
		return []problem{{Severity: "warning", Message: clip(fmt.Sprintf(format, a...), maxMessageOut)}}
	}
	for _, ref := range refs {
		was, will := p.now.cards[ref], p.next.cards[ref]
		if will == nil {
			continue
		}
		w := p.s.worldFor(p.ctx, was, will)
		before := map[string]standing{}
		oldDone := true
		var err error
		if was != nil {
			if before, oldDone, err = p.stand(p.now, was, w); err != nil {
				return warn("the levels it would change can't be told now: %v", err)
			}
		}
		after, done, err := p.stand(p.next, will, w)
		if err != nil {
			return warn("the levels it would change can't be told now: %v", err)
		}
		partial = partial || !done || !oldDone
		tried += len(after)
		for _, n := range will.facts() {
			hidden = hidden || p.next.facts.facts[n].Sensitive
		}
		if was == nil {
			isNew = true
			labels = append([]string{will.scale.unrated}, titles(will.scale)...)
			labels = append(labels, "Not enough data", "Not applicable")
			for _, a := range after {
				newOnes[a.label]++
				if a.unknown {
					unsure++
				}
			}
			continue
		}
		for r, a := range after {
			b, had := before[r]
			switch {
			case !had && oldDone:
				more++
			case !had || a.key == b.key:
			default:
				changed++
				spaces[a.namespace]++
				if comparable := a.key != string(notEnoughData) && a.key != string(noneApply) && b.key != string(notEnoughData) && b.key != string(noneApply); comparable && a.level > b.level {
					up++
				} else if comparable && a.level < b.level {
					down++
				}
			}
		}
		if done {
			for r := range before {
				if _, still := after[r]; !still {
					fewer++
				}
			}
		}
	}
	var parts []string
	if isNew {
		if tried == 0 {
			return warn("merged, %s would rate nothing now in the catalog%s", what, note(partial, false, 0))
		}
		var ls []string
		for _, l := range labels {
			if n := newOnes[l]; n > 0 {
				ls = append(ls, fmt.Sprintf("%d %s", n, l))
				delete(newOnes, l)
			}
		}
		return warn("merged, %s would rate %s now in the catalog: %s%s", what, plural(tried, "entity", "entities"), strings.Join(ls, ", "), note(partial, hidden, unsure))
	}
	if changed > 0 {
		moves := []string{}
		if up > 0 {
			moves = append(moves, fmt.Sprintf("%d up", up))
		}
		if down > 0 {
			moves = append(moves, fmt.Sprintf("%d down", down))
		}
		s := "change the level of " + plural(changed, "entity", "entities")
		if len(moves) > 0 {
			s += " (" + strings.Join(moves, ", ") + ")"
		}
		parts = append(parts, s+", "+where(spaces))
	}
	if more > 0 {
		parts = append(parts, "rate "+plural(more, "entity", "entities")+" more")
	}
	if fewer > 0 {
		parts = append(parts, "no longer rate "+plural(fewer, "entity", "entities"))
	}
	if len(parts) == 0 {
		return nil
	}
	return warn("merged, %s would %s%s", what, strings.Join(parts, ", and "), note(partial, hidden, 0))
}

func note(partial, hidden bool, unsure int) string {
	var out string
	if unsure > 0 {
		out += fmt.Sprintf("; %d of them have checks that are unknown now", unsure)
	}
	if hidden {
		out += "; checks that read sensitive facts are left out as unknown"
	}
	if partial {
		out += "; not every entity could be tried, so there may be more"
	}
	return out + "."
}

func titles(s *scale) (out []string) {
	for _, l := range s.levels {
		out = append(out, l.Title)
	}
	return out
}

// stand rates what c is for among the catalog's entities, the change's own
// left out. done says that it was all of them.
func (p *preview) stand(st *set, c *card, w *world) (out map[string]standing, done bool, err error) {
	names := slices.DeleteFunc(c.facts(), func(n string) bool { return st.facts.facts[n].Sensitive })
	excused, err := p.s.excuses(p.ctx, st, c, w.now, maxPreview)
	if err != nil {
		return nil, false, err
	}
	out = map[string]standing{}
	done, err = p.s.each(p.ctx, st.conf, c.namespace, c.match, maxPreview, func(es []*entity) {
		refs := make([]string, len(es))
		for i, e := range es {
			refs[i] = e.ref()
		}
		known, _, ferr := p.s.factsOf(p.ctx, st.facts, refs, names, false)
		if ferr != nil {
			slog.WarnContext(p.ctx, "trying a change without the facts kept", "err", ferr)
		}
		for i, e := range es {
			if p.sent[refs[i]] {
				continue
			}
			r := c.evaluate(e.raw, known[refs[i]], excused[refs[i]], w)
			out[refs[i]] = standing{c.key(r), c.label(r), e.Metadata.Namespace, r.level,
				slices.ContainsFunc(r.checks, func(k checkResult) bool { return k.status == notKnown })}
		}
	})
	return out, done, err
}

// scope is m for a scorecard in namespace: for its own namespace's entities
// unless that is a global one. ok is false when that leaves none.
func scope(conf *config, namespace string, m entitymatch.Match) (_ entitymatch.Match, ok bool) {
	if !conf.global(namespace) {
		if len(m.Namespaces) > 0 && !slices.ContainsFunc(m.Namespaces, func(p string) bool { return glob.Match(p, namespace) }) {
			return m, false
		}
		m.Namespaces = []string{namespace}
	}
	return m, true
}

// each goes through the entities m selects, for a scorecard in namespace:
// its own namespace's unless that is a global one. The catalog applies m, so
// it can ask what only the catalog knows, such as tiers. done says that it
// went through all of them, before the time was up or most (0 = no bound) was
// reached.
func (s *server) each(ctx context.Context, conf *config, namespace string, m entitymatch.Match, most int, page func([]*entity)) (done bool, err error) {
	m, ok := scope(conf, namespace, m)
	if !ok {
		return true, nil
	}
	cursor, n := "", 0
	for {
		got, err := s.catalog.QueryAsPlugin(ctx, catalog.Select{Selector: m, Limit: pageSize, Cursor: cursor})
		switch {
		case err != nil && n > 0 && ctx.Err() != nil:
			return false, nil // the time is up
		case err != nil:
			return false, err
		}
		if most == 0 && !got.Complete {
			return false, nil // what an entity is inside, or runs in, may be missing
		}
		es := make([]*entity, 0, len(got.Items))
		for _, b := range got.Items {
			if e, err := readEntity(b); err == nil && e.rated() {
				es = append(es, e)
			}
		}
		page(es)
		n += len(got.Items)
		if cursor = got.NextCursor; cursor == "" {
			return got.Complete, nil
		}
		if most > 0 && n >= most || ctx.Err() != nil {
			return false, nil
		}
	}
}

func plural(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %s", n, many)
}
