package main

import (
	"slices"
	"sync"
)

// The list's filters count every entity by kind, type, owner and so on, for
// each page. columns has these as numbers, so that counting them is quick.
type columns struct {
	once                                   sync.Once
	kind, typ, lifecycle, namespace, owner column
	tag                                    column
}

// column is one field of an index's entities: at has, for each, where in
// all the numbers of its values start, up to the next one's; a number is a
// value's place in values.
type column struct {
	at     []int32
	all    []int32
	values []string
}

func (c column) of(i int32) []int32 { return c.all[c.at[i]:c.at[i+1]] }

// is reports whether the entity at i has the value numbered n.
func (c column) is(i, n int32) bool { return slices.Contains(c.of(i), n) }

// number is v's, -1 for a value no entity has.
func (c column) number(v string) int32 { return int32(slices.Index(c.values, v)) }

// newColumn reads what of answers for each entity: its values, each once;
// "" is none.
func newColumn(es []*Entity, of func(e *Entity, add func(string))) column {
	c := column{at: make([]int32, 0, len(es)+1), all: make([]int32, 0, len(es))}
	numbers := map[string]int32{}
	for _, e := range es {
		start := len(c.all)
		c.at = append(c.at, int32(start))
		of(e, func(v string) {
			if v == "" {
				return
			}
			n, ok := numbers[v]
			if !ok {
				n = int32(len(c.values))
				numbers[v] = n
				c.values = append(c.values, v)
			}
			if !slices.Contains(c.all[start:], n) {
				c.all = append(c.all, n)
			}
		})
	}
	c.at = append(c.at, int32(len(c.all)))
	return c
}

func (x *index) columns() *columns {
	c := &x.cols
	c.once.Do(func() {
		one := func(f func(*Entity) string) column {
			return newColumn(x.entities, func(e *Entity, add func(string)) { add(f(e)) })
		}
		c.kind = one((*Entity).KindRef)
		c.typ = one(func(e *Entity) string { return specString(e, "type") })
		c.lifecycle = one(func(e *Entity) string { return specString(e, "lifecycle") })
		c.namespace = one(func(e *Entity) string { return e.Metadata.Namespace })
		c.owner = newColumn(x.entities, func(e *Entity, add func(string)) {
			for _, rel := range e.Relations {
				if rel.Type == "ownedBy" {
					add(rel.TargetRef)
				}
			}
		})
		c.tag = newColumn(x.entities, func(e *Entity, add func(string)) {
			for _, t := range e.Metadata.Tags {
				add(t)
			}
		})
	})
	return c
}

// counter counts a column's values.
type counter struct {
	c     column
	n     []int
	order []int32 // those counted, as first seen
}

func newCounter(c column) *counter { return &counter{c: c, n: make([]int, len(c.values))} }

func (t *counter) add(i int32) {
	for _, v := range t.c.of(i) {
		if t.n[v] == 0 {
			t.order = append(t.order, v)
		}
		t.n[v]++
	}
}

// into gives t what was counted, but for values skip says to leave out.
func (t *counter) into(to *tally, skip func(value string) bool) {
	for _, v := range t.order {
		if s := t.c.values[v]; skip == nil || !skip(s) {
			to.addN(s, t.n[v])
		}
	}
}
