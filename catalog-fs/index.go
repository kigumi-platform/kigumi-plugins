package main

import "sort"

// index is an immutable snapshot of the catalog. A new one is built on every
// load and swapped in whole.
type index struct {
	entities  []*Entity // sorted by kind, namespace, name
	byRef     map[string]*Entity
	problems  []Problem // sorted by source, line, message
	rootError bool      // root missing or unreadable
}

func (x *index) get(ref string) *Entity { return x.byRef[ref] }

// buildIndex registers entities (given in file-path order, so the first
// definition of a ref wins) and sorts everything.
func buildIndex(ents []*Entity, probs []Problem, rootError bool) *index {
	x := &index{byRef: map[string]*Entity{}, rootError: rootError}
	for _, e := range ents {
		ref := e.Ref()
		if first, dup := x.byRef[ref]; dup {
			probs = append(probs, Problem{e.Source, e.Line, "duplicate entity " + ref + ", already defined in " + first.Source + ":" + itoa(first.Line)})
			continue
		}
		x.byRef[ref] = e
		x.entities = append(x.entities, e)
	}
	sort.Slice(x.entities, func(i, j int) bool {
		a, b := x.entities[i], x.entities[j]
		if a.Kind != b.Kind {
			return a.Kind < b.Kind
		}
		if a.Metadata.Namespace != b.Metadata.Namespace {
			return a.Metadata.Namespace < b.Metadata.Namespace
		}
		return a.Metadata.Name < b.Metadata.Name
	})
	sort.SliceStable(probs, func(i, j int) bool {
		a, b := probs[i], probs[j]
		if a.Source != b.Source {
			return a.Source < b.Source
		}
		if a.Line != b.Line {
			return a.Line < b.Line
		}
		return a.Message < b.Message
	})
	x.problems = probs
	if x.problems == nil {
		x.problems = []Problem{}
	}
	return x
}
