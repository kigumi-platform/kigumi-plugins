// Package entitymatch is the entity selector of kigumi/spec/catalog
// (selector.yml): the one description of a set of catalog entities that
// every plugin and page that picks entities takes. Its reference is
// "Entity selectors" in kigumi's docs/catalog-entities.md, made from the
// schema; Match is that schema as a type, Check validates a match against
// it, and Matches applies it to an Entity.
//
// A caller fills Entity from what it has: FromJSON reads a catalog.v1
// entity. Three things are not in that JSON, and the caller sets them when
// its selectors may ask: Tier, which the catalog computes (an Environment's
// own tier, else that of the Environment the entity is in), the problems
// of the entity, and its Ancestors, for within, each with the flag that
// says it is known. A selector that asks for one the caller left unknown
// selects nothing.
package entitymatch

import (
	"encoding/json"
	"fmt"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/celx"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"

	"gopkg.in/yaml.v3"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/glob"
	catalogspec "kigumi.sadman.xyz/kigumi/spec/catalog"
)

// Header is the request header in which the catalog lists the optional
// match fields it applies, such as "not".
const Header = "Kigumi-Match"

// MaxNot bounds the entries of not.
const MaxNot = 20

// Match selects entities, as selector.yml describes: every field given must
// hold, and a field holds when any of its values does, except the pairs of
// Labels, Annotations and Fields, which must all hold. An empty match
// selects every entity. An entity that any entry of Not selects is left
// out. An entity that has no value for a field matches no pattern on it,
// not even "*".
type Match struct {
	Kinds        []string          `json:"kinds,omitempty"`
	Types        []string          `json:"types,omitempty"`
	Lifecycles   []string          `json:"lifecycles,omitempty"`
	Tiers        []string          `json:"tiers,omitempty"`
	Namespaces   []string          `json:"namespaces,omitempty"`
	Names        []string          `json:"names,omitempty"`
	Tags         []string          `json:"tags,omitempty"`
	Labels       map[string]string `json:"labels,omitempty"`
	Annotations  map[string]string `json:"annotations,omitempty"`
	Owners       []string          `json:"owners,omitempty"`
	Systems      []string          `json:"systems,omitempty"`
	Environments []string          `json:"environments,omitempty"`
	Within       []string          `json:"within,omitempty"`
	Relations    []RelationMatch   `json:"relations,omitempty"`
	Fields       map[string]string `json:"fields,omitempty"`
	Problems     string            `json:"problems,omitempty"`
	GroupDepth   int               `json:"groupDepth,omitempty"`
	Not          []Match           `json:"not,omitempty"`
	// Filter is a CEL expression over entity and user that must give true.
	// Check refuses it, so that nothing ignores it silently, where the
	// caller does not say it can apply it: see CheckWithFilter. It has no
	// query-string form, so that a page cannot put CEL into a request's
	// parameters.
	Filter string `json:"filter,omitempty"`
}

// RelationMatch asks for a relation of Type to one of Targets, full refs or
// "me" or "my-groups".
type RelationMatch struct {
	Type    string   `json:"type"`
	Targets []string `json:"targets"`
}

// Relation is a relation of an entity to another, as catalog.v1 lists them.
type Relation struct {
	Type   string // such as ownedBy
	Target string // the other end's full ref
}

// Entity is what a match looks at.
type Entity struct {
	APIVersion  string // with Kind, says the entity's kind ref
	Kind        string
	Namespace   string // "" is default
	Name        string
	Type        string // spec.type, "" when it has none
	Lifecycle   string // spec.lifecycle, "" when it has none
	Tags        []string
	Labels      map[string]string
	Annotations map[string]string
	Relations   []Relation
	// Metadata and Spec are what the match's fields read, by path.
	Metadata map[string]any
	Spec     map[string]any
	// Tier is the entity's tier as the catalog computes it: its own when
	// it is an Environment, else that of the Environment it is in; ""
	// when it has none. The caller sets it, and TierKnown, which says it
	// did; FromJSON cannot know it.
	Tier      string
	TierKnown bool
	// Problems is how many problems the catalog's validators found with
	// the entity, ErrorProblems how many of them are errors. The caller
	// sets them, and ProblemsKnown, which says it did.
	Problems, ErrorProblems int
	ProblemsKnown           bool
	// Ancestors are the full refs of every entity the entity is inside, at
	// any depth, through its partOf and childOf relations, as the catalog
	// computes them, for within. The caller sets them, and AncestorsKnown,
	// which says it did.
	Ancestors      []string
	AncestorsKnown bool
	// EnvTier answers the tier of the Environment a full ref names, for
	// the tier function of a filter, or why it cannot. Nil means none can
	// be told, so a filter that calls tier selects nothing.
	EnvTier func(ref string) (string, error)
	// AncestorsOf answers what the entity a full ref names is inside, for
	// the within function of a filter, or why it cannot. Nil means it
	// cannot be told, so a filter that calls within selects nothing.
	AncestorsOf celx.Ancestors
}

// Identity is the user a selector is applied for, for me and my-groups.
// It must come from the caller's verified identity, never from a request's
// parameters.
type Identity struct {
	Ref    string   // the user's ref, such as user:default/alice
	Groups []string // the groups the user is a direct member of
	// Parents answers the parent groups of a group, those its childOf
	// relations name, for groupDepth. Nil means there are none.
	Parents func(groupRef string) []string

	// mu and memo keep groups' answers, so a selector applied to many
	// entities for one user finds the user's groups once per depth.
	mu   sync.Mutex
	memo map[int][]string
}

// FromJSON reads an entity as catalog.v1 answers it. It leaves Tier and the
// problem counts to the caller.
func FromJSON(raw json.RawMessage) (Entity, error) {
	var in struct {
		APIVersion string         `json:"apiVersion"`
		Kind       string         `json:"kind"`
		Metadata   map[string]any `json:"metadata"`
		Spec       map[string]any `json:"spec"`
		Relations  []struct {
			Type      string `json:"type"`
			TargetRef string `json:"targetRef"`
		} `json:"relations"`
	}
	if err := json.Unmarshal(raw, &in); err != nil {
		return Entity{}, fmt.Errorf("entitymatch: not an entity: %w", err)
	}
	e := Entity{APIVersion: in.APIVersion, Kind: in.Kind, Metadata: in.Metadata, Spec: in.Spec}
	e.Name, _ = in.Metadata["name"].(string)
	e.Namespace, _ = in.Metadata["namespace"].(string)
	e.Type, _ = in.Spec["type"].(string)
	e.Lifecycle, _ = in.Spec["lifecycle"].(string)
	e.Labels = stringMap(in.Metadata["labels"])
	e.Annotations = stringMap(in.Metadata["annotations"])
	if tags, ok := in.Metadata["tags"].([]any); ok {
		for _, t := range tags {
			if s, ok := t.(string); ok {
				e.Tags = append(e.Tags, s)
			}
		}
	}
	for _, r := range in.Relations {
		e.Relations = append(e.Relations, Relation{Type: r.Type, Target: r.TargetRef})
	}
	return e, nil
}

func stringMap(v any) map[string]string {
	m, _ := v.(map[string]any)
	out := make(map[string]string, len(m))
	for k, x := range m {
		if s, ok := x.(string); ok {
			out[k] = s
		}
	}
	return out
}

var (
	compiled    *catalogspec.Schema
	compileErr  error
	compileOnce sync.Once
)

// schema is selector.yml, compiled once.
func schema() (*catalogspec.Schema, error) {
	compileOnce.Do(func() { compiled, compileErr = catalogspec.CompileSelector() })
	return compiled, compileErr
}

// Check reports what is wrong with m: what selector.yml does not allow
// (limits, refs, patterns), a not entry that is empty, so would leave out
// every entity, or has a not of its own, and a filter, which is not
// supported here: use CheckWithFilter where it is.
func (m *Match) Check() error { return m.check(false) }

// CheckWithFilter is Check for a caller that applies the filter, with the
// entity as the user may see it: it takes a filter, and says why one that
// is not CEL that gives a bool, up to MaxFilter characters, is not valid.
func (m *Match) CheckWithFilter() error { return m.check(true) }

func (m *Match) check(filter bool) error {
	if len(m.Not) > MaxNot {
		return fmt.Errorf("not: at most %d entries", MaxNot)
	}
	if err := m.checkOwn(filter); err != nil {
		return err
	}
	for i, n := range m.Not {
		switch {
		case len(n.Not) > 0:
			return fmt.Errorf("not[%d]: an entry has no not of its own", i)
		case n.SelectsAll():
			return fmt.Errorf("not[%d]: give some field; an empty entry leaves out every entity", i)
		}
		if err := n.checkOwn(filter); err != nil {
			return fmt.Errorf("not[%d]: %w", i, err)
		}
	}
	s, err := schema()
	if err != nil {
		return err
	}
	b, err := json.Marshal(m)
	if err != nil {
		return err
	}
	var doc any
	if err := json.Unmarshal(b, &doc); err != nil {
		return err
	}
	if ps := s.Validate(doc); len(ps) > 0 {
		return fmt.Errorf("%s", ps[0])
	}
	return nil
}

// checkOwn is what Check says of the fields of m itself.
func (m *Match) checkOwn(filter bool) error {
	if m.Filter == "" {
		return nil
	}
	if !filter {
		return fmt.Errorf("filter is not supported here")
	}
	if _, err := compileFilter(m.Filter); err != nil {
		return fmt.Errorf("filter: %v", err)
	}
	return nil
}

// CheckKindRefs says what is wrong with the kinds of m, and of the entries of
// its not, for a caller that applies m itself with Matches, which compares
// each to an entity's kind ref (KindRef) as it is: a kind that is not built
// in, written without its group, and a built-in kind written with its group
// select nothing there, where the catalog's queries resolve them. Which
// kinds the catalog loads it cannot tell: the catalog's check reports a
// kind it does not.
func (m *Match) CheckKindRefs() error {
	check := func(prefix string, kinds []string) error {
		for i, k := range kinds {
			kind, group, qualified := strings.Cut(strings.ToLower(k), ".")
			_, builtIn := catalogspec.KindOf(kind)
			switch {
			case !qualified && !builtIn:
				return fmt.Errorf("%skinds[%d]: %q is not a built-in kind, and another group's kind is written with its group, as kind.group; as written it selects nothing", prefix, i, k)
			case qualified && group == catalogspec.CoreGroup:
				return fmt.Errorf("%skinds[%d]: a built-in kind is written without its group, as %s; as written it selects nothing", prefix, i, kind)
			}
		}
		return nil
	}
	if err := check("", m.Kinds); err != nil {
		return err
	}
	for i, n := range m.Not {
		if err := check(fmt.Sprintf("not[%d].", i), n.Kinds); err != nil {
			return err
		}
	}
	return nil
}

// SelectsAll reports whether m selects every entity: it has no field, not even
// not, but perhaps groupDepth.
func (m *Match) SelectsAll() bool {
	n := *m
	n.GroupDepth = 0 // alone it selects nothing in particular
	b, _ := json.Marshal(n)
	return string(b) == "{}"
}

// UsesIdentity reports whether m, or an entry of its not, asks for me or
// my-groups, or has a filter that reads user, so that a caller need find out
// who the user is only when it matters.
func (m *Match) UsesIdentity() bool { return m.asksWho() || m.usesUserVar() }

// asksWho is UsesIdentity without the filters: a match that does selects
// nothing when there is no user, where a filter sees user as null.
func (m *Match) asksWho() bool {
	isWho := func(s string) bool { return s == "me" || s == "my-groups" }
	if slices.ContainsFunc(m.Owners, isWho) {
		return true
	}
	for _, r := range m.Relations {
		if slices.ContainsFunc(r.Targets, isWho) {
			return true
		}
	}
	return slices.ContainsFunc(m.Not, func(n Match) bool { return n.asksWho() })
}

// Asks is what m, or an entry of its not, asks for beyond the entity's own
// fields, which a caller tells Matches apart from the entity: "user" for me
// or my-groups, or a filter that reads user, then "tiers", then "problems",
// then "within"; "" for none. A caller that never has one to tell, such as one that applies
// matches for no user, refuses a match that asks for it, which would select
// nothing there.
func (m *Match) Asks() string {
	switch {
	case m.UsesIdentity():
		return "user"
	case m.uses(func(n *Match) bool { return len(n.Tiers) > 0 }):
		return "tiers"
	case m.uses(func(n *Match) bool { return n.Problems != "" }):
		return "problems"
	case m.uses(func(n *Match) bool { return len(n.Within) > 0 }):
		return "within"
	}
	return ""
}

// UsesWithin reports whether m, or one of its not entries, has within: a
// caller that applies matches as a user sees entities checks it against
// what they may see of the entity's ancestors.
func (m *Match) UsesWithin() bool { return m.uses(func(n *Match) bool { return len(n.Within) > 0 }) }

// uses reports whether m, or one of its not entries, asks for what has.
func (m *Match) uses(has func(*Match) bool) bool {
	return has(m) || slices.ContainsFunc(m.Not, func(n Match) bool { return has(&n) })
}

// Matches reports whether m selects e. A match that asks for me or
// my-groups selects nothing: use MatchesFor.
func (m *Match) Matches(e Entity) bool { return m.MatchesFor(e, nil) }

// MatchesFor reports whether m selects e for the user who. A match that
// asks for me or my-groups, in itself or in an entry of its not, selects
// nothing when who is nil.
func (m *Match) MatchesFor(e Entity, who *Identity) bool { return m.Selects(&e, who) }

// Selects is MatchesFor for a caller that asks about many entities it keeps:
// e is read, not copied.
func (m *Match) Selects(e *Entity, who *Identity) bool {
	if who == nil && m.asksWho() {
		return false
	}
	// A match on what the caller did not tell selects nothing, rather
	// than letting a not entry on it exclude nothing.
	if !e.TierKnown && m.uses(func(n *Match) bool { return len(n.Tiers) > 0 }) ||
		!e.ProblemsKnown && m.uses(func(n *Match) bool { return n.Problems != "" }) ||
		!e.AncestorsKnown && m.uses(func(n *Match) bool { return len(n.Within) > 0 }) {
		return false
	}
	if !m.fields(e, who) {
		return false
	}
	return !slices.ContainsFunc(m.Not, func(n Match) bool { return n.fields(e, who) })
}

// fields reports whether e has what every field of m, but not, asks for.
func (m *Match) fields(e *Entity, who *Identity) bool {
	if ref := KindRef(e.APIVersion, e.Kind); len(m.Kinds) > 0 && !slices.ContainsFunc(m.Kinds, func(k string) bool { return strings.EqualFold(k, ref) }) {
		return false
	}
	ns := e.Namespace
	if ns == "" {
		ns = defaultNamespace
	}
	switch {
	case !anyGlob(m.Types, e.Type, true),
		!anyGlob(m.Lifecycles, e.Lifecycle, true),
		len(m.Tiers) > 0 && (e.Tier == "" || !slices.Contains(m.Tiers, e.Tier)),
		!anyGlob(m.Namespaces, ns, false),
		!anyGlob(m.Names, e.Name, false),
		!anyTag(m.Tags, e.Tags),
		!allGlob(m.Labels, e.Labels),
		!allGlob(m.Annotations, e.Annotations):
		return false
	}
	if !m.related("ownedBy", m.Owners, "group", e, who) || !m.related("partOf", m.Systems, "system", e, who) ||
		!m.related("inEnvironment", m.Environments, "environment", e, who) {
		return false
	}
	if len(m.Within) > 0 && !slices.ContainsFunc(m.refs(m.Within, "", nil), func(ref string) bool { return slices.Contains(e.Ancestors, ref) }) {
		return false
	}
	for _, r := range m.Relations {
		if !hasRelation(e, r.Type, m.refs(r.Targets, "", who)) {
			return false
		}
	}
	for path, pattern := range m.Fields {
		v, ok := fieldText(e, path)
		if !ok || !glob.Match(pattern, v) {
			return false
		}
	}
	switch m.Problems {
	case "":
	case "none":
		if e.Problems != 0 {
			return false
		}
	case "no-errors":
		if e.ErrorProblems != 0 {
			return false
		}
	default:
		return false
	}
	return m.filterHolds(*e, who)
}

// MayMatchRef reports whether m may select the entity ref names, such as
// component:default/payments, from what the ref alone tells: its kind,
// namespace and name. False is sure; true still needs Matches on the
// entity. For a cheap first cut, as before reading an entity at all.
func (m *Match) MayMatchRef(ref string) bool {
	kind, rest, ok := strings.Cut(ref, ":")
	ns, name, ok2 := strings.Cut(rest, "/")
	if !ok || !ok2 {
		return true
	}
	if len(m.Kinds) > 0 && !slices.ContainsFunc(m.Kinds, func(k string) bool { return strings.EqualFold(k, kind) }) {
		return false
	}
	return anyGlob(m.Namespaces, ns, false) && anyGlob(m.Names, name, false)
}

const defaultNamespace = "default"

// anyGlob reports whether v, which must be there, matches one of patterns,
// at once when patterns is empty.
func anyGlob(patterns []string, v string, fold bool) bool {
	if len(patterns) == 0 {
		return true
	}
	if v == "" {
		return false
	}
	if fold {
		v = strings.ToLower(v)
	}
	return slices.ContainsFunc(patterns, func(p string) bool {
		if fold {
			p = strings.ToLower(p)
		}
		return glob.Match(p, v)
	})
}

func anyTag(patterns, tags []string) bool {
	if len(patterns) == 0 {
		return true
	}
	return slices.ContainsFunc(tags, func(t string) bool { return t != "" && anyGlob(patterns, t, false) })
}

// allGlob reports whether have has every key of want, with a value that
// matches its pattern.
func allGlob(want, have map[string]string) bool {
	for k, p := range want {
		v, ok := have[k]
		if !ok || !glob.Match(p, v) {
			return false
		}
	}
	return true
}

// fieldText reads the value at a dotted path of metadata or spec, as text:
// a string, number or boolean. ok is false for anything else, or no value.
func fieldText(e *Entity, path string) (string, bool) {
	root, rest, _ := strings.Cut(path, ".")
	var v any
	switch root {
	case "metadata":
		v = e.Metadata
	case "spec":
		v = e.Spec
	default:
		return "", false
	}
	for key := range strings.SplitSeq(rest, ".") {
		m, ok := v.(map[string]any)
		if !ok {
			return "", false
		}
		if v, ok = m[key]; !ok {
			return "", false
		}
	}
	switch v := v.(type) {
	case string:
		return v, true
	case bool:
		return strconv.FormatBool(v), true
	case float64:
		return strconv.FormatFloat(v, 'f', -1, 64), true
	case int:
		return strconv.Itoa(v), true
	case int64:
		return strconv.FormatInt(v, 10), true
	case json.Number:
		return v.String(), true
	}
	return "", false
}

// related reports whether m names no refs in items, or e has a relation of
// the type to one of them.
func (m *Match) related(typ string, items []string, kind string, e *Entity, who *Identity) bool {
	if len(items) == 0 {
		return true
	}
	return hasRelation(e, typ, m.refs(items, kind, who))
}

func hasRelation(e *Entity, typ string, targets []string) bool {
	return slices.ContainsFunc(e.Relations, func(r Relation) bool {
		return r.Type == typ && slices.Contains(targets, strings.ToLower(strings.TrimSpace(r.Target)))
	})
}

// refs makes items full refs: me and my-groups are who's, any other has
// kind when it has none, and the namespace default.
func (m *Match) refs(items []string, kind string, who *Identity) []string {
	var out []string
	for _, it := range items {
		switch {
		case it == "me":
			if who != nil && who.Ref != "" {
				out = append(out, normalizeRef(who.Ref, ""))
			}
		case it == "my-groups":
			out = append(out, who.groups(m.GroupDepth)...)
		default:
			out = append(out, normalizeRef(it, kind))
		}
	}
	return out
}

// groups is the refs of the groups the user is a direct member of and, for
// depth above 0, their parents up to that many steps, each group once.
func (w *Identity) groups(depth int) []string {
	if w == nil {
		return nil
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if all, ok := w.memo[depth]; ok {
		return all
	}
	all := w.walk(depth)
	if w.memo == nil {
		w.memo = map[int][]string{}
	}
	w.memo[depth] = all
	return all
}

func (w *Identity) walk(depth int) []string {
	var all, frontier []string
	seen := map[string]bool{}
	add := func(g string) {
		if g = normalizeRef(g, "group"); !seen[g] {
			seen[g] = true
			all = append(all, g)
			frontier = append(frontier, g)
		}
	}
	for _, g := range w.Groups {
		add(g)
	}
	for range depth {
		if w.Parents == nil || len(frontier) == 0 {
			break
		}
		cur := frontier
		frontier = nil
		for _, g := range cur {
			for _, p := range w.Parents(g) {
				add(p)
			}
		}
	}
	return all
}

// normalizeRef makes s a full lowercase ref: kind when it has none ("" for
// a ref that must have it) and the namespace default.
func normalizeRef(s, kind string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	if k, rest, ok := strings.Cut(s, ":"); ok {
		kind, s = k, rest
	}
	ns := defaultNamespace
	if n, rest, ok := strings.Cut(s, "/"); ok {
		ns, s = n, rest
	}
	return kind + ":" + ns + "/" + s
}

// coreAPIVersions are the apiVersions of the built-in kinds' documents, as
// kigumi/spec/catalog has them.
var coreAPIVersions = []string{"kigumi/v1", "backstage.io/v1alpha1", "backstage.io/v1beta1"}

// KindRef answers the kind ref of an entity's kind, as kinds in a match
// name it: the lowercase kind for a built-in kind (component), and the
// lowercase kind and its group for any other (policy.rbac.kigumi). A match
// names a kind that is not built in with its group, so installing another
// group's kind of the same name never changes what it selects. No
// apiVersion is a built-in kind's.
func KindRef(apiVersion, kind string) string {
	kind = strings.ToLower(kind)
	if apiVersion == "" || slices.Contains(coreAPIVersions, apiVersion) {
		return kind
	}
	group, _, _ := strings.Cut(apiVersion, "/")
	return kind + "." + group
}

// Exclude is m with entries added to its not, for a plugin that leaves some
// entities out whatever its admin wrote. It never changes m.
func (m Match) Exclude(entries ...Match) Match {
	m.Not = slices.Concat(m.Not, entries)
	return m
}

// Supports reports whether the catalog that sent r, a request for a
// plugin's extensions, applies the optional match field, such as "not".
func Supports(r *http.Request, field string) bool {
	for _, v := range r.Header.Values(Header) {
		for f := range strings.SplitSeq(v, ",") {
			if strings.TrimSpace(f) == field {
				return true
			}
		}
	}
	return false
}

// Schema is the JSON schema of a match, for a plugin's configSchema: the
// selector's schema of kigumi/spec/catalog, with its references resolved so
// that it can sit inside another schema, and description as its own.
func Schema(description string) map[string]any {
	b, err := catalogspec.FS.ReadFile("selector.yml")
	if err != nil {
		panic(err)
	}
	var doc map[string]any
	if err := yaml.Unmarshal(b, &doc); err != nil {
		panic(err)
	}
	defs, _ := doc["$defs"].(map[string]any)
	for _, k := range []string{"$schema", "$id", "$defs", "examples", "title"} {
		delete(doc, k)
	}
	pristine := clone(doc).(map[string]any)
	doc["description"] = description
	inline(doc, defs, pristine)
	return doc
}

// inline resolves the $ref of every schema under v: "#" is the selector
// without not, as the schema has it, and "#/$defs/x" is that definition.
func inline(v any, defs, pristine map[string]any) {
	switch v := v.(type) {
	case map[string]any:
		if ref, ok := v["$ref"].(string); ok {
			delete(v, "$ref")
			if ref == "#" {
				clear(v)
				target := clone(pristine).(map[string]any)
				delete(target["properties"].(map[string]any), "not")
				maps.Copy(v, target)
			} else if name, ok := strings.CutPrefix(ref, "#/$defs/"); ok {
				for k, x := range clone(defs[name]).(map[string]any) {
					if _, set := v[k]; !set {
						v[k] = x
					}
				}
			}
		}
		for _, x := range v {
			inline(x, defs, pristine)
		}
	case []any:
		for _, x := range v {
			inline(x, defs, pristine)
		}
	}
}

// clone copies the maps and slices of a decoded document.
func clone(v any) any {
	switch v := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(v))
		for k, x := range v {
			out[k] = clone(x)
		}
		return out
	case []any:
		out := make([]any, len(v))
		for i, x := range v {
			out[i] = clone(x)
		}
		return out
	}
	return v
}
