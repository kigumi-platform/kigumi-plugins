package main

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
)

const (
	maxMessageOut = 500  // the longest problem message entity-defaults.v1 takes
	maxProblems   = 1000 // what entity-defaults.v1 takes in one answer
	maxFills      = 100  // what entity-defaults.v1 takes for one entity
)

type problem struct {
	Ref      string `json:"ref"` // the entity it is about, usually a rule
	Severity string `json:"severity"`
	Message  string `json:"message"`
	Field    string `json:"field,omitempty"`
}

// fill is one field to fill in of one entity, as entity-defaults.v1 answers
// it.
type fill struct {
	Path  []string `json:"path"`
	Value any      `json:"value"`
	Rule  string   `json:"rule"` // the DefaultRule's ref, which the catalog links
}

type item struct {
	Ref string `json:"ref"`
	Set []fill `json:"set"`
}

// lossKey is a rule's field another rule, winner, fills in first.
type lossKey struct{ rule, winner, field string }

// whenKey is a rule whose when fails on some entity, and how, as whyFailed
// says it.
type whenKey struct{ rule, why string }

// defaulting is one defaults request: the rules, from its inputs, and what
// applying them found, which becomes the problems. The answer depends only
// on the request, and a problem about a rule only on the rules and the
// global namespaces: a load sends its entities in batches, and the catalog
// shows a problem every batch answers alike once.
type defaulting struct {
	rules    []*rule // by ref
	ruleErrs []problem
	losses   map[lossKey]bool
	whenErrs map[whenKey]bool
	capped   []string // the entities with more fills than an answer takes
}

// newDefaulting reads the rules among inputs. Inputs of another kind are
// not the plugin's and are left alone; a ref given twice counts once, as the
// catalog has one entity by ref.
func newDefaulting(globals []string, inputs []*entity) *defaulting {
	d := &defaulting{losses: map[lossKey]bool{}, whenErrs: map[whenKey]bool{}}
	seen := map[string]bool{}
	for _, e := range inputs {
		if e.kindRef != ruleKind || seen[e.ref] {
			continue
		}
		seen[e.ref] = true
		r, ps := readRule(e, slices.Contains(globals, e.namespace), globals)
		d.ruleErrs = append(d.ruleErrs, ps...)
		if r != nil {
			d.rules = append(d.rules, r)
		}
	}
	slices.SortFunc(d.rules, func(a, b *rule) int { return strings.Compare(a.ref, b.ref) })
	return d
}

// ordered is the rules in the order they fill in an entity of namespace ns:
// those in its own namespace first, then the global ones, each by ref. A
// team's own rules thus come before the platform's, which they may refine.
func (d *defaulting) ordered(ns string) []*rule {
	out := make([]*rule, 0, len(d.rules))
	for _, own := range []bool{true, false} {
		for _, r := range d.rules {
			if (r.namespace == ns) == own {
				out = append(out, r)
			}
		}
	}
	return out
}

// fill answers the fields to fill in of each entity, in the order sent,
// those without any left out.
func (d *defaulting) fill(ents []*entity) []item {
	items := []item{}
	for _, e := range ents {
		if configKind(e.kindRef) {
			continue // never filled in; the catalog does not send them
		}
		var set []fill
		for _, r := range d.ordered(e.namespace) {
			if !r.applies(e) {
				continue
			}
			ok, err := r.when(e)
			if err != nil {
				d.whenErrs[whenKey{r.ref, whyFailed(err)}] = true
				continue
			}
			if !ok {
				continue
			}
			for _, l := range r.set {
				v, ok := l.valueFor(e)
				if !ok {
					continue
				}
				if i := slices.IndexFunc(set, func(f fill) bool { return overlaps(f.Path, l.path) }); i >= 0 {
					d.losses[lossKey{r.ref, set[i].Rule, l.field}] = true
					continue
				}
				set = append(set, fill{Path: l.path, Value: v, Rule: r.ref})
			}
		}
		if len(set) > maxFills {
			set = set[:maxFills]
			d.capped = append(d.capped, e.ref)
		}
		if len(set) > 0 {
			items = append(items, item{Ref: e.ref, Set: set})
		}
	}
	return items
}

// valueFor is what l fills in of e: a template rendered against the entity
// as sent, or the literal. ok is false when a field the template names is
// missing or empty, so the leaf has nothing to fill in.
func (l leaf) valueFor(e *entity) (any, bool) {
	if l.tmpl == nil {
		return l.value, true
	}
	s, ok := l.tmpl.Expand(e.tmpl, nil)
	return s, ok
}

// overlaps reports whether two paths fill in the same field, or one a
// field within the other's: spec.lifecycle and spec.lifecycle, or spec.a
// and spec.a.b, which the catalog cannot both fill in.
func overlaps(a, b []string) bool {
	n := min(len(a), len(b))
	return slices.Equal(a[:n], b[:n])
}

// whyFailed is how a when failed, in words that do not depend on the
// entity, such as a value it read: the same failure on another batch's
// entities must read the same.
func whyFailed(err error) string {
	msg := err.Error()
	for _, c := range []struct{ has, why string }{
		{"no such key", "a field it reads is missing; read one that may be with has() or .?field.orValue()"},
		{"no such attribute", "a field it reads is missing; read one that may be with has() or .?field.orValue()"},
		{"cost limit exceeded", "it does more work than the cost limit of 10000 allows"},
		{"no matching overload", "a value it reads has a type it does not take"},
		{"no such overload", "a value it reads has a type it does not take"},
		{"did not give a bool", "it does not give a bool"},
		{"division by zero", "it divides by zero"},
		{"modulus by zero", "it divides by zero"},
		{"index out of range", "it reads past the end of a list"},
	} {
		if strings.Contains(msg, c.has) {
			return c.why
		}
	}
	return "it errors"
}

// problems are what is wrong with the rules, and what applying them found:
// one problem per rule, field and cause however many entities it is about,
// naming none of them, so a rule that loses to another on a thousand
// entities, in however many batches, says so once. Sorted, so that the
// answer is the same every time.
func (d *defaulting) problems() []problem {
	out := append([]problem{}, d.ruleErrs...)
	for k := range d.losses {
		field := strings.TrimPrefix(k.field, "spec.set.")
		msg := fmt.Sprintf("%s comes from rule %s instead, on the entities both fill in, as it comes first: rules in an entity's own namespace before global ones, each by ref; leave the field out of one of them, or narrow its match",
			field, k.winner)
		out = append(out, problem{Ref: k.rule, Severity: "warning", Field: k.field, Message: clip(msg, maxMessageOut)})
	}
	for k := range d.whenErrs {
		out = append(out, problem{Ref: k.rule, Severity: "warning", Field: "spec.when",
			Message: clip("when fails on some entities, which this rule leaves alone: "+k.why, maxMessageOut)})
	}
	for _, ref := range d.capped {
		out = append(out, problem{Ref: ref, Severity: "warning",
			Message: fmt.Sprintf("the rules fill in more than %d fields of this entity; the first %d are filled in, the rest are not", maxFills, maxFills)})
	}
	slices.SortFunc(out, func(a, b problem) int {
		return cmp.Or(strings.Compare(a.Ref, b.Ref), strings.Compare(a.Field, b.Field), strings.Compare(a.Severity, b.Severity), strings.Compare(a.Message, b.Message))
	})
	return out[:min(len(out), maxProblems)]
}

func clip(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n-1]) + "…"
	}
	return s
}
