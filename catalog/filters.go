package main

import (
	"fmt"
	"net/url"
	"slices"
	"sort"
	"strings"
)

// listParams are the entity list's filters, in the order of the sidebar.
var listParams = []struct{ name, label string }{
	{"kind", "Kind"},
	{"type", "Type"},
	{"owner", "Owner"},
	{"lifecycle", "Lifecycle"},
	{"tag", "Tag"},
	{"namespace", "Namespace"},
	{"starred", "Starred"},
}

// starredOn is the Starred filter's one value: only the user's starred
// entities. Any other non-empty value is read as it.
const starredOn = "true"

// entityListSchema is the config's entityList in the manifest's
// configSchema: a default per list filter.
var entityListSchema = func() map[string]any {
	props := map[string]any{}
	for _, p := range listParams {
		props[p.name] = map[string]any{"type": "string", "minLength": 1,
			"description": "The " + p.label + " filter's default, used when the list's URL does not set it"}
	}
	return map[string]any{
		"type": "object", "additionalProperties": false,
		"description": "The entity list page",
		"properties": map[string]any{
			"defaults": map[string]any{
				"type": "object", "additionalProperties": false, "properties": props, "default": map[string]any{},
				"description": "The entity list's filters when it opens. One that matches nothing the user may read falls back to All",
			},
		},
	}
}()

// checkListDefaults checks what entityListSchema says, for configs that do
// not come through core.
func checkListDefaults(d map[string]string) error {
	for name, v := range d {
		if !slices.ContainsFunc(listParams, func(p struct{ name, label string }) bool { return p.name == name }) {
			return fmt.Errorf("entityList.defaults: %q is not a list filter (want kind, type, owner, lifecycle, tag, namespace or starred)", name)
		}
		if strings.TrimSpace(v) == "" {
			return fmt.Errorf("entityList.defaults.%s: empty; leave it out for All", name)
		}
	}
	return nil
}

// filterOption is one choice of a sidebar dropdown.
type filterOption struct {
	Value, Label string
	Count        int
	Selected     bool
}

// filterSelect is one sidebar dropdown.
type filterSelect struct {
	Name, Label string
	Options     []filterOption
}

// param is a query parameter carried from one form or link to the next.
type param struct{ Name, Value string }

// listFilter reads the list filters from the query. A filter missing from
// the query takes its configured default (config entityList.defaults), which
// the returned set names; a filter in the query, even empty for All, is the
// user's choice. Namespaces are lowercase. The values are kept as given;
// empty means not filtered.
func listFilter(q url.Values, defaults map[string]string) (f map[string]string, defaulted map[string]bool) {
	f, defaulted = map[string]string{}, map[string]bool{}
	for _, p := range listParams {
		v := strings.TrimSpace(q.Get(p.name))
		if !q.Has(p.name) && defaults[p.name] != "" {
			v = defaults[p.name]
			defaulted[p.name] = true
		}
		if v == "" {
			continue
		}
		switch p.name {
		case "namespace":
			v = strings.ToLower(v)
		case "starred":
			v = starredOn
		}
		f[p.name] = v
	}
	return f, defaulted
}

// queryFilter turns the list filters and search into an index filter. ok is
// false when the owner is not a valid ref, which matches nothing.
func queryFilter(f map[string]string, q string) (Filter, bool) {
	out := Filter{Kind: f["kind"], Type: f["type"], Lifecycle: f["lifecycle"], Tag: f["tag"], Namespace: f["namespace"], Q: q}
	if o := f["owner"]; o != "" {
		ref, err := parseRef(o, "group")
		if err != nil {
			return out, false
		}
		out.Owner = ref
	}
	return out, true
}

// tally counts the entities per value of one dropdown. Values that differ
// only in case are one option when fold is set; the first spelling seen is
// shown.
type tally struct {
	fold   bool
	keys   []string
	opts   map[string]*filterOption
	labels func(value string) string
}

func newTally(fold bool) *tally { return &tally{fold: fold, opts: map[string]*filterOption{}} }

func (t *tally) key(v string) string {
	if t.fold {
		return strings.ToLower(v)
	}
	return v
}

func (t *tally) add(v string) { t.addN(v, 1) }

// addN counts v n times.
func (t *tally) addN(v string, n int) {
	if v == "" {
		return
	}
	k := t.key(v)
	o := t.opts[k]
	if o == nil {
		o = &filterOption{Value: v, Label: v}
		if t.labels != nil {
			o.Label = t.labels(v)
		}
		t.opts[k] = o
		t.keys = append(t.keys, k)
	}
	o.Count += n
}

// options returns the options sorted by label, with selected marked. A
// selected value no entity has is still listed, with a count of 0, so the
// dropdown shows what the list is filtered by.
func (t *tally) options(selected string) []filterOption {
	if selected != "" {
		k := t.key(selected)
		if t.opts[k] == nil {
			t.add(selected)
			t.opts[k].Count = 0
		}
		t.opts[k].Selected = true
	}
	out := make([]filterOption, 0, len(t.keys))
	for _, k := range t.keys {
		out = append(out, *t.opts[k])
	}
	sort.SliceStable(out, func(i, j int) bool {
		a, b := strings.ToLower(out[i].Label), strings.ToLower(out[j].Label)
		if a != b {
			return a < b
		}
		return out[i].Value < out[j].Value
	})
	return out
}

// listFilters builds the sidebar dropdowns. Options and counts come from the
// entities rs says the user may read, narrowed by the kind filter except
// for Kind itself. Owners are counted as redact leaves them, so an owner
// the user may not read is never offered. A dropdown other than Kind with no
// options is left out, and so is Namespace while every readable entity is in
// one namespace.
//
// A default (named in defaulted) that is not among its dropdown's options
// falls back to All: it is removed from f, so the list is not filtered by it
// either. The kind is settled first, since it narrows the other dropdowns.
// Entities the user may only find count only in what finds them: kind,
// namespace, name and owner. starred are the user's stars, by ref; Starred
// counts those they may read, and is left out when there are none.
func listFilters(x *index, rs *readSet, starred map[string]bool, f map[string]string, defaulted map[string]bool) []filterSelect {
	c := x.columns()
	kinds, namespaces := newCounter(c.kind), newCounter(c.namespace)
	for i := range int32(len(x.entities)) {
		if rs.canAt(i) || rs.findsAt(i) {
			kinds.add(i)
			namespaces.add(i)
		}
	}
	kind := x.filterKind(f["kind"])
	number := c.kind.number(kind)
	if defaulted["kind"] && (number < 0 || kinds.n[number] == 0) {
		delete(f, "kind")
		kind = ""
	}
	types, owners, lifecycles, tags, inKind := newCounter(c.typ), newCounter(c.owner), newCounter(c.lifecycle), newCounter(c.tag), newCounter(c.namespace)
	for i := range int32(len(x.entities)) {
		if kind != "" && !c.kind.is(i, number) {
			continue
		}
		switch {
		case rs.canAt(i):
			types.add(i)
			lifecycles.add(i)
			tags.add(i)
		case !rs.findsAt(i):
			continue
		}
		inKind.add(i)
		owners.add(i)
	}
	tallies := map[string]*tally{
		"kind": newTally(true), "type": newTally(true), "owner": newTally(false),
		"lifecycle": newTally(true), "tag": newTally(false), "namespace": newTally(false), "starred": newTally(false),
	}
	tallies["kind"].labels = x.kindLabel
	tallies["starred"].labels = func(string) string { return "Starred" }
	tallies["owner"].labels = func(ref string) string {
		if t := x.get(ref); t != nil && rs.can(t) && t.Metadata.Title != "" {
			return t.Metadata.Title
		}
		return ref[strings.LastIndex(ref, "/")+1:]
	}
	kinds.into(tallies["kind"], nil)
	types.into(tallies["type"], nil)
	lifecycles.into(tallies["lifecycle"], nil)
	tags.into(tallies["tag"], nil)
	inKind.into(tallies["namespace"], nil)
	owners.into(tallies["owner"], func(ref string) bool { // as redact leaves them
		t := x.get(ref)
		return t != nil && !rs.can(t)
	})
	for ref := range starred {
		if e := x.get(ref); e != nil && rs.can(e) && (kind == "" || e.KindRef() == kind) {
			tallies["starred"].add(starredOn)
		}
	}
	// The kind is matched as a kind ref and the owner as a full ref; select
	// the option each expands to.
	selected := func(name string) string {
		if name == "kind" {
			return kind
		}
		if name == "owner" && f["owner"] != "" {
			if ref, err := parseRef(f["owner"], "group"); err == nil {
				return ref
			}
		}
		return f[name]
	}
	for name := range defaulted {
		if t := tallies[name]; name != "kind" && f[name] != "" && t.opts[t.key(selected(name))] == nil {
			delete(f, name)
		}
	}
	var out []filterSelect
	for _, p := range listParams {
		opts := tallies[p.name].options(selected(p.name))
		if p.name != "kind" && len(opts) == 0 {
			continue
		}
		if p.name == "namespace" && len(namespaces.order) < 2 && f["namespace"] == "" {
			continue
		}
		out = append(out, filterSelect{Name: p.name, Label: p.label, Options: opts})
	}
	return out
}

// activeFilters returns the filters set, in sidebar order.
func activeFilters(f map[string]string) []param {
	var out []param
	for _, p := range listParams {
		if v := f[p.name]; v != "" {
			out = append(out, param{p.name, v})
		}
	}
	return out
}

// carriedFilters returns what a link or form must carry to keep the list as
// it is: the filters set, and an empty value (All) for each filter with a
// default that is not set, which the list would otherwise apply again.
func carriedFilters(f, defaults map[string]string) []param {
	var out []param
	for _, p := range listParams {
		if v := f[p.name]; v != "" {
			out = append(out, param{p.name, v})
		} else if defaults[p.name] != "" {
			out = append(out, param{p.name, ""})
		}
	}
	return out
}
