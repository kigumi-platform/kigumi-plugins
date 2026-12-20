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
// A field that says discover also takes entities the user may only find
// (catalog.entity.discover): the catalog answers them, as it does the
// picker, with only what finding shows, and the engine reads them in full
// only for the permission check; the run gets their refs, as any value's.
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
	"maps"
	"regexp"
	"slices"
	"strings"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/authz"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/catalog"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/entitymatch"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/entitytemplate"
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
	// Where is what narrows Match for each run, nil for none. Selector
	// merges the two, so use that, not Match, to select entities.
	Where *Where
	// Discover is a field that also takes entities the user may only find,
	// found as the catalog's list finds them. Never with Requires.
	Discover bool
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
		Picker   json.RawMessage            `json:"picker"` // a picker field: ParsePickers reads it
		Entity   *entitymatch.Match         `json:"entity"`
		Multiple bool                       `json:"multiple"`
		MaxItems int                        `json:"maxItems"`
		Requires string                     `json:"requires"`
		Where    map[string]json.RawMessage `json:"where"`
		Discover bool                       `json:"discover"`
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		return nil, fmt.Errorf("spec.fields: %v", err)
	}
	if len(in) > maxFields {
		return nil, fmt.Errorf("spec.fields: at most %d", maxFields)
	}
	var rawEntities map[string]struct {
		Entity map[string]json.RawMessage `json:"entity"`
	}
	if err := json.Unmarshal(b, &rawEntities); err != nil {
		return nil, fmt.Errorf("spec.fields: %v", err)
	}
	out := make(map[string]Field, len(in))
	for name, f := range in {
		where := "spec.fields." + name
		switch {
		case !fieldNameRE.MatchString(name):
			return nil, fmt.Errorf("spec.fields: %q is not a field name", name)
		case f.Picker != nil && f.Entity != nil:
			return nil, fmt.Errorf("%s: entity and picker together: a field takes entities or a picker's values", where)
		case f.Picker != nil && (f.Requires != "" || f.Discover || f.Where != nil):
			return nil, fmt.Errorf("%s: requires, discover and where are for entity fields, not picker fields", where)
		case f.Picker != nil:
			continue // ParsePickers reads it
		case f.Entity == nil:
			return nil, fmt.Errorf("%s: entity or picker: required", where)
		case len(f.Entity.Kinds) == 0 || len(f.Entity.Kinds) > maxKinds:
			return nil, fmt.Errorf("%s.entity.kinds: 1 to %d kinds", where, maxKinds)
		case f.MaxItems < 0 || f.MaxItems > maxMaxItems:
			return nil, fmt.Errorf("%s.maxItems: 1 to %d", where, maxMaxItems)
		case f.Requires != "" && !permissionRE.MatchString(f.Requires):
			return nil, fmt.Errorf("%s.requires: %q is not a permission name, such as workflows.field.use", where, f.Requires)
		case f.Discover && f.Requires != "":
			return nil, fmt.Errorf("%s: discover and requires together: requires is asked of the entity in full, which a user who may only find it does not see", where)
		}
		for _, k := range f.Entity.Kinds {
			if !kindRE.MatchString(strings.ToLower(k)) {
				return nil, fmt.Errorf("%s.entity.kinds: %q is not a kind", where, k)
			}
		}
		if err := f.Entity.CheckWithFilter(); err != nil {
			return nil, fmt.Errorf("%s.entity: %v", where, err)
		}
		max := 1
		if f.Multiple {
			max = f.MaxItems
			if max == 0 {
				max = DefaultMaxItems
			}
		}
		field := Field{Name: name, Match: *f.Entity, Multiple: f.Multiple, MaxItems: max, Requires: f.Requires, Discover: f.Discover}
		if f.Where != nil {
			if field.Where, err = parseWhere(f.Where, rawEntities[name].Entity); err == nil {
				err = field.Where.sampleSelectors(field.Match)
			}
			if err != nil {
				return nil, fmt.Errorf("%s.%v", where, err)
			}
		}
		out[name] = field
	}
	for _, name := range slices.Sorted(maps.Keys(out)) {
		for _, read := range out[name].Reads() {
			r, ok := out[read]
			switch {
			case !ok:
				return nil, fmt.Errorf("spec.fields.%s.where: {entities.%s...}: %s is not an entity field of this Workflow", name, read, read)
			case r.Multiple:
				return nil, fmt.Errorf("spec.fields.%s.where: {entities.%s...}: %s is multiple, and a template reads one entity", name, read, read)
			case r.Discover:
				return nil, fmt.Errorf("spec.fields.%s.where: {entities.%s...}: %s discovers, and an entity the user may only find shows no fields", name, read, read)
			}
		}
	}
	if _, err := Order(out); err != nil {
		return nil, fmt.Errorf("spec.fields: %v", err)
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

// Order is the names of the fields in the order to resolve them: a field
// after each entity field its where selector takes a value of ({values.X}), the
// others by name. A field that depends on itself, or fields that depend on
// each other in a circle, are an error that names the circle, such as
// "SERVICE -> TEAM -> SERVICE depend on each other".
func Order(fields map[string]Field) ([]string, error) {
	names := make([]string, 0, len(fields))
	for name := range fields {
		names = append(names, name)
	}
	slices.Sort(names)
	var out, path []string
	done := map[string]bool{}
	var visit func(name string) error
	visit = func(name string) error {
		if i := slices.Index(path, name); i >= 0 {
			return fmt.Errorf("where goes in a circle, %s: a field cannot depend on itself, or on a field that depends on it", strings.Join(append(path[i:], name), " -> "))
		}
		if done[name] {
			return nil
		}
		path = append(path, name)
		for _, dep := range fields[name].DependsOn() {
			if _, ok := fields[dep]; ok {
				if err := visit(dep); err != nil {
					return err
				}
			}
		}
		path = path[:len(path)-1]
		done[name] = true
		out = append(out, name)
		return nil
	}
	for _, name := range names {
		if err := visit(name); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// Reader reads an entity as a person sees it, as catalog.Client's ReadAs
// does: catalog.ErrNotFound for one they may not read. A permission check
// about it names it by ref, and the permission provider reads it in full.
type Reader interface {
	ReadAs(ctx context.Context, ref, identity string) (json.RawMessage, error)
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
	// Refs are every entity, once each, as the catalog names them, in the
	// order of the fields' names and then their values, for
	// context.entities.
	Refs []string
	// Context is context.fields: field name to the entity (authz.Entity),
	// or to the list of them for a multiple field. The permission provider
	// reads them in full.
	Context map[string]any
	// Limited are the refs among Refs the person may only find, taken by a
	// field with Discover: for the engine's record of the run.
	Limited []string
	// AsUser is each field's entity as the person sees it, for a field that
	// takes one and does not discover, by field name: what templates read
	// of it ({entities.SERVICE.spec.system}), such as an engine's labels.
	AsUser map[string]*entitytemplate.Entity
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

// Check is the question whether the user may use the entity whose full ref
// is ref for the field: f.Requires on it, with the context workflow, field
// and, when there is one, target. The entities go by ref: the permission
// provider reads them in full. It is the one question the engine and the
// picker both ask. Call it only for a field with Requires.
func (f Field) Check(ref string, cx Context) authz.Check {
	facts := map[string]any{"field": f.Name}
	if r, ok := EntityRef(cx.Workflow); ok {
		facts["workflow"] = authz.Entity(r)
	}
	if r, ok := EntityRef(cx.Target); ok {
		facts["target"] = authz.Entity(r)
	}
	return authz.Check{
		Permission: f.Requires,
		Resource:   &authz.Resource{Type: "catalog-entity", Ref: ref},
		Context:    facts,
	}
}

// Denied is the problem to give for a value the user may not use for a field
// with Requires. It never says why: the rules behind it are not the user's
// to read.
func Denied(ref string) string {
	return fmt.Sprintf("you don't have permission to use %s for this field", ref)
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
	out := &Resolved{Values: map[string]string{}, Context: map[string]any{}, AsUser: map[string]*entitytemplate.Entity{}}
	problems := map[string]string{}
	order, err := Order(fields)
	if err != nil {
		return nil, nil, err
	}
	var target *entitytemplate.Entity
	if len(cx.Target) > 0 {
		target = new(entitytemplate.Entity)
		if err := json.Unmarshal(cx.Target, target); err != nil {
			return nil, nil, fmt.Errorf("workflowfields: the target is not an entity: %w", err)
		}
	}
	// text is what each field has so far, as a field that depends on it sees
	// it: an entity field's, once resolved, as its full refs.
	text := map[string]string{}
	for name, v := range values {
		if v != nil {
			if s, ok := v.(string); ok {
				text[name] = s
			} else {
				text[name] = fmt.Sprint(v)
			}
		}
	}
	type taken struct {
		refs    []string
		got     []string // as the catalog names them
		limited []string
	}
	all := map[string]taken{}
	// seen is each single field's entity as the person sees it, once
	// resolved, for the fields whose where reads it.
	seen := map[string]*entitytemplate.Entity{}
	var checks []authz.Check
	type asked struct{ name, ref string } // what each check is about
	var about []asked
	for _, name := range order {
		f := fields[name]
		v := values[name]
		if v == nil || v == "" {
			delete(text, name)
			continue
		}
		refs, problem := f.Refs(v)
		if problem != "" {
			problems[name] = problem
			delete(text, name)
			continue
		}
		sel, waiting, err := f.Selector(target, text, seen)
		switch {
		case slices.ContainsFunc(f.DependsOn(), func(dep string) bool { _, bad := problems[dep]; return bad }):
			// The field it depends on is already refused, and says why.
			delete(text, name)
			continue
		case err != nil:
			problem = "the form's other values leave nothing to take: " + err.Error()
		case len(waiting) > 0:
			problem = Waiting(waiting)
		}
		var got []string
		var limited []string
		var asUser *entitytemplate.Entity
		for _, ref := range refs {
			if problem != "" {
				break
			}
			raw, err := c.ReadAs(ctx, ref, identity)
			canonical, readable := ref, false
			switch {
			case errors.Is(err, catalog.ErrNotFound) && f.Discover:
				// Perhaps one they may only find: Find says, as the
				// picker's row did.
			case errors.Is(err, catalog.ErrNotFound):
				problem = fmt.Sprintf("no entity %s, or you don't have permission to read it", ref)
			case err != nil:
				return nil, nil, err
			default:
				readable = true
				if !f.Multiple {
					asUser = new(entitytemplate.Entity)
					if err := json.Unmarshal(raw, asUser); err != nil {
						return nil, nil, fmt.Errorf("workflowfields: the catalog answered something that is not an entity for %s: %w", ref, err)
					}
				}
				// Asked for the entity as it is, not as the value spelled it.
				var ok bool
				if canonical, ok = EntityRef(raw); !ok {
					return nil, nil, fmt.Errorf("workflowfields: the catalog answered something that is not an entity for %s", ref)
				}
			}
			if problem != "" {
				break
			}
			item, taken, err := f.Find(ctx, c, identity, canonical, sel)
			if err != nil {
				return nil, nil, err
			}
			if !taken {
				problem = fmt.Sprintf("%s is not one this field takes", ref)
				if !readable {
					// Not there, not theirs to find, or not taken look alike.
					problem = fmt.Sprintf("no entity %s, or you don't have permission to read it", ref)
				}
				break
			}
			if !readable {
				if !catalog.Limited(item) {
					// Readable after all, between the two questions: ask again.
					return nil, nil, fmt.Errorf("workflowfields: %s changed while it was read", ref)
				}
				// As the catalog names it, from the row they may find.
				var ok bool
				if canonical, ok = EntityRef(item); !ok {
					return nil, nil, fmt.Errorf("workflowfields: the catalog answered something that is not an entity for %s", ref)
				}
				limited = append(limited, canonical)
			}
			got = append(got, canonical)
		}
		if problem != "" {
			problems[name] = problem
			delete(text, name)
			continue
		}
		text[name] = strings.Join(refs, ",")
		if len(refs) == 0 {
			continue
		}
		if asUser != nil && len(limited) == 0 {
			seen[name] = asUser
		}
		all[name] = taken{refs, got, limited}
		if f.Requires != "" {
			for _, ref := range refs {
				checks = append(checks, f.Check(ref, cx))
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
	for _, name := range slices.Sorted(maps.Keys(fields)) {
		t, ok := all[name]
		if _, bad := problems[name]; bad || !ok {
			continue
		}
		f := fields[name]
		out.Values[name] = strings.Join(t.refs, ",")
		if f.Multiple {
			l := make([]any, len(t.got))
			for i, ref := range t.got {
				l[i] = authz.Entity(ref)
			}
			out.Context[name] = l
		} else {
			out.Context[name] = authz.Entity(t.got[0])
		}
		for _, ref := range t.got {
			if !slices.Contains(out.Refs, ref) {
				out.Refs = append(out.Refs, ref)
			}
		}
		for _, ref := range t.limited {
			if !slices.Contains(out.Limited, ref) {
				out.Limited = append(out.Limited, ref)
			}
		}
		if e := seen[name]; e != nil {
			out.AsUser[name] = e
		}
	}
	return out, problems, nil
}

// ReadEntities reads, as the person identity is, the entity each field of
// f.Reads holds in values, what the form gave the fields, for Selector, as
// a picker does before it offers anything. fields are the Workflow's. A
// field whose value is empty, not one ref, or an entity the person may not
// read is left out, so f waits on it. err is a catalog that cannot answer.
func (f Field) ReadEntities(ctx context.Context, r Reader, identity string, fields map[string]Field, values map[string]string) (map[string]*entitytemplate.Entity, error) {
	out := map[string]*entitytemplate.Entity{}
	for _, name := range f.Reads() {
		from, ok := fields[name]
		if !ok || values[name] == "" {
			continue
		}
		refs, problem := from.Refs(values[name])
		if problem != "" || len(refs) != 1 {
			continue
		}
		raw, err := r.ReadAs(ctx, refs[0], identity)
		if errors.Is(err, catalog.ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		seen := new(entitytemplate.Entity)
		if err := json.Unmarshal(raw, seen); err != nil {
			return nil, fmt.Errorf("workflowfields: the catalog answered something that is not an entity for %s: %w", refs[0], err)
		}
		out[name] = seen
	}
	return out, nil
}

// Waiting is the problem to give for a value of a field that waits on
// others (Selector's waitingOn): which field is empty, or that the run needs
// an entity.
func Waiting(waitingOn []string) string {
	var fields, lacking, target []string
	for _, w := range waitingOn {
		switch {
		case IsTarget(w):
			target = append(target, w)
		case strings.Contains(w, "."):
			lacking = append(lacking, w)
		default:
			fields = append(fields, w)
		}
	}
	switch {
	case len(fields) > 0:
		return "depends on " + strings.Join(fields, " and ") + ", which is empty"
	case len(lacking) > 0:
		field, of, _ := strings.Cut(lacking[0], ".")
		return "the entity in " + field + " has no " + of
	case len(target) > 0 && target[0] == Target:
		return "needs a target: the entity the run is for"
	default:
		return "needs " + strings.TrimPrefix(target[0], Target+".") + " of the entity the run is for"
	}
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

// Find asks the catalog, as the person identity is, whether the selector sel,
// the field's for the run (Selector), selects the entity ref names (a full
// ref, as Refs gives them), and answers the entity as they see it, the same
// as the picker shows for it. It asks with sel narrowed to the entity's
// namespace and name, so the catalog applies all of it for that person: me,
// my-groups, tiers, problems, not. ok is false for an entity that is not
// there, that the person may not read, or that the selector does not
// select: the three look alike, as they do to a user. The ref's kind is
// matched as the entity's kind ref (policy.rbac.kigumi) or as its kind alone
// (policy).
func (f Field) Find(ctx context.Context, q Querier, identity, ref string, sel entitymatch.Match) (raw json.RawMessage, ok bool, err error) {
	return f.find(ctx, q, identity, ref, sel, false)
}

// FindRow is Find with the item's "row" too, the picker.v1 suggestion the
// catalog's entity picker shows for it, for a picker that names the value.
func (f Field) FindRow(ctx context.Context, q Querier, identity, ref string, sel entitymatch.Match) (raw json.RawMessage, ok bool, err error) {
	return f.find(ctx, q, identity, ref, sel, true)
}

func (f Field) find(ctx context.Context, q Querier, identity, ref string, sel entitymatch.Match, rows bool) (raw json.RawMessage, ok bool, err error) {
	kind, rest, _ := strings.Cut(ref, ":")
	ns, name, _ := strings.Cut(rest, "/")
	m, ok := pinned(sel, ns, name)
	if !ok {
		return nil, false, nil
	}
	page, err := q.QueryEntities(ctx, identity, catalog.Select{Selector: m, Limit: maxFind, Discover: f.Discover, Rows: rows})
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

// pinned is the selector sel narrowed to the namespace and name given.
// Patterns are globs, so the narrowing is the entity's own namespace and
// name when some pattern of the field takes them (or it has none), and
// nothing, false, when none does. Nothing else changes, so what the
// selector says about kinds, tiers, owners and the rest still holds.
func pinned(m entitymatch.Match, ns, name string) (entitymatch.Match, bool) {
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
