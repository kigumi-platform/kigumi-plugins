package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strings"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/entitytemplate"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/workflowfields"
	catalogspec "kigumi.sadman.xyz/kigumi/spec/catalog"
)

// Labels are entitytemplate templates of an entity's fields, such as
// "{name}" or "{namespace}/{name}", which may also name values.<field>, what
// the form gave a field, and entities.<field>.<path>, a field of the entity
// an entity field holds, as the user sees it. Dagu lowercases label values.

const maxLabelValue = 255

// labelsAnnotationRE is what labelsAnnotation may be: kigumi's own
// kigumi/labels.<name>, which the catalog's entity schema documents, or a
// key outside kigumi/, such as an organisation's own.
var labelsAnnotationRE = regexp.MustCompile(`^(kigumi/labels\.[a-z0-9-]+|([a-z0-9]([a-z0-9.-]*[a-z0-9])?/)?[a-zA-Z0-9]([a-zA-Z0-9._-]{0,61}[a-zA-Z0-9])?)$`)

// Dagu's rule for label values, which it lowercases. Anything else, a comma
// or a glob character among them, would change the filter.
var labelValueRE = regexp.MustCompile(`^[a-z0-9][a-z0-9_./-]*$`)

type label struct {
	key  string
	tmpl *entitytemplate.Template
}

// entity is a catalog entity, what the templates read of it, and the values
// of the run being started.
type entity struct {
	entitytemplate.Entity

	values map[string]string // of the run being started
	// entities are the run's entity fields' entities as the user starting it
	// sees them, by field name, for entities.<field>.<path>.
	entities map[string]*entitytemplate.Entity
}

// ownLabels reads the labels the Workflow itself asks for, spec.labels.
func (e *entity) ownLabels() ([]label, error) {
	raw, ok := e.Spec["labels"]
	if !ok {
		return nil, nil
	}
	templates, ok := raw.(map[string]any)
	if !ok {
		return nil, errors.New("spec.labels: a map of label key to template is required")
	}
	if len(templates) > maxLabels {
		return nil, fmt.Errorf("spec.labels: at most %d", maxLabels)
	}
	var out []label
	for key, t := range templates {
		tmpl, ok := t.(string)
		if !ok {
			return nil, fmt.Errorf("spec.labels.%s: a template is required", key)
		}
		l, err := readLabel(key, tmpl, entitytemplate.Values, entitytemplate.Entities)
		if err != nil {
			return nil, fmt.Errorf("spec.labels: %v", err)
		}
		out = append(out, l)
	}
	return out, nil
}

// readLabel checks a label key and reads its template, which may name the
// groups of fields too, such as entitytemplate.Values and Entities.
func readLabel(key, tmpl string, groups ...string) (label, error) {
	if !labelKeyRE.MatchString(key) {
		return label{}, fmt.Errorf("%q is not a Dagu label key (lowercase letters, digits, '_', '.', '-', at most 63 characters)", key)
	}
	if key == startedByLabel || key == workflowLabel || key == entityLabel {
		return label{}, fmt.Errorf("%s is set by the plugin", key)
	}
	t, err := entitytemplate.Parse(tmpl, groups...)
	if err != nil {
		return label{}, fmt.Errorf("%s: %v", key, err)
	}
	return label{key, t}, nil
}

// runLabels is the labels a run of e gets: stamped, the key=value pairs
// of the entities it was started for (stampLabels), then the Workflow's
// own, then the configured ones, each replacing those before with the same
// key. A label with a field e does not have is left out and replaces
// nothing. tied says a configured label is among them, what the Runs tab
// of the workflows plugin can find the run by.
func runLabels(stamped []string, configured []label, e *entity) (labels []string, tied bool, err error) {
	own, err := e.ownLabels()
	if err != nil {
		return nil, false, err
	}
	byKey := map[string]string{}
	for _, pair := range stamped {
		k, v, _ := strings.Cut(pair, "=")
		byKey[k] = v
	}
	read := func(ls []label) (bool, error) {
		sel, ok, err := selector(ls, e)
		if !ok {
			return false, err
		}
		for _, pair := range strings.Split(sel, ",") {
			k, v, _ := strings.Cut(pair, "=")
			byKey[k] = v
		}
		return true, nil
	}
	if _, err := read(own); err != nil {
		return nil, false, err
	}
	if tied, err = read(configured); err != nil {
		return nil, false, err
	}
	for k, v := range byKey {
		labels = append(labels, k+"="+v)
	}
	sort.Strings(labels)
	return labels, tied, nil
}

// refProblem says why a label's template can never be a Dagu label value: it
// takes a field that holds an entity ref (kind:namespace/name), whose ':'
// Dagu refuses, with no pipe that takes a part of it, such as |name. Which
// fields hold refs the kinds' schemas say: the Workflow's own (spec.owner),
// an entity field's value ({values.X}) and its entity's ({entities.X...}).
// kinds are the kinds of the entity the template reads, lowercase, nil for
// any: a Workflow's labels read the Workflow, entityLabels the entities of
// match. fields are the Workflow's entity fields, nil when not known, as for
// the configured labels: then values and entities are not checked. "" is
// none.
func refProblem(t *entitytemplate.Template, kinds []string, fields map[string]workflowfields.Field) string {
	for _, f := range t.Fields() {
		sample, ok := refSample(f, kinds, fields)
		if !ok {
			continue
		}
		v, _ := t.ExpandWith(func(g string) string {
			if g == f {
				return sample
			}
			return "x"
		})
		if !labelValueRE.MatchString(strings.ToLower(v)) {
			return fmt.Sprintf("{%s} holds an entity ref, such as %s, and Dagu labels take no ':'; take a part of it with a pipe, such as {%s|name}", f, sample, f)
		}
	}
	return ""
}

// refSample is a ref the field f of a label's template may hold, such as
// system:default/x, and ok is false for a field that holds no ref.
func refSample(f string, kinds []string, fields map[string]workflowfields.Field) (string, bool) {
	if key, ok := strings.CutPrefix(f, entitytemplate.Values+"."); ok {
		if x, ok := fields[key]; ok {
			return strings.ToLower(x.Match.Kinds[0]) + ":default/x", true
		}
		return "", false
	}
	path := f
	if name, of, ok := entitytemplate.EntityField(f); ok {
		x, ok := fields[name]
		if !ok {
			return "", false
		}
		kinds, path = x.Match.Kinds, of
	}
	name, ok := strings.CutPrefix(path, "spec.")
	if !ok {
		return "", false
	}
	for _, rf := range catalogspec.RefFields {
		if rf.Name == name && (kinds == nil || slices.ContainsFunc(kinds, func(k string) bool { return strings.EqualFold(k, rf.Kind) })) {
			return cmp.Or(rf.DefaultKind, "component") + ":default/x", true
		}
	}
	return "", false
}

// selector builds the Dagu label filter for e: key=value for each label,
// comma-separated. A label with a field e does not have is left out; with
// none left, ok is false and nothing must be asked, never every run. A
// value Dagu would not take as a label is an error.
func selector(labels []label, e *entity) (sel string, ok bool, err error) {
	var pairs []string
	for _, l := range labels {
		pair, ok, err := l.pair(e)
		if err != nil {
			return "", false, err
		}
		if ok {
			pairs = append(pairs, pair)
		}
	}
	return strings.Join(pairs, ","), len(pairs) > 0, nil
}

// pair is l for e, key=value; ok is false when e has not the field it
// takes, and a value Dagu would not take as a label is an error.
func (l label) pair(e *entity) (pair string, ok bool, err error) {
	v, ok := l.tmpl.ExpandRun(&e.Entity, e.values, e.entities)
	if !ok {
		return "", false, nil
	}
	v = strings.ToLower(v)
	if len(v) > maxLabelValue || !labelValueRE.MatchString(v) {
		return "", false, fmt.Errorf("label %s: %q is not a Dagu label value (letters, digits, '_', '.', '/', '-')", l.key, v)
	}
	return l.key + "=" + v, true, nil
}

// findPairs is how the runs of e, not a Workflow, are found, as key=value
// pairs: its kind's labels (findLabels), each as e's labels annotation
// (labelsAnnotation) gives it when it names the key, for an entity the
// rule does not fit. A label with a field e does not have is left out,
// unless the annotation gives it; with none left, ok is false. The same
// pairs find its runs and are given to the runs started for it.
func (c *config) findPairs(e *entity) (pairs []string, ok bool, err error) {
	labels := c.findLabels(e.Kind)
	over, err := c.overrides(e)
	if err != nil {
		return nil, false, err
	}
	for _, l := range labels {
		if v, ok := over[l.key]; ok {
			pairs = append(pairs, l.key+"="+v)
			continue
		}
		pair, ok, err := l.pair(e)
		if err != nil {
			return nil, false, err
		}
		if ok {
			pairs = append(pairs, pair)
		}
	}
	return pairs, len(pairs) > 0, nil
}

// overrides is what e's labels annotation gives, by key: comma-separated
// key=value pairs, each key one of the labels e's runs are found by, as
// the rule for its kind would not otherwise change. None is nil. A pair
// that is not one, a key the rule has not, and a value Dagu would not take
// is an error, which the validator reports where the entity is checked in.
func (c *config) overrides(e *entity) (map[string]string, error) {
	v, ok := e.Metadata.Annotations[c.labelsAnnotation]
	if !ok {
		return nil, nil
	}
	path := "metadata.annotations." + c.labelsAnnotation
	labels := c.findLabels(e.Kind)
	out := map[string]string{}
	for _, pair := range strings.Split(v, ",") {
		k, val, ok := strings.Cut(pair, "=")
		k, val = strings.TrimSpace(k), strings.ToLower(strings.TrimSpace(val))
		switch {
		case !ok:
			return nil, fmt.Errorf("%s: %q is not key=value", path, strings.TrimSpace(pair))
		case !slices.ContainsFunc(labels, func(l label) bool { return l.key == k }):
			return nil, fmt.Errorf("%s: %q is not a label the runs of a %s are found by (%s)", path, k, strings.ToLower(e.Kind), labelKeys(labels))
		case len(val) > maxLabelValue || !labelValueRE.MatchString(val):
			return nil, fmt.Errorf("%s: %s: %q is not a Dagu label value (letters, digits, '_', '.', '/', '-')", path, k, val)
		}
		if _, dup := out[k]; dup {
			return nil, fmt.Errorf("%s: %s is given twice", path, k)
		}
		out[k] = val
	}
	return out, nil
}

// labelKeys lists the keys of labels, for a message.
func labelKeys(labels []label) string {
	keys := make([]string, len(labels))
	for i, l := range labels {
		keys[i] = l.key
	}
	return strings.Join(keys, ", ")
}

// stampLabels is the key=value pairs a run started for t gets, so it shows
// wherever its runs are looked for: t's own (findPairs), when match selects
// it, then, for an instance, those of what it is an instance of
// (spec.instanceOf), read as the user, under t's. One the user cannot read
// gives none. A Workflow, whose runs are its DAG's, gives none.
func (s *server) stampLabels(ctx context.Context, c *call, t *target) ([]string, error) {
	if t == nil || strings.EqualFold(t.e.Kind, "workflow") {
		return nil, nil
	}
	var out []string
	if ref, _ := t.e.Spec["instanceOf"].(string); ref != "" {
		if of, _, err := s.readTarget(ctx, c, ref); err == nil && s.selects(ctx, &c.cfg.match, of.e) {
			if pairs, ok, err := c.cfg.findPairs(of.e); err == nil && ok {
				out = append(out, pairs...)
			}
		}
	}
	if !s.selects(ctx, &c.cfg.match, t.e) {
		return out, nil
	}
	pairs, _, err := c.cfg.findPairs(t.e)
	if err != nil {
		return nil, err
	}
	return append(out, pairs...), nil // runLabels: the later of a key wins
}
