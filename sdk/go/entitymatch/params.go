package entitymatch

import (
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strconv"
	"strings"
)

// Query-string form of a match, for the catalog's list and the pickers:
// the singular name of each list field (kind, type, lifecycle, tier,
// namespace, name, tag, owner, system, environment, within), where a comma
// separates values of which any may hold and the parameter may be
// repeated to add more; label=key=pattern, annotation=key=pattern and
// field=path=pattern, repeated for each pair; relation=type:target,
// repeated for each relation, with a comma between its targets; problems
// and group-depth, the match's groupDepth. A match's not and filter have no
// query form: they are for a request's body. A filter in particular is CEL that
// the catalog runs, and a query string is what a page or a link can put
// together, so no parameter may carry one.
var listParams = []struct {
	param string
	field func(*Match) *[]string
}{
	{"kind", func(m *Match) *[]string { return &m.Kinds }},
	{"type", func(m *Match) *[]string { return &m.Types }},
	{"lifecycle", func(m *Match) *[]string { return &m.Lifecycles }},
	{"tier", func(m *Match) *[]string { return &m.Tiers }},
	{"namespace", func(m *Match) *[]string { return &m.Namespaces }},
	{"name", func(m *Match) *[]string { return &m.Names }},
	{"tag", func(m *Match) *[]string { return &m.Tags }},
	{"owner", func(m *Match) *[]string { return &m.Owners }},
	{"system", func(m *Match) *[]string { return &m.Systems }},
	{"environment", func(m *Match) *[]string { return &m.Environments }},
	{"within", func(m *Match) *[]string { return &m.Within }},
}

var pairParams = []struct {
	param string
	field func(*Match) *map[string]string
}{
	{"label", func(m *Match) *map[string]string { return &m.Labels }},
	{"annotation", func(m *Match) *map[string]string { return &m.Annotations }},
	{"field", func(m *Match) *map[string]string { return &m.Fields }},
}

// FromParams reads the query-string form of a match. Parameters it does not
// know are left alone, for the caller's own. It does not check the match:
// call Check.
func FromParams(q url.Values) (Match, error) {
	var m Match
	for _, p := range listParams {
		for _, v := range q[p.param] {
			for item := range strings.SplitSeq(v, ",") {
				if item = strings.TrimSpace(item); item != "" {
					f := p.field(&m)
					*f = append(*f, item)
				}
			}
		}
	}
	for _, p := range pairParams {
		for _, v := range q[p.param] {
			k, pattern, ok := strings.Cut(v, "=")
			if !ok || k == "" || pattern == "" {
				return Match{}, fmt.Errorf("%s: %q is not key=pattern", p.param, v)
			}
			f := p.field(&m)
			if _, dup := (*f)[k]; dup {
				return Match{}, fmt.Errorf("%s: %q is given twice", p.param, k)
			}
			if *f == nil {
				*f = map[string]string{}
			}
			(*f)[k] = pattern
		}
	}
	for _, v := range q["relation"] {
		typ, targets, ok := strings.Cut(v, ":")
		if !ok || typ == "" {
			return Match{}, fmt.Errorf("relation: %q is not type:target", v)
		}
		r := RelationMatch{Type: typ}
		for t := range strings.SplitSeq(targets, ",") {
			if t = strings.TrimSpace(t); t != "" {
				r.Targets = append(r.Targets, t)
			}
		}
		if len(r.Targets) == 0 {
			return Match{}, fmt.Errorf("relation: %q has no target", v)
		}
		m.Relations = append(m.Relations, r)
	}
	if vs := q["problems"]; len(vs) > 0 {
		m.Problems = vs[len(vs)-1]
	}
	if vs := q["group-depth"]; len(vs) > 0 {
		n, err := strconv.Atoi(vs[len(vs)-1])
		if err != nil {
			return Match{}, fmt.Errorf("group-depth: %q is not a number", vs[len(vs)-1])
		}
		m.GroupDepth = n
	}
	return m, nil
}

// Params is the query-string form of m, as FromParams reads it, without
// its not and filter, which have none.
func (m Match) Params() url.Values {
	q := url.Values{}
	for _, p := range listParams {
		if f := *p.field(&m); len(f) > 0 {
			q[p.param] = slices.Clone(f)
		}
	}
	for _, p := range pairParams {
		for _, k := range slices.Sorted(maps.Keys(*p.field(&m))) {
			q.Add(p.param, k+"="+(*p.field(&m))[k])
		}
	}
	for _, r := range m.Relations {
		q.Add("relation", r.Type+":"+strings.Join(r.Targets, ","))
	}
	if m.Problems != "" {
		q.Set("problems", m.Problems)
	}
	if m.GroupDepth != 0 {
		q.Set("group-depth", strconv.Itoa(m.GroupDepth))
	}
	return q
}
