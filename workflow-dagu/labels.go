package main

import (
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
)

// Labels are templates of an entity's fields: literal text with fields in
// braces, such as "{name}" or "{namespace}/{name}". The fields are name,
// namespace, kind (lowercase), spec.<field> (a string), labels.<key>,
// annotations.<key> and values.<field>, what the form gave a field.

const maxLabelValue = 255

var (
	fieldRE = regexp.MustCompile(`^(name|namespace|kind|(spec|labels|annotations|values)\.[A-Za-z0-9][A-Za-z0-9_./-]*)$`)
	// Dagu's rule for label values, which it lowercases. Anything else, a
	// comma or a glob character among them, would change the filter.
	labelValueRE = regexp.MustCompile(`^[a-z0-9][a-z0-9_./-]*$`)
)

type label struct {
	key   string
	parts []part
}

// part is literal text or, with field set, an entity field.
type part struct {
	text  string
	field bool
}

func parseTemplate(t string) ([]part, error) {
	var out []part
	for t != "" {
		i := strings.IndexAny(t, "{}")
		switch {
		case i < 0:
			out = append(out, part{text: t})
			t = ""
		case t[i] == '}':
			return nil, errors.New("'}' without '{'")
		default:
			if i > 0 {
				out = append(out, part{text: t[:i]})
			}
			j := strings.IndexByte(t[i:], '}')
			if j < 0 {
				return nil, errors.New("'{' without '}'")
			}
			f := t[i+1 : i+j]
			if !fieldRE.MatchString(f) {
				return nil, fmt.Errorf("unknown field {%s}: want name, namespace, kind, spec.<field>, labels.<key>, annotations.<key> or values.<field>", f)
			}
			out = append(out, part{text: f, field: true})
			t = t[i+j+1:]
		}
	}
	if len(out) == 0 {
		return nil, errors.New("empty")
	}
	return out, nil
}

// entity is what the templates read of a catalog entity.
type entity struct {
	APIVersion string `json:"apiVersion"`
	Kind       string `json:"kind"`
	Metadata   struct {
		Name        string            `json:"name"`
		Namespace   string            `json:"namespace"`
		Title       string            `json:"title"`
		Labels      map[string]string `json:"labels"`
		Annotations map[string]string `json:"annotations"`
	} `json:"metadata"`
	Spec map[string]any `json:"spec"`

	values map[string]string // of the run being started
}

func (e *entity) field(f string) (string, bool) {
	switch f {
	case "name":
		return e.Metadata.Name, e.Metadata.Name != ""
	case "namespace":
		if e.Metadata.Namespace == "" {
			return "default", true
		}
		return e.Metadata.Namespace, true
	case "kind":
		return strings.ToLower(e.Kind), e.Kind != ""
	}
	group, key, _ := strings.Cut(f, ".")
	var v string
	switch group {
	case "spec":
		v, _ = e.Spec[key].(string)
	case "labels":
		v = e.Metadata.Labels[key]
	case "annotations":
		v = e.Metadata.Annotations[key]
	case "values":
		v = e.values[key]
	}
	return v, v != ""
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
		l, err := readLabel(key, tmpl)
		if err != nil {
			return nil, fmt.Errorf("spec.labels: %v", err)
		}
		out = append(out, l)
	}
	return out, nil
}

// readLabel checks a label key and reads its template.
func readLabel(key, tmpl string) (label, error) {
	if !labelKeyRE.MatchString(key) {
		return label{}, fmt.Errorf("%q is not a Dagu label key (lowercase letters, digits, '_', '.', '-', at most 63 characters)", key)
	}
	if key == startedByLabel {
		return label{}, fmt.Errorf("%s is set by the plugin", key)
	}
	parts, err := parseTemplate(tmpl)
	if err != nil {
		return label{}, fmt.Errorf("%s: %v", key, err)
	}
	return label{key, parts}, nil
}

// runLabels is the labels a run of e gets: the Workflow's own, then the
// configured ones, which replace those with the same key. A configured
// label with a field e does not have is left out and replaces nothing.
// tied says a configured label is among them, what catalog-dagu can find
// the run by.
func runLabels(configured []label, e *entity) (labels []string, tied bool, err error) {
	own, err := e.ownLabels()
	if err != nil {
		return nil, false, err
	}
	byKey := map[string]string{}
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

// selector builds the Dagu label filter for e: key=value for each label,
// comma-separated. A label with a field e does not have is left out; with
// none left, ok is false and nothing must be asked, never every run. A
// value Dagu would not take as a label is an error.
func selector(labels []label, e *entity) (sel string, ok bool, err error) {
	var pairs []string
	for _, l := range labels {
		var b strings.Builder
		missing := false
		for _, p := range l.parts {
			if !p.field {
				b.WriteString(p.text)
				continue
			}
			v, ok := e.field(p.text)
			if !ok {
				missing = true
				break
			}
			b.WriteString(v)
		}
		if missing {
			continue
		}
		v := strings.ToLower(b.String())
		if len(v) > maxLabelValue || !labelValueRE.MatchString(v) {
			return "", false, fmt.Errorf("label %s: %q is not a Dagu label value (letters, digits, '_', '.', '/', '-')", l.key, v)
		}
		pairs = append(pairs, l.key+"="+v)
	}
	return strings.Join(pairs, ","), len(pairs) > 0, nil
}
