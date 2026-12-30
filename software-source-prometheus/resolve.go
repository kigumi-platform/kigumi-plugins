package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/catalog"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/entitymatch"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/entitytemplate"
)

// annotationPrefix and the plugin's name are the annotation with the labels
// of an entity its rule does not fit (kigumi's entity.yml).
const annotationPrefix = "kigumi/labels."

// refRE is a full entity ref, kind:namespace/name.
var refRE = regexp.MustCompile(`^[a-z][a-z0-9.]*:[a-z0-9][a-z0-9._-]*/[a-z0-9][a-z0-9._-]*$`)

type label struct{ name, value string }

// target is which series are an entity's, by its rule.
type target struct {
	server  *promServer
	queries []*query
	labels  []label // sorted by name
	limits  []limit
}

// How looking up a target went; also the metric's results.
const (
	found     = "found"
	missing   = "missing"   // no series it can show
	unmatched = "unmatched" // the rule gives no labels: a field without a value, a server that is not configured, or an annotation that can't be used
)

// entityOf reads an entity as its rule does.
func entityOf(full json.RawMessage) (*entitytemplate.Entity, error) {
	e := &entitytemplate.Entity{}
	if err := json.Unmarshal(full, e); err != nil {
		return nil, err
	}
	return e, nil
}

// ruleFor is the first rule that selects the entity, nil for none. The
// catalog is asked, as the plugin, what the entity itself does not say.
func (s *server) ruleFor(ctx context.Context, st *settings, full json.RawMessage) (*rule, error) {
	e, err := entitymatch.FromJSON(full)
	if err != nil {
		return nil, err
	}
	for i := range st.rules {
		ok, err := s.catalog().Selects(ctx, st.rules[i].match, e)
		if err != nil {
			return nil, err
		}
		if ok {
			return &st.rules[i], nil
		}
	}
	return nil, nil
}

// annotated are the labels an annotation gives: name=value pairs with
// commas between.
func annotated(s string) (map[string]string, error) {
	out := map[string]string{}
	for _, pair := range strings.Split(s, ",") {
		name, value, ok := strings.Cut(strings.TrimSpace(pair), "=")
		if name, value = strings.TrimSpace(name), strings.TrimSpace(value); !ok || !labelRE.MatchString(name) || value == "" {
			return nil, errors.New("Write the labels as name=value, with commas between, such as service=legacy-receipts.")
		}
		out[name] = value
	}
	if len(out) > maxLabels {
		return nil, fmt.Errorf("At most %d labels can be given.", maxLabels)
	}
	return out, nil
}

// target is what r makes of e. Without one, why is what to do about it.
func (s *server) target(st *settings, r *rule, e *entitytemplate.Entity) (t *target, why string) {
	t = &target{queries: r.queries}
	if r.server == nil {
		t.server = st.servers[st.order[0]]
	} else {
		id, _ := r.server.Expand(e, nil)
		t.server = st.servers[id]
	}
	if t.server == nil {
		return nil, "No Prometheus is set up for this entity. Ask your platform team."
	}
	labels := map[string]string{}
	if a := strings.TrimSpace(e.Metadata.Annotations[annotationPrefix+s.name]); a != "" {
		var err error
		if labels, err = annotated(a); err != nil {
			return nil, err.Error()
		}
		for name := range labels {
			if r.limits[name] != nil {
				return nil, "The label " + name + " can't be set here. Ask your platform team."
			}
		}
	}
	for name, tmpl := range r.labels {
		if labels[name] != "" {
			continue
		}
		v, ok := tmpl.Expand(e, nil)
		if !ok || v == "" {
			return nil, "A field that finds its metrics is empty: " + strings.Join(tmpl.Fields(), ", ") + "."
		}
		labels[name] = v
	}
	for _, name := range slices.Sorted(maps.Keys(labels)) {
		t.labels = append(t.labels, label{name, labels[name]})
	}
	for _, name := range slices.Sorted(maps.Keys(r.limits)) {
		l := limit{label: name}
		for _, tmpl := range r.limits[name] {
			if v, ok := tmpl.Expand(e, nil); ok && v != "" {
				// A * the entity brings is no pattern: only the rule's own is.
				own := strings.Count(tmpl.String(), "*")
				if strings.Count(v, "*") == own {
					l.values = append(l.values, limitValue{v, own > 0})
				}
			}
		}
		if len(l.values) == 0 {
			return nil, "A field that finds its metrics is empty: " + strings.Join(r.limits[name][0].Fields(), ", ") + "."
		}
		t.limits = append(t.limits, l)
	}
	return t, ""
}

func (t *target) String() string {
	var out []string
	for _, l := range t.labels {
		out = append(out, l.name+"="+l.value)
	}
	return strings.Join(out, ", ")
}

func isGone(err error) bool { return errors.Is(err, catalog.ErrNotFound) }
