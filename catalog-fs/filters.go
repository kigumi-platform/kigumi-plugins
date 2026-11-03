package main

import (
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

// listFilter reads the list filters from the query. Namespaces are lowercase.
// The values are kept as given; empty means not filtered.
func listFilter(q url.Values) map[string]string {
	f := map[string]string{}
	for _, p := range listParams {
		if v := strings.TrimSpace(q.Get(p.name)); v != "" {
			if p.name == "namespace" {
				v = strings.ToLower(v)
			}
			f[p.name] = v
		}
	}
	return f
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

func (t *tally) add(v string) {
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
	o.Count++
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
// entities the user may read (readable), narrowed by the kind filter except
// for Kind itself. Owners are read from the redacted entities, so an owner
// the user may not read is never offered. A dropdown other than Kind with no
// options is left out, and so is Namespace while every readable entity is in
// one namespace.
func listFilters(x *index, rs *readSet, readable []*Entity, f map[string]string) []filterSelect {
	tallies := map[string]*tally{
		"kind": newTally(true), "type": newTally(true), "owner": newTally(false),
		"lifecycle": newTally(true), "tag": newTally(false), "namespace": newTally(false),
	}
	tallies["owner"].labels = func(ref string) string {
		if t := x.get(ref); t != nil && rs.can(t) && t.Metadata.Title != "" {
			return t.Metadata.Title
		}
		return ref[strings.LastIndex(ref, "/")+1:]
	}
	namespaces := map[string]bool{}
	for _, e := range readable {
		namespaces[e.Metadata.Namespace] = true
		tallies["kind"].add(e.Kind)
		if f["kind"] != "" && !strings.EqualFold(e.Kind, f["kind"]) {
			continue
		}
		tallies["type"].add(specString(e, "type"))
		tallies["lifecycle"].add(specString(e, "lifecycle"))
		tallies["namespace"].add(e.Metadata.Namespace)
		var tags []string
		for _, tag := range e.Metadata.Tags {
			if !slices.Contains(tags, tag) {
				tags = append(tags, tag)
				tallies["tag"].add(tag)
			}
		}
		for _, rel := range rs.redact(x, e).Relations {
			if rel.Type == "ownedBy" {
				tallies["owner"].add(rel.TargetRef)
			}
		}
	}
	// The owner is matched as a full ref; select the option it expands to.
	selected := func(name string) string {
		if name == "owner" && f["owner"] != "" {
			if ref, err := parseRef(f["owner"], "group"); err == nil {
				return ref
			}
		}
		return f[name]
	}
	var out []filterSelect
	for _, p := range listParams {
		opts := tallies[p.name].options(selected(p.name))
		if p.name != "kind" && len(opts) == 0 {
			continue
		}
		if p.name == "namespace" && len(namespaces) < 2 && f["namespace"] == "" {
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
