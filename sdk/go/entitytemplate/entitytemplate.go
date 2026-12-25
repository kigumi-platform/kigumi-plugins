// Package entitytemplate fills field templates with a catalog entity's
// fields: literal text with fields in braces, such as "{name}" or
// "{namespace}/{name}". A field may be followed by pipes, each changing its
// value in turn: "{values.SERVICE|name}", "{name|slug}", "{name|snakecase|uppercase}", "{name|first:20}". Plugins take them in config and in entities, for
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
	"unicode"
	"unicode/utf8"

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

// Entities is the group of the entities a form's entity fields hold, one
// hop: a field of the entity the field takes, read from the catalog as the
// person sees it, "{entities.SERVICE.spec.system}". Only the plugins that
// read those entities offer it: Parse(s, Values, Entities).
const Entities = "entities"

// Trigger is the group of what a Workflow trigger's run is told of the
// change that started it: its fields only where extra names it, a
// trigger's with (the workflows plugin).
const Trigger = "trigger"

var entityFieldRE = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9]{0,63}$`)

// Fields is every field, in the order the docs list them.
var Fields = []Field{
	{Name: "name", Means: "the entity's name"},
	{Name: "namespace", Means: "its namespace, `default` when it has none"},
	{Name: "kind", Means: "its kind, lowercase, such as `component`"},
	{Name: "spec.<path>", Means: "a string in its spec, with dots into nested maps: `spec.type`, `spec.profile.email`", group: "spec"},
	{Name: "labels.<key>", Means: "a label's value", group: "labels"},
	{Name: "annotations.<key>", Means: "an annotation's value, such as `annotations.kigumi/created-by`", group: "annotations"},
	{Name: "values.<field>", Means: "what the form gave a field, where a template is filled in for a run: workflow-dagu's labels and a Workflow field's `where`", group: Values},
	{Name: "trigger.<field>", Means: "what a Workflow trigger's run is told of the change that started it, in the trigger's `with`: `trigger.ref`, the branch or tag's short name; `trigger.sha`, the commit; `trigger.before`; `trigger.repository`, the Repository's ref; `trigger.event`, push, pullRequest, tag, image, workflowRun or a delivery event's type, such as service.deployed; `trigger.number`, a pull request's; `trigger.actor`, the git host's login; for a delivery event, `trigger.entity`, the entity it is about, `trigger.outcome`, `trigger.name`, `trigger.environment`, `trigger.artifactId`, `trigger.url`", group: Trigger},
	{Name: "entities.<field>.<field above>", Means: "a field above of the entity an entity field holds, read from the catalog as the person starting the run sees it: `entities.SERVICE.spec.system`, `entities.SERVICE.labels.team`; where `values` are, for a field that takes one entity and does not discover", group: Entities},
}

// Pipe is what may follow a field after "|": it changes the value, and
// leaves no value by answering "".
type Pipe struct {
	Name  string
	Arg   string // "<n>" for a pipe that takes a count, "|first:3", "<text>" for one that takes text, "|before:@"; "" for none
	Means string
	do    func(s string, a arg) string
}

// arg is what a pipe takes after ":": a count or text.
type arg struct {
	n    int
	text string
}

// Pipes is every pipe, in the order the docs list them. A pipe reads nothing
// but the value, and takes no argument but a count or a literal text:
// templates are not a language.
var Pipes = []Pipe{
	{"name", "", "the name of the entity ref the value is: `receipts` of `component:default/receipts`", ref("name")},
	{"namespace", "", "its namespace, `default` when it has none", ref("namespace")},
	{"kind", "", "its kind, lowercase; no value when the ref has none, such as `dev`", ref("kind")},
	{"trim", "", "the value without spaces at either end", plain(strings.TrimSpace)},
	{"lowercase", "", "the value in lowercase", plain(strings.ToLower)},
	{"uppercase", "", "the value in uppercase", plain(strings.ToUpper)},
	{"titlecase", "", "words split at `-`, `_`, `.` and spaces, each with a capital first letter, joined by one space: `payments-api` is `Payments Api`, `API-gateway` is `API Gateway`", plain(titleCase)},
	{"snakecase", "", "lowercase, every run of characters other than `a-z` and `0-9` one `_`, none at either end: `payments-api` is `payments_api`, and `{x|snakecase|uppercase}` is `PAYMENTS_API`", plain(snakeCase)},
	{"slug", "", "lowercase, every run of characters other than `a-z` and `0-9` one `-`, none at either end, at most 63 characters: a DNS label, as Kubernetes names take: `Payments API v2` is `payments-api-v2`", plain(slug)},
	{"first", "<n>", "the first n characters, all of a shorter value: `{x|first:3}` of `payments` is `pay`; n is 1 to 1000", first},
	{"last", "<n>", "the last n characters: `{x|last:4}` of `payments` is `ents`, and `{x|first:5|last:3}` is `yme`, the letters 3 to 5", last},
	{"before", "<text>", "what comes before the first text in the value, no value when it has none: `{x|before:@}` of `alice@corp.com` is `alice`; text is 1 to 64 characters, with no `{`, `}` or `|`", before},
	{"after", "<text>", "what comes after the first text in the value, no value when it has none: `{x|after:@}` of `alice@corp.com` is `corp.com`, `{x|after:/}` of `org/repo` is `repo`", after},
	{"beforelast", "<text>", "what comes before the last text in the value, no value when it has none: `{x|beforelast:/}` of `org/sub/repo` is `org/sub`", beforeLast},
	{"afterlast", "<text>", "what comes after the last text in the value, no value when it has none: `{x|afterlast:/}` of `org/sub/repo` is `repo`, `{x|afterlast:.}` of `report.tar.gz` is `gz`", afterLast},
}

const (
	maxCount = 1000
	maxText  = 64
)

func plain(f func(string) string) func(string, arg) string {
	return func(s string, _ arg) string { return f(s) }
}

func ref(which string) func(string, arg) string {
	return func(s string, _ arg) string { return refPart(s, which) }
}

func first(s string, a arg) string {
	r := []rune(s)
	return string(r[:min(a.n, len(r))])
}

func last(s string, a arg) string {
	r := []rune(s)
	return string(r[len(r)-min(a.n, len(r)):])
}

func before(s string, a arg) string {
	v, _, ok := strings.Cut(s, a.text)
	if !ok {
		return ""
	}
	return v
}

func after(s string, a arg) string {
	_, v, _ := strings.Cut(s, a.text)
	return v
}

func beforeLast(s string, a arg) string {
	i := strings.LastIndex(s, a.text)
	if i < 0 {
		return ""
	}
	return s[:i]
}

func afterLast(s string, a arg) string {
	i := strings.LastIndex(s, a.text)
	if i < 0 {
		return ""
	}
	return s[i+len(a.text):]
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

// part is literal text or, with field set, a field and the pipes its value
// goes through, in order.
type part struct {
	text  string
	field bool
	pipes []pipe
}

// pipe is a pipe as a template uses it, with its count or text.
type pipe struct {
	Pipe
	arg
}

var countRE = regexp.MustCompile(`^[1-9][0-9]{0,3}$`)

// parsePipe reads one pipe as written after "|": "uppercase", "first:3",
// "before:@". Text is all after the first ':', so "before::" takes ":".
func parsePipe(written string) (pipe, error) {
	name, arg, hasArg := strings.Cut(written, ":")
	k := slices.IndexFunc(Pipes, func(p Pipe) bool { return p.Name == name })
	if k < 0 {
		return pipe{}, fmt.Errorf("unknown pipe |%s: want %s", written, pipeNames())
	}
	pp := pipe{Pipe: Pipes[k]}
	switch {
	case pp.Arg == "" && hasArg:
		return pipe{}, fmt.Errorf("|%s takes no count", name)
	case pp.Arg == "":
		return pp, nil
	case pp.Arg == "<text>":
		if arg == "" || utf8.RuneCountInString(arg) > maxText || strings.ContainsAny(arg, "{") {
			return pipe{}, fmt.Errorf("|%s takes a text of 1 to %d characters, with no '{', '}' or '|': |%s:@", name, maxText, name)
		}
		pp.text = arg
		return pp, nil
	case !countRE.MatchString(arg):
		return pipe{}, fmt.Errorf("|%s takes a count from 1 to %d: |%s:3", name, maxCount, name)
	}
	fmt.Sscan(arg, &pp.n)
	if pp.n > maxCount {
		return pipe{}, fmt.Errorf("|%s takes a count from 1 to %d: |%s:3", name, maxCount, name)
	}
	return pp, nil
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
			f, piped, _ := strings.Cut(rest[i+1:i+j], "|")
			if !known(f, extra) {
				return nil, fmt.Errorf("unknown field {%s}: want %s", f, names(extra))
			}
			p := part{text: f, field: true}
			if piped != "" || strings.HasSuffix(rest[i+1:i+j], "|") {
				for written := range strings.SplitSeq(piped, "|") {
					pp, err := parsePipe(written)
					if err != nil {
						return nil, fmt.Errorf("{%s|%s}: %v", f, piped, err)
					}
					p.pipes = append(p.pipes, pp)
				}
			}
			t.parts = append(t.parts, p)
			rest = rest[i+j+1:]
		}
	}
	return t, nil
}

func known(f string, extra []string) bool {
	group, key, dotted := strings.Cut(f, ".")
	for _, fd := range Fields {
		if offered(fd, extra) && fd.group == Entities && group == Entities {
			_, _, ok := EntityField(f)
			return ok
		}
		if !offered(fd, extra) || fd.group == Entities {
			continue
		}
		if fd.group == "" && !dotted && f == fd.Name || fd.group != "" && dotted && group == fd.group && keyRE.MatchString(key) {
			return true
		}
	}
	return false
}

// offered says whether a template parsed with extra may name fd: the
// groups Values, Entities and Trigger only when extra names them.
func offered(fd Field, extra []string) bool {
	return fd.group != Values && fd.group != Entities && fd.group != Trigger || slices.Contains(extra, fd.group)
}

// EntityField splits a field of the group Entities, as Fields names it,
// "entities.SERVICE.spec.system", into the form's field and the field of its
// entity: "SERVICE" and "spec.system". ok is false for any other field.
func EntityField(f string) (field, of string, ok bool) {
	rest, ok := strings.CutPrefix(f, Entities+".")
	if !ok {
		return "", "", false
	}
	field, of, _ = strings.Cut(rest, ".")
	if !entityFieldRE.MatchString(field) || !known(of, nil) {
		return "", "", false
	}
	return field, of, true
}

func names(extra []string) string {
	var out []string
	for _, fd := range Fields {
		if offered(fd, extra) {
			out = append(out, fd.Name)
		}
	}
	return strings.Join(out[:len(out)-1], ", ") + " or " + out[len(out)-1]
}

func pipeNames() string {
	var out []string
	for _, p := range Pipes {
		if p.Arg != "" {
			out = append(out, p.Name+":"+p.Arg)
			continue
		}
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
	return t.ExpandRun(e, values, nil)
}

// ExpandRun is Expand with the entities the form's entity fields hold, by
// field name, for the fields of the group Entities: a field whose entity is
// not among them has no value.
func (t *Template) ExpandRun(e *Entity, values map[string]string, entities map[string]*Entity) (v string, ok bool) {
	return t.ExpandWith(func(f string) string { return Get(e, values, entities, f) })
}

// ExpandWith fills t in with what get answers for each field, as written
// and without a part: "name", "spec.type", "values.region". ok is false when
// get answers "" for a field of t, or a pipe of a field answers "", such as
// |name of a value that is not one entity ref.
func (t *Template) ExpandWith(get func(field string) string) (v string, ok bool) {
	var b strings.Builder
	for _, p := range t.parts {
		if !p.field {
			b.WriteString(p.text)
			continue
		}
		s := get(p.text)
		for _, pipe := range p.pipes {
			s = pipe.do(s, pipe.arg)
		}
		if s == "" {
			return "", false
		}
		b.WriteString(s)
	}
	return b.String(), true
}

// Fields lists the fields t names, as written but without pipes ("name",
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
// more than one field or a field with pipes.
func (t *Template) Sole() (field string, ok bool) {
	if len(t.parts) == 1 && t.parts[0].field && len(t.parts[0].pipes) == 0 {
		return t.parts[0].text, true
	}
	return "", false
}

// Get is the value of the field f, as written without pipes, of e, values
// and entities as ExpandRun reads them, "" for none.
func Get(e *Entity, values map[string]string, entities map[string]*Entity, f string) string {
	if group, key, _ := strings.Cut(f, "."); group == Values {
		return values[key]
	}
	if name, of, ok := EntityField(f); ok {
		return Get(entities[name], nil, nil, of)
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

// titleCase capitalizes the first letter of each word of s, words split at
// "-", "_", "." and spaces, and joins them with one space.
func titleCase(s string) string {
	words := strings.FieldsFunc(s, func(r rune) bool { return r == '-' || r == '_' || r == '.' || unicode.IsSpace(r) })
	for i, w := range words {
		r, n := utf8.DecodeRuneInString(w)
		words[i] = string(unicode.ToUpper(r)) + w[n:]
	}
	return strings.Join(words, " ")
}

const maxSlug = 63

func slug(s string) string {
	v := separated(strings.ToLower(s), '-')
	if len(v) > maxSlug {
		v = strings.TrimRight(v[:maxSlug], "-")
	}
	return v
}

func snakeCase(s string) string { return separated(strings.ToLower(s), '_') }

// separated is s with every run of characters other than a-z and 0-9 one
// sep, and none at either end.
func separated(s string, sep byte) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if c := s[i]; c >= 'a' && c <= 'z' || c >= '0' && c <= '9' {
			b.WriteByte(c)
		} else if b.Len() > 0 && !strings.HasSuffix(b.String(), string(sep)) {
			b.WriteByte(sep)
		}
	}
	return strings.TrimSuffix(b.String(), string(sep))
}

func asAny(m map[string]string) map[string]any {
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}
