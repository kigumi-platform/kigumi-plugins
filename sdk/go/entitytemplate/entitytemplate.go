// Package entitytemplate fills field templates with a catalog entity's
// fields: literal text with fields in braces, such as "{name}" or
// "{namespace}/{name}". A field that holds an entity ref may be followed by
// a part of it: "{values.SERVICE|name}". Plugins take them in config and in entities, for
// label values, form prefills and the like, so every template a user writes
// has the same fields and the same rules.
//
//	t, err := entitytemplate.Parse("{namespace}/{name}")
//	v, ok := t.Expand(&e, nil) // ok is false when e has no value for a field
package entitytemplate

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/entitymatch"
)

// Field is a field a template may name, as the docs list it.
type Field struct {
	Name  string // as written, <...> for a key the user picks
	Means string
	group string // the group this field's key is in, "" for a field of its own
}

// Values is the group of what a form gave its fields, which only the
// plugins that have a form's values offer: Parse(s, Values).
const Values = "values"

// Fields is every field, in the order the docs list them.
var Fields = []Field{
	{Name: "name", Means: "the entity's name"},
	{Name: "namespace", Means: "its namespace, `default` when it has none"},
	{Name: "kind", Means: "its kind, lowercase, such as `component`"},
	{Name: "spec.<path>", Means: "a string in its spec, with dots into nested maps: `spec.type`, `spec.profile.email`", group: "spec"},
	{Name: "labels.<key>", Means: "a label's value", group: "labels"},
	{Name: "annotations.<key>", Means: "an annotation's value, such as `annotations.kigumi/created-by`", group: "annotations"},
	{Name: "values.<field>", Means: "what the form gave a field, where a template is filled in for a run: workflow-dagu's labels and a Workflow field's `where`", group: Values},
}

// Parts are what may follow a field after "|": a part of the entity ref
// the field holds, in the order the docs list them.
var Parts = []Field{
	{Name: "name", Means: "the ref's name: `receipts` of `component:default/receipts`"},
	{Name: "namespace", Means: "its namespace, `default` when it has none"},
	{Name: "kind", Means: "its kind, lowercase; no value when the ref has none, such as `dev`"},
}

const maxTemplate = 1000

var keyRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_./-]*$`)

// Entity is what templates read of a catalog entity, as catalog.v1 answers
// it. Plugins may embed it in their own type.
type Entity struct {
	APIVersion string `json:"apiVersion"`
	Kind       string `json:"kind"`
	Metadata   struct {
		Name        string            `json:"name"`
		Namespace   string            `json:"namespace"`
		Title       string            `json:"title"`
		Labels      map[string]string `json:"labels"`
		Annotations map[string]string `json:"annotations"`
		Tags        []string          `json:"tags"`
	} `json:"metadata"`
	Spec      map[string]any `json:"spec"`
	Relations []struct {
		Type      string `json:"type"`
		TargetRef string `json:"targetRef"`
	} `json:"relations"`
}

// ForMatch is e as an entity selector looks at it. Its Tier and problems
// are not known here: set them when the selectors may ask.
func (e Entity) ForMatch() entitymatch.Entity {
	m := entitymatch.Entity{
		APIVersion: e.APIVersion, Kind: e.Kind, Namespace: e.Metadata.Namespace, Name: e.Metadata.Name,
		Tags: e.Metadata.Tags, Labels: e.Metadata.Labels, Annotations: e.Metadata.Annotations, Spec: e.Spec,
		Metadata: map[string]any{"name": e.Metadata.Name, "namespace": e.Metadata.Namespace, "title": e.Metadata.Title,
			"labels": asAny(e.Metadata.Labels), "annotations": asAny(e.Metadata.Annotations)},
	}
	m.Type, _ = e.Spec["type"].(string)
	m.Lifecycle, _ = e.Spec["lifecycle"].(string)
	for _, r := range e.Relations {
		m.Relations = append(m.Relations, entitymatch.Relation{Type: r.Type, Target: r.TargetRef})
	}
	return m
}

// Template is a parsed template.
type Template struct {
	src   string
	parts []part
}

// part is literal text or, with field set, a field, and of a field the
// part of the ref it holds to take (Parts), "" for all of it.
type part struct {
	text  string
	field bool
	ref   string
}

// Parse reads a template. A field must be one of Fields; those of a group
// such as Values only when extra names it.
func Parse(s string, extra ...string) (*Template, error) {
	if s == "" {
		return nil, errors.New("empty")
	}
	if len(s) > maxTemplate {
		return nil, fmt.Errorf("longer than %d characters", maxTemplate)
	}
	t := &Template{src: s}
	for rest := s; rest != ""; {
		i := strings.IndexAny(rest, "{}")
		switch {
		case i < 0:
			t.parts = append(t.parts, part{text: rest})
			rest = ""
		case rest[i] == '}':
			return nil, errors.New("'}' without '{'")
		default:
			if i > 0 {
				t.parts = append(t.parts, part{text: rest[:i]})
			}
			j := strings.IndexByte(rest[i:], '}')
			if j < 0 {
				return nil, errors.New("'{' without '}'")
			}
			f, ref, piped := strings.Cut(rest[i+1:i+j], "|")
			if !known(f, extra) {
				return nil, fmt.Errorf("unknown field {%s}: want %s", f, names(extra))
			}
			if piped && !slices.ContainsFunc(Parts, func(p Field) bool { return p.Name == ref }) {
				return nil, fmt.Errorf("unknown part |%s of {%s}: want %s", ref, f, partNames())
			}
			t.parts = append(t.parts, part{text: f, field: true, ref: ref})
			rest = rest[i+j+1:]
		}
	}
	return t, nil
}

func known(f string, extra []string) bool {
	group, key, dotted := strings.Cut(f, ".")
	for _, fd := range Fields {
		if fd.group == Values && !slices.Contains(extra, Values) {
			continue
		}
		if fd.group == "" && !dotted && f == fd.Name || fd.group != "" && dotted && group == fd.group && keyRE.MatchString(key) {
			return true
		}
	}
	return false
}

func names(extra []string) string {
	var out []string
	for _, fd := range Fields {
		if fd.group != Values || slices.Contains(extra, Values) {
			out = append(out, fd.Name)
		}
	}
	return strings.Join(out[:len(out)-1], ", ") + " or " + out[len(out)-1]
}

func partNames() string {
	var out []string
	for _, p := range Parts {
		out = append(out, p.Name)
	}
	return strings.Join(out[:len(out)-1], ", ") + " or " + out[len(out)-1]
}

// String is the template as written.
func (t *Template) String() string { return t.src }

// Expand fills t in from e and values. ok is false when e has no value, or
// an empty one, for a field of t. A nil e has none for any field but those
// of values.
func (t *Template) Expand(e *Entity, values map[string]string) (v string, ok bool) {
	return t.ExpandWith(func(f string) string { return field(e, values, f) })
}

// ExpandWith fills t in with what get answers for each field, as written
// and without a part: "name", "spec.type", "values.region". ok is false when
// get answers "" for a field of t, or a field with a part holds no single
// entity ref with that part.
func (t *Template) ExpandWith(get func(field string) string) (v string, ok bool) {
	var b strings.Builder
	for _, p := range t.parts {
		if !p.field {
			b.WriteString(p.text)
			continue
		}
		s := get(p.text)
		if p.ref != "" {
			s = refPart(s, p.ref)
		}
		if s == "" {
			return "", false
		}
		b.WriteString(s)
	}
	return b.String(), true
}

// Fields lists the fields t names, as written but without a part ("name",
// "spec.system", "values.TEAM" of "{values.TEAM|name}"), each once, in the
// order they first appear.
func (t *Template) Fields() []string {
	var out []string
	for _, p := range t.parts {
		if p.field && !slices.Contains(out, p.text) {
			out = append(out, p.text)
		}
	}
	return out
}

// Sole is the field t is made of when it is nothing else, such as "values.TEAM"
// for "{values.TEAM}", and ok is false for a template with any other text,
// more than one field or a part of one.
func (t *Template) Sole() (field string, ok bool) {
	if len(t.parts) == 1 && t.parts[0].field && t.parts[0].ref == "" {
		return t.parts[0].text, true
	}
	return "", false
}

func field(e *Entity, values map[string]string, f string) string {
	if group, key, _ := strings.Cut(f, "."); group == Values {
		return values[key]
	}
	if e == nil {
		return ""
	}
	switch f {
	case "name":
		return e.Metadata.Name
	case "namespace":
		if e.Metadata.Namespace == "" {
			return "default"
		}
		return e.Metadata.Namespace
	case "kind":
		return strings.ToLower(e.Kind)
	}
	group, key, _ := strings.Cut(f, ".")
	switch group {
	case "spec":
		var v any = e.Spec
		for k := range strings.SplitSeq(key, ".") {
			m, _ := v.(map[string]any)
			v = m[k]
		}
		s, _ := v.(string)
		return s
	case "labels":
		return e.Metadata.Labels[key]
	case "annotations":
		return e.Metadata.Annotations[key]
	}
	return ""
}

// refPart is the part of the entity ref s, as catalog.v1 writes one
// ("kind:namespace/name", the kind and namespace optional), "" when s is
// not one ref, such as a multiple field's refs, comma-separated.
func refPart(s, which string) string {
	s = strings.TrimSpace(s)
	kind, rest, hasKind := strings.Cut(s, ":")
	if !hasKind {
		kind, rest = "", s
	}
	ns, name, hasNS := strings.Cut(rest, "/")
	if !hasNS {
		ns, name = "default", rest
	}
	if name == "" || ns == "" || hasKind && kind == "" || strings.ContainsAny(name, ":/,") || strings.ContainsAny(ns+kind, ":/, ") {
		return ""
	}
	switch which {
	case "name":
		return name
	case "namespace":
		return ns
	case "kind":
		return strings.ToLower(kind)
	}
	return ""
}

func asAny(m map[string]string) map[string]any {
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}
