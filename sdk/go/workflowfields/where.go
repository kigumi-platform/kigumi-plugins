package workflowfields

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/entitymatch"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/entitytemplate"
)

// A field's where selector (spec.fields.<name>.where) is an entity selector whose
// strings are templates, filled in for each run: from the entity the run is
// for and from what the form gave the other fields. The field takes an
// entity that its entity selector and the filled where both select, so the
// two are merged into one selector, which Selector builds and which the
// picker, the lookup and the engine all use, so they never disagree.

// Target is what Selector names in waitingOn when the run has no entity and
// the where needs one. A target that lacks a field the where needs is
// Target followed by the field, such as "<target>.spec.system". Angle
// brackets are not in a form field's name, so no field is mistaken for it.
const Target = "<target>"

// IsTarget says whether an entry of waitingOn is about the run's entity, not
// a form field.
func IsTarget(waitingOn string) bool { return strings.HasPrefix(waitingOn, Target) }

// whereLists are the selector's lists of text that where may have, by
// their name in the selector, and where each is in a Match. The other fields
// of where are labels, annotations, fields and relations.
var whereLists = map[string]func(*entitymatch.Match) *[]string{
	"types":        func(m *entitymatch.Match) *[]string { return &m.Types },
	"lifecycles":   func(m *entitymatch.Match) *[]string { return &m.Lifecycles },
	"namespaces":   func(m *entitymatch.Match) *[]string { return &m.Namespaces },
	"names":        func(m *entitymatch.Match) *[]string { return &m.Names },
	"tags":         func(m *entitymatch.Match) *[]string { return &m.Tags },
	"owners":       func(m *entitymatch.Match) *[]string { return &m.Owners },
	"systems":      func(m *entitymatch.Match) *[]string { return &m.Systems },
	"environments": func(m *entitymatch.Match) *[]string { return &m.Environments },
	"within":       func(m *entitymatch.Match) *[]string { return &m.Within },
}

var whereMaps = map[string]func(*entitymatch.Match) *map[string]string{
	"labels":      func(m *entitymatch.Match) *map[string]string { return &m.Labels },
	"annotations": func(m *entitymatch.Match) *map[string]string { return &m.Annotations },
	"fields":      func(m *entitymatch.Match) *map[string]string { return &m.Fields },
}

// whereExcluded are the selector's fields where may not have: the ones
// that say nothing about a run (kinds and tiers are the field's own to fix,
// problems and groupDepth are the catalog's) or that nest (not, filter).
var whereExcluded = []string{"kinds", "tiers", "problems", "groupDepth", "not", "filter"}

// Where is a field's where selector, parsed.
type Where struct {
	lists     map[string][]*entitytemplate.Template
	maps      map[string]map[string]*entitytemplate.Template
	relations []whereRelation
}

type whereRelation struct {
	typ     string
	targets []*entitytemplate.Template
}

// parseWhere reads raw, the where of a field whose entity selector is
// entity (as its raw fields), or an error that says what is wrong.
func parseWhere(raw map[string]json.RawMessage, entity map[string]json.RawMessage) (*Where, error) {
	n := &Where{lists: map[string][]*entitytemplate.Template{}, maps: map[string]map[string]*entitytemplate.Template{}}
	for _, key := range slices.Sorted(maps.Keys(raw)) {
		_, isList := whereLists[key]
		_, isMap := whereMaps[key]
		switch {
		case slices.Contains(whereExcluded, key):
			return nil, fmt.Errorf("where.%s: not allowed, where has no %s", key, strings.Join(whereExcluded, ", "))
		case !isList && !isMap && key != "relations":
			return nil, fmt.Errorf("where.%s: not a field of where", key)
		case key != "relations" && entity[key] != nil && string(entity[key]) != "null":
			return nil, fmt.Errorf("where.%s: entity has %s too; where may not repeat it, so the two never contradict each other (relations alone may be in both)", key, key)
		}
		var err error
		switch {
		case isList:
			var in []string
			if err = json.Unmarshal(raw[key], &in); err == nil {
				n.lists[key], err = parseTemplates(in)
			}
		case isMap:
			var in map[string]string
			if err = json.Unmarshal(raw[key], &in); err == nil {
				n.maps[key] = map[string]*entitytemplate.Template{}
				if len(in) > maxWhere {
					err = fmt.Errorf("at most %d", maxWhere)
				}
				for _, k := range slices.Sorted(maps.Keys(in)) {
					if err != nil {
						break
					}
					var ts []*entitytemplate.Template
					if ts, err = parseTemplates([]string{in[k]}); err == nil {
						n.maps[key][k] = ts[0]
					} else {
						err = fmt.Errorf("%s: %v", k, err)
					}
				}
			}
		default:
			var in []struct {
				Type    string   `json:"type"`
				Targets []string `json:"targets"`
			}
			if err = json.Unmarshal(raw[key], &in); err == nil && len(in) > maxWhere {
				err = fmt.Errorf("at most %d", maxWhere)
			}
			for i, r := range in {
				if err != nil {
					break
				}
				if r.Type == "" || len(r.Targets) == 0 {
					err = fmt.Errorf("[%d]: type and targets are required", i)
					break
				}
				var ts []*entitytemplate.Template
				if ts, err = parseTemplates(r.Targets); err != nil {
					err = fmt.Errorf("[%d].targets: %v", i, err)
					break
				}
				n.relations = append(n.relations, whereRelation{r.Type, ts})
			}
		}
		if err != nil {
			return nil, fmt.Errorf("where.%s: %v", key, err)
		}
	}
	return n, nil
}

// maxWhere is how many items a list of where, and how many pairs a mapping
// of it, may have, as in an entity selector.
const maxWhere = 50

func parseTemplates(in []string) ([]*entitytemplate.Template, error) {
	if len(in) > maxWhere {
		return nil, fmt.Errorf("at most %d items", maxWhere)
	}
	out := make([]*entitytemplate.Template, len(in))
	for i, s := range in {
		t, err := entitytemplate.Parse(s, entitytemplate.Values, entitytemplate.Entities)
		if err != nil {
			return nil, fmt.Errorf("%q: %v", s, err)
		}
		out[i] = t
	}
	return out, nil
}

// templates are all of n's, in no particular order.
func (n *Where) templates() []*entitytemplate.Template {
	var out []*entitytemplate.Template
	for _, ts := range n.lists {
		out = append(out, ts...)
	}
	for _, m := range n.maps {
		for _, t := range m {
			out = append(out, t)
		}
	}
	for _, r := range n.relations {
		out = append(out, r.targets...)
	}
	return out
}

// DependsOn is the names of the form fields whose values the where uses
// ({values.X}) or whose entities it reads ({entities.X.spec.system}),
// sorted, each once, whether or not they are entity fields.
func (f Field) DependsOn() []string {
	out := f.Reads()
	if f.Where == nil {
		return nil
	}
	for _, t := range f.Where.templates() {
		for _, name := range t.Fields() {
			if key, ok := strings.CutPrefix(name, entitytemplate.Values+"."); ok && !slices.Contains(out, key) {
				out = append(out, key)
			}
		}
	}
	slices.Sort(out)
	return out
}

// Reads is the names of the entity fields whose entities the where reads
// ({entities.X.spec.system}), sorted, each once: Selector needs each one's
// entity as the person sees it.
func (f Field) Reads() []string {
	if f.Where == nil {
		return nil
	}
	var out []string
	for _, t := range f.Where.templates() {
		for _, name := range t.Fields() {
			if field, _, ok := entitytemplate.EntityField(name); ok && !slices.Contains(out, field) {
				out = append(out, field)
			}
		}
	}
	slices.Sort(out)
	return out
}

// TargetFields is the fields of the entity the run is for that the where
// selector reads ({spec.system}, {name}), as written without a part, sorted,
// each once: a field with some takes nothing in a run for no entity.
func (f Field) TargetFields() []string {
	if f.Where == nil {
		return nil
	}
	var out []string
	for _, t := range f.Where.templates() {
		for _, name := range t.Fields() {
			if !strings.HasPrefix(name, entitytemplate.Values+".") && !strings.HasPrefix(name, entitytemplate.Entities+".") && !slices.Contains(out, name) {
				out = append(out, name)
			}
		}
	}
	slices.Sort(out)
	return out
}

// Selector is the selector the field takes for a run: its entity selector
// with its where selector filled in, from the entity the run is for (target, nil for
// none), from values, what the form gave the other fields, each entity
// field's as its full refs, comma-separated, and from entities, the entity
// each field of Reads holds, as the person sees it, by field name.
//
// A list item that is nothing but one {values.X}, whose value has commas
// in it (a multiple field's), makes one item of each part, trimmed, empty
// parts left out; any other template is filled in as it is. A template that
// cannot be filled in leaves the field waiting: waitingOn names what it
// needs, the form fields (an empty value, or an entity field's entity not
// among entities, is as good as none), a form field followed by a field
// its entity does not have ("SERVICE.spec.system"), Target when there is no
// entity, or Target followed by a field the entity does not have;
// the selector is then empty and must not be used, as the field takes
// nothing yet. err is a filled selector that is not valid, such as an owner
// that is not a ref: the field takes nothing, and err says why.
func (f Field) Selector(target *entitytemplate.Entity, values map[string]string, entities map[string]*entitytemplate.Entity) (m entitymatch.Match, waitingOn []string, err error) {
	if f.Where == nil {
		return f.Match, nil, nil
	}
	return f.Where.apply(f.Match, func(name string) (string, string) {
		if key, ok := strings.CutPrefix(name, entitytemplate.Values+"."); ok {
			return values[key], key
		}
		if field, of, ok := entitytemplate.EntityField(name); ok {
			if entities[field] == nil {
				return "", field
			}
			return entitytemplate.Get(nil, nil, entities, name), field + "." + of
		}
		t, _ := entitytemplate.Parse("{"+name+"}", entitytemplate.Values)
		v, _ := t.Expand(target, nil)
		if target == nil {
			return v, Target
		}
		return v, Target + "." + name
	})
}

// apply is base with n filled in from get, which answers a field's value
// and, for the case it has none, what the field waits on.
func (n *Where) apply(base entitymatch.Match, get func(field string) (value, waits string)) (entitymatch.Match, []string, error) {
	m, waiting, err := n.fill(base, get)
	if err == nil && len(waiting) == 0 {
		err = m.CheckWithFilter()
	}
	if err != nil || len(waiting) > 0 {
		m = entitymatch.Match{}
	}
	return m, waiting, err
}

// fill is apply without the check of the selector it makes.
func (n *Where) fill(base entitymatch.Match, get func(field string) (value, waits string)) (entitymatch.Match, []string, error) {
	var waiting []string
	expand := func(t *entitytemplate.Template) (string, bool) {
		v, ok := t.ExpandWith(func(name string) string { v, _ := get(name); return v })
		if !ok {
			for _, name := range t.Fields() {
				if v, waits := get(name); v == "" && !slices.Contains(waiting, waits) {
					waiting = append(waiting, waits)
				}
			}
		}
		return v, ok
	}
	// each is the items one list of templates gives.
	each := func(ts []*entitytemplate.Template) []string {
		var out []string
		for _, t := range ts {
			v, ok := expand(t)
			if !ok {
				continue
			}
			if _, sole := t.Sole(); sole && strings.Contains(v, ",") {
				for part := range strings.SplitSeq(v, ",") {
					if part = strings.TrimSpace(part); part != "" {
						out = append(out, part)
					}
				}
				continue
			}
			out = append(out, v)
		}
		return out
	}
	// A list that filled in to nothing, such as owners of an empty value that
	// had commas only, must not select every entity, as an empty one does.
	var nothing error
	m := base
	for _, key := range slices.Sorted(maps.Keys(n.lists)) {
		items := each(n.lists[key])
		if len(items) == 0 && len(n.lists[key]) > 0 && nothing == nil {
			nothing = fmt.Errorf("where.%s filled in to nothing", key)
		}
		*whereLists[key](&m) = items
	}
	for _, key := range slices.Sorted(maps.Keys(n.maps)) {
		filled := map[string]string{}
		for _, k := range slices.Sorted(maps.Keys(n.maps[key])) {
			if v, ok := expand(n.maps[key][k]); ok {
				filled[k] = v
			}
		}
		*whereMaps[key](&m) = filled
	}
	m.Relations = slices.Clone(base.Relations)
	for _, r := range n.relations {
		targets := each(r.targets)
		if len(targets) == 0 && nothing == nil {
			nothing = fmt.Errorf("where.relations %s filled in to nothing", r.typ)
		}
		m.Relations = append(m.Relations, entitymatch.RelationMatch{Type: r.typ, Targets: targets})
	}
	slices.Sort(waiting)
	if len(waiting) > 0 {
		nothing = nil // an item left out for waiting is not one filled in to nothing
	}
	return m, waiting, nothing
}

// sampleSelectors checks that n can give a valid selector at all, at Parse:
// it fills every template with a sample, "x". The target of a relation must
// be a full ref, which what a ref field gives is, so a sample there that is
// not one is made one.
func (n *Where) sampleSelectors(base entitymatch.Match) error {
	m, waiting, err := n.fill(base, func(string) (string, string) { return "x", "" })
	if err != nil {
		return err
	}
	if len(waiting) > 0 {
		return errors.New("cannot be filled in")
	}
	for i, r := range m.Relations {
		for j, t := range r.Targets {
			if t != "me" && t != "my-groups" && !strings.Contains(t, ":") {
				m.Relations[i].Targets[j] = "x:" + t
			}
		}
	}
	return m.CheckWithFilter()
}
