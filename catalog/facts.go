package main

import (
	"context"
	"slices"
	"strings"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/facts"
	catalogspec "kigumi.sadman.xyz/kigumi/spec/catalog"
)

// fact-source.v1: what the catalog knows of an entity that the entity itself
// does not say, for scorecards.

const (
	factErrors   = "catalog.errors"
	factWarnings = "catalog.warnings"
	// maxFactKinds is the most kinds the contract takes for a fact.
	maxFactKinds = 50
)

// offeredFacts are the numbers of an entity's problems, for every kind but
// people and their accounts, which nothing measures.
func (s *server) offeredFacts() []facts.Fact {
	var kinds []string
	for _, k := range catalogspec.Kinds {
		if k != "User" && k != "ServiceAccount" {
			kinds = append(kinds, strings.ToLower(k))
		}
	}
	if x := s.index(); x != nil && x.kinds != nil {
		for _, k := range x.kinds.Extra() {
			if !slices.Contains(kinds, k.Ref()) {
				kinds = append(kinds, k.Ref())
			}
		}
	}
	kinds = kinds[:min(len(kinds), maxFactKinds)]
	return []facts.Fact{
		{Name: factErrors, Title: "Catalog errors", Description: "How many errors the catalog and its validators found in the entity, such as a reference to nothing.",
			Type: facts.Number, Unit: "errors", Kinds: kinds, MaxAge: time.Hour},
		{Name: factWarnings, Title: "Catalog warnings", Description: "How many warnings the catalog and its validators have about the entity.",
			Type: facts.Number, Unit: "warnings", Kinds: kinds, MaxAge: time.Hour},
	}
}

// readFacts counts the problems of the entities q names. They are known once
// every validator has answered about an entity: before, one could be
// missing, and none would look like a pass.
func (s *server) readFacts(_ context.Context, q facts.Query) (*facts.Answer, error) {
	x, v := s.index(), s.validated.Load()
	ans := &facts.Answer{}
	if x == nil {
		return ans, nil
	}
	count := map[string]*[2]float64{}
	for _, ref := range q.Entities {
		if x.byRef[ref] != nil {
			count[ref] = &[2]float64{}
		}
	}
	for _, p := range s.problems(x) {
		if n := count[p.Entity]; n == nil {
			continue
		} else if p.Severity == "warning" {
			n[1]++
		} else {
			n[0]++
		}
	}
	for _, ref := range q.Entities {
		n := count[ref]
		switch {
		case n == nil:
			continue
		case v == nil || !v.all || !v.seen(ref):
			ans.Failures = append(ans.Failures, facts.Failure{Entity: ref, Message: "The catalog's validators haven't all answered yet."})
			continue
		}
		var vs []facts.Value
		for _, name := range q.Facts {
			switch name {
			case factErrors:
				vs = append(vs, facts.Value{Name: name, Value: n[0], ObservedAt: v.at})
			case factWarnings:
				vs = append(vs, facts.Value{Name: name, Value: n[1], ObservedAt: v.at})
			}
		}
		ans.Items = append(ans.Items, facts.EntityFacts{Entity: ref, Facts: vs})
	}
	return ans, nil
}
