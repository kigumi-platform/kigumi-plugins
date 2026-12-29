package main

import (
	"maps"
	"slices"
	"strings"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/events"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/facts"
)

// factCounts are an entity's errors and warnings.
type factCounts [2]int

// tellFacts tells scorecards whose errors and warnings changed since every
// validator last answered: x is the index they have now all answered about.
// The first time, that is said once for all. Each replica tells it for
// itself: a scorecard may ask any of them, and one that is behind has not
// told yet.
func (s *server) tellFacts(x *index) {
	now := make(map[string]factCounts, len(x.byRef))
	for ref := range x.byRef {
		if kind, _, _ := strings.Cut(ref, ":"); kind != "user" && kind != "serviceaccount" {
			now[ref] = factCounts{}
		}
	}
	for _, p := range s.problems(x) {
		n, ok := now[p.Entity]
		if !ok {
			continue
		}
		if p.Severity == "warning" {
			n[1]++
		} else {
			n[0]++
		}
		now[p.Entity] = n
	}
	s.toldMu.Lock()
	defer s.toldMu.Unlock()
	was := s.toldFacts
	s.toldFacts = now
	if s.events == nil {
		return
	}
	if was == nil {
		s.events.Publish(events.Event{Type: facts.Changed})
		return
	}
	var changed []string
	for _, ref := range slices.Sorted(maps.Keys(now)) {
		if old, ok := was[ref]; !ok || old != now[ref] {
			changed = append(changed, ref)
		}
	}
	s.events.Publish(facts.ChangedEvents(changed)...)
}
