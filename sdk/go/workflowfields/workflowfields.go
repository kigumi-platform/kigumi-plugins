// Package workflowfields reads the entity fields of a catalog Workflow
// (spec.fields) and resolves what a run gives them, as workflow.v1 has
// every engine do: each value is refs to catalog entities the user
// starting the run may read, which must be ones the field's entity
// selector (selector.yml) selects; the permission check gets them in full.
// An engine resolves them before it starts a run, and again wherever a run
// is retried or run again, so the permission check sees the same entities.
//
// The catalog applies the selector, as the user: it alone knows an entity's
// tier and problems, and who me and my-groups are, and it is what the form's
// picker asks, so a value is taken exactly when the picker offered it. Find
// asks it for one value.
//
// A field may also say requires, a permission the user must hold on each
// entity they pick. Check builds that question, so the engine, which asks it
// of every value, and the picker, which asks it of every row it offers, ask
// exactly the same.
package workflowfields

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/authz"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/catalog"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/entitymatch"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/glob"
)

const (
	// DefaultMaxItems is how many entities a multiple field takes when its
	// maxItems is left out.
	DefaultMaxItems = 10
	maxMaxItems     = 50
	maxFields       = 20
	maxKinds        = 20
)

var (
	fieldNameRE = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,128}$`)
	nameRE      = regexp.MustCompile(`^[a-z0-9]([a-z0-9._-]{0,62}[a-z0-9])?$`)
	kindRE      = regexp.MustCompile(`^[a-z][a-z0-9]*(\.[a-z0-9]([a-z0-9-]*[a-z0-9])?)*$`)
	// permissionRE is permission.v1's pattern for a permission name.
	permissionRE = regexp.MustCompile(`^[a-z][a-z0-9-]*(\.[a-z][a-z0-9-]*)+$`)
)

// Field is an entity field: the entities its selector selects, one or, when
// Multiple, up to MaxItems.
type Field struct {
	Name     string
	Match    entitymatch.Match
	Multiple bool
	MaxItems int
	// Requires is the permission the user must hold on each entity they pick,
	// or "" for none.
	Requires string
}

// Parse reads a Workflow's spec.fields. An error says what is wrong with
// them, which is the Workflow's to fix: an engine refuses to start it.
func Parse(spec map[string]any) (map[string]Field, error) {
	raw, ok := spec["fields"]
	if !ok || raw == nil {
		return map[string]Field{}, nil
	}
	b, err := json.Marshal(raw)
	if err != nil {
		return nil, err
	}
	var in map[string]struct {
		Entity   *entitymatch.Match `json:"entity"`
		Multiple bool               `json:"multiple"`
		MaxItems int                `json:"maxItems"`
		Requires string             `json:"requires"`
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		return nil, fmt.Errorf("spec.fields: %v", err)
	}
	if len(in) > maxFields {
		return nil, fmt.Errorf("spec.fields: at most %d", maxFields)
	}
	out := make(map[string]Field, len(in))
	for name, f := range in {
		where := "spec.fields." + name
		switch {
		case !fieldNameRE.MatchString(name):
			return nil, fmt.Errorf("spec.fields: %q is not a field name", name)
		case f.Entity == nil:
			return nil, fmt.Errorf("%s.entity: required", where)
		case len(f.Entity.Kinds) == 0 || len(f.Entity.Kinds) > maxKinds:
			return nil, fmt.Errorf("%s.entity.kinds: 1 to %d kinds", where, maxKinds)
		case f.MaxItems < 0 || f.MaxItems > maxMaxItems:
			return nil, fmt.Errorf("%s.maxItems: 1 to %d", where, maxMaxItems)
		case f.Requires != "" && !permissionRE.MatchString(f.Requires):
			return nil, fmt.Errorf("%s.requires: %q is not a permission name, such as workflow.field.use", where, f.Requires)
		}
		for _, k := range f.Entity.Kinds {
			if !kindRE.MatchString(strings.ToLower(k)) {
				return nil, fmt.Errorf("%s.entity.kinds: %q is not a kind", where, k)
			}
		}
		if err := f.Entity.Check(); err != nil {
			return nil, fmt.Errorf("%s.entity: %v", where, err)
		}
		max := 1
		if f.Multiple {
			max = f.MaxItems
			if max == 0 {
				max = DefaultMaxItems
			}
		}
		out[name] = Field{Name: name, Match: *f.Entity, Multiple: f.Multiple, MaxItems: max, Requires: f.Requires}
	}
	return out, nil
}

// Refs reads a value of f: one ref, or several comma-separated when f is
// multiple, each made full and lowercase, a ref without a kind taking
// the selector's first and one without a namespace default. Repeats count
// once. problem says why the value cannot be read.
func (f Field) Refs(v any) (refs []string, problem string) {
	s, ok := v.(string)
	if !ok {
		return nil, "must be text: entity refs"
	}
	parts := []string{s}
	if f.Multiple {
		parts = strings.Split(s, ",")
	}
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		ref, ok := f.normalize(p)
		if !ok {
			return nil, fmt.Sprintf("%q is not an entity ref, such as %s:default/name", p, strings.ToLower(f.Match.Kinds[0]))
		}
		if !slices.Contains(refs, ref) {
			refs = append(refs, ref)
		}
	}
	if len(refs) > f.MaxItems {
		return nil, fmt.Sprintf("at most %d entities", f.MaxItems)
	}
	return refs, ""
}

func (f Field) normalize(s string) (string, bool) {
	s = strings.ToLower(s)
	kind, ns := strings.ToLower(f.Match.Kinds[0]), "default"
	if k, rest, ok := strings.Cut(s, ":"); ok {
		kind, s = k, rest
	}
	if n, rest, ok := strings.Cut(s, "/"); ok {
		ns, s = n, rest
	}
	if !kindRE.MatchString(kind) || !nameRE.MatchString(ns) || !nameRE.MatchString(s) {
		return "", false
	}
	return kind + ":" + ns + "/" + s, true
}

// Reader reads an entity for a permission check about a person, as
// catalog.Client's Read does: catalog.ErrNotFound for one they may not
// read, else the entity as they see it and in full.
type Reader interface {
	Read(ctx context.Context, ref, identity string) (*catalog.Entity, error)
}

// Querier asks the catalog which entities a selector picks for a person, as
// catalog.Client's QueryEntities does.
type Querier interface {
	QueryEntities(ctx context.Context, identity string, in catalog.Select) (*catalog.Page, error)
}

// Catalog is what Resolve needs of the catalog: *catalog.Client.
type Catalog interface {
	Reader
	Querier
}

// Resolved is what a run's entity fields hold.
type Resolved struct {
	// Values are the run's values for the fields: the full refs,
	// comma-separated.
	Values map[string]string
	// Refs and Entities are every entity, once each, in the order of
	// the fields' names and then their values, for context.entities: in
	// full, for the permission check only.
	Refs     []string
	Entities []json.RawMessage
	// Context is context.fields: field name to the entity in full, or to
	// the list of them for a multiple field.
	Context map[string]any
}

// Authorizer asks permission.v1 for a person, as authz.Client's
// AllowedBatch does: one answer per check, true where permissions are off,
// and an error, to be treated as every check denied, when it cannot answer.
type Authorizer interface {
	AllowedBatch(ctx context.Context, identity string, checks []authz.Check) ([]bool, error)
}

// Context is what a field's requires check is told besides the entity: the
// Workflow and the entity the run is for, each in full as the catalog has it.
type Context struct {
	Workflow json.RawMessage
	// Target is empty when the run is not for an entity.
	Target json.RawMessage
}

// Check is the question whether the user may use the entity, whose full ref
// is ref and which is raw in full, for the field: f.Requires on it, with the
// context workflow, field and, when there is one, target. It is the one
// question the engine and the picker both ask. Call it only for a field with
// Requires.
func (f Field) Check(ref string, raw json.RawMessage, cx Context) authz.Check {
	facts := map[string]any{"workflow": cx.Workflow, "field": f.Name}
	if len(cx.Target) > 0 {
		facts["target"] = cx.Target
	}
	return authz.Check{
		Permission: f.Requires,
		Resource:   &authz.Resource{Type: "catalog-entity", Ref: ref, Attributes: raw},
		Context:    facts,
	}
}

// Denied is the problem to give for a value the user may not use for a field
// with Requires. It never says why: the rules behind it are not the user's
// to read.
func Denied(ref string) string {
	return fmt.Sprintf("you may not use %s for this field", ref)
}

// Resolve reads what values give the entity fields for the person
// identity is: the token core forwarded for them, which the catalog turns
// into me and my-groups, never anything the caller was told. problems says,
// by field, what is wrong with a value: not refs, too many, an entity they
// may not read, one the field's selector does not select for them, which
// the catalog says (Find), or, for a field with Requires, one they do not
// hold it on (Denied); the entity is then read in full. The Requires checks
// of every value of every field are asked together, once, of a, with cx.
// A field left out, or empty, resolves to nothing; whether it is required
// is the engine's to say. err is a catalog or a permission check that cannot
// answer: the engine refuses the run, as it never takes a value it could not
// check.
func Resolve(ctx context.Context, fields map[string]Field, values map[string]any, c Catalog, a Authorizer, identity string, cx Context) (*Resolved, map[string]string, error) {
	out := &Resolved{Values: map[string]string{}, Context: map[string]any{}}
	problems := map[string]string{}
	names := make([]string, 0, len(fields))
	for name := range fields {
		names = append(names, name)
	}
	slices.Sort(names)
	type taken struct {
		name string
		refs []string
		got  []json.RawMessage
	}
	var all []taken
	var checks []authz.Check
	type asked struct{ name, ref string } // what each check is about
	var about []asked
	for _, name := range names {
		f := fields[name]
		v := values[name]
		if v == nil || v == "" {
			continue
		}
		refs, problem := f.Refs(v)
		if problem != "" {
			problems[name] = problem
			continue
		}
		var got []json.RawMessage
		for _, ref := range refs {
			e, err := c.Read(ctx, ref, identity)
			if errors.Is(err, catalog.ErrNotFound) {
				problem = fmt.Sprintf("no entity %s, or you may not read it", ref)
				break
			}
			if err != nil {
				return nil, nil, err
			}
			raw := e.Full
			// Asked for the entity as it is, not as the value spelled it.
			canonical, ok := EntityRef(raw)
			if !ok {
				return nil, nil, fmt.Errorf("workflowfields: the catalog answered something that is not an entity for %s", ref)
			}
			_, taken, err := f.Find(ctx, c, identity, canonical)
			if err != nil {
				return nil, nil, err
			}
			if !taken {
				problem = fmt.Sprintf("%s is not one this field takes", ref)
				break
			}
			got = append(got, raw)
		}
		if problem != "" {
			problems[name] = problem
			continue
		}
		if len(refs) == 0 {
			continue
		}
		all = append(all, taken{name, refs, got})
		if f.Requires != "" {
			for i, ref := range refs {
				checks = append(checks, f.Check(ref, got[i], cx))
				about = append(about, asked{name, ref})
			}
		}
	}
	if len(checks) > 0 {
		allow, err := a.AllowedBatch(ctx, identity, checks)
		if err != nil {
			return nil, nil, err
		}
		if len(allow) != len(checks) {
			return nil, nil, errors.New("workflowfields: the permission check answered for a different number of values")
		}
		for i, ok := range allow {
			if _, again := problems[about[i].name]; !ok && !again {
				problems[about[i].name] = Denied(about[i].ref)
			}
		}
	}
	for _, t := range all {
		if _, bad := problems[t.name]; bad {
			continue
		}
		f := fields[t.name]
		out.Values[t.name] = strings.Join(t.refs, ",")
		if f.Multiple {
			out.Context[t.name] = t.got
		} else {
			out.Context[t.name] = t.got[0]
		}
		for i, ref := range t.refs {
			if !slices.Contains(out.Refs, ref) {
				out.Refs = append(out.Refs, ref)
				out.Entities = append(out.Entities, t.got[i])
			}
		}
	}
	return out, problems, nil
}

// EntityRef is the full lowercase ref of an entity as catalog.v1 answers it,
// the value of a field that takes it.
func EntityRef(raw json.RawMessage) (string, bool) {
	e, err := entitymatch.FromJSON(raw)
	if err != nil || e.Name == "" {
		return "", false
	}
	return strings.ToLower(entitymatch.KindRef(e.APIVersion, e.Kind) + ":" + cmp.Or(e.Namespace, "default") + "/" + e.Name), true
}

// Find asks the catalog, as the person identity is, whether the field's
// selector selects the entity ref names (a full ref, as Refs gives them),
// and answers the entity as they see it, the same as the picker shows for
// it. It asks with the field's selector narrowed to the entity's namespace
// and name, so the catalog applies all of it for that person: me,
// my-groups, tiers, problems, not. ok is false for an entity that is not
// there, that the person may not read, or that the selector does not
// select: the three look alike, as they do to a user. The ref's kind is
// matched as the entity's kind ref (policy.rbac.kigumi) or as its kind alone
// (policy).
func (f Field) Find(ctx context.Context, q Querier, identity, ref string) (raw json.RawMessage, ok bool, err error) {
	kind, rest, _ := strings.Cut(ref, ":")
	ns, name, _ := strings.Cut(rest, "/")
	m, ok := f.pinned(ns, name)
	if !ok {
		return nil, false, nil
	}
	page, err := q.QueryEntities(ctx, identity, catalog.Select{Selector: m, Limit: maxFind})
	if err != nil {
		return nil, false, err
	}
	for _, item := range page.Items {
		e, err := entitymatch.FromJSON(item)
		if err != nil {
			continue
		}
		have := strings.ToLower(entitymatch.KindRef(e.APIVersion, e.Kind))
		if (kind == have || kind == strings.ToLower(e.Kind)) && cmp.Or(e.Namespace, "default") == ns && e.Name == name {
			return item, true, nil
		}
	}
	return nil, false, nil
}

// maxFind is how many entities of one namespace and name Find asks for,
// the most catalog.v1 answers at once: at most one in each kind it takes.
const maxFind = 100

// pinned is the field's selector narrowed to the namespace and name given.
// Patterns are globs, so the narrowing is the entity's own namespace and
// name when some pattern of the field takes them (or it has none), and
// nothing, false, when none does. Nothing else changes, so what the
// selector says about kinds, tiers, owners and the rest still holds.
func (f Field) pinned(ns, name string) (entitymatch.Match, bool) {
	m := f.Match
	var ok bool
	if m.Namespaces, ok = pin(m.Namespaces, ns); !ok {
		return m, false
	}
	m.Names, ok = pin(m.Names, name)
	return m, ok
}

func pin(patterns []string, v string) ([]string, bool) {
	if len(patterns) == 0 || slices.ContainsFunc(patterns, func(p string) bool { return glob.Match(p, v) }) {
		return []string{v}, true
	}
	return nil, false
}
