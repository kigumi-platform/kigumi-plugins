package main

import (
	"context"
	"maps"
	"slices"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/events"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/facts"
)

// fact-source.v1: what docs an entity has, for scorecards. It is worked out
// each time search looks at the docs, so asking for it is cheap.

const (
	factDocs   = "docs.count"
	factPages  = "docs.pages"
	factBroken = "docs.brokenLinks"
)

var factKinds = []string{"domain", "system", "component", "resource", "api", "repository"}

// docFacts are the facts of an entity.
type docFacts struct {
	docs, pages, broken int
	unread              bool // a doc could not be read, so pages and broken are not known
}

// factState is every entity's facts, after a look at all docs.
type factState struct {
	at    time.Time
	byRef map[string]docFacts // of entities with docs
}

func (s *server) offeredFacts() []facts.Fact {
	age := time.Hour
	if st := s.settings.Load(); st != nil {
		age = max(age, 3*st.refresh)
	}
	return []facts.Fact{
		{Name: factDocs, Title: "Docs", Description: "How many docs are about it.", Type: facts.Number, Unit: "docs", Kinds: factKinds, MaxAge: age},
		{Name: factPages, Title: "Pages of docs", Description: "How many pages its docs have together.", Type: facts.Number, Unit: "pages", Kinds: factKinds, MaxAge: age},
		{Name: factBroken, Title: "Broken links in docs", Description: "How many links in its docs lead to no page.", Type: facts.Number, Unit: "links", Kinds: factKinds, MaxAge: age},
	}
}

func (s *server) readFacts(_ context.Context, q facts.Query) (*facts.Answer, error) {
	st := s.facts.Load()
	ans := &facts.Answer{}
	for _, ref := range q.Entities {
		if st == nil {
			ans.Failures = append(ans.Failures, facts.Failure{Entity: ref, Message: "The docs haven't all been read yet."})
			continue
		}
		f := st.byRef[ref]
		value := func(name string, n int) facts.Value {
			return facts.Value{Name: name, Value: float64(n), ObservedAt: st.at}
		}
		vs := []facts.Value{value(factDocs, f.docs)}
		if f.unread {
			ans.Failures = append(ans.Failures, facts.Failure{Entity: ref, Message: "Some of its docs can't be read."})
		} else {
			vs = append(vs, value(factPages, f.pages), value(factBroken, f.broken))
		}
		ans.Items = append(ans.Items, facts.EntityFacts{Entity: ref, Facts: vs})
	}
	return ans, nil
}

// countFacts works the facts out after a sweep that saw every doc, unread
// being the keys of those it could not read, and tells scorecards what
// changed: the first time, once for all.
func (s *server) countFacts(docs []*entity, unread map[string]bool) {
	now := &factState{at: time.Now(), byRef: map[string]docFacts{}}
	for _, e := range docs {
		key := e.Metadata.Namespace + "/" + e.Metadata.Name
		pages, broken, ok := s.index.counts(key)
		refs := e.related("documents")
		slices.Sort(refs)
		for _, ref := range slices.Compact(refs) {
			f := now.byRef[ref]
			f.docs++
			f.pages += pages
			f.broken += broken
			f.unread = f.unread || !ok || unread[key]
			now.byRef[ref] = f
		}
	}
	was := s.facts.Swap(now)
	if s.events == nil {
		return
	}
	if was == nil {
		s.events.Publish(events.Event{Type: facts.Changed})
		return
	}
	changed := map[string]bool{}
	for ref, f := range now.byRef {
		if was.byRef[ref] != f {
			changed[ref] = true
		}
	}
	for ref := range was.byRef {
		if _, ok := now.byRef[ref]; !ok {
			changed[ref] = true
		}
	}
	s.events.Publish(facts.ChangedEvents(slices.Sorted(maps.Keys(changed)))...)
}

// counts are the pages of the doc key and its links that lead nowhere; not
// ok when it is not in the index.
func (x *searchIndex) counts(key string) (pages, broken int, ok bool) {
	x.mu.RLock()
	defer x.mu.RUnlock()
	d := x.docs[key]
	if d == nil {
		return 0, 0, false
	}
	return len(d.pages), d.broken + len(x.crossBrokenLocked(key)), true
}
