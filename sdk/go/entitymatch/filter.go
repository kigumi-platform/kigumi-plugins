package entitymatch

import (
	"fmt"
	"slices"
	"sync"

	"cel.dev/cel-go/cel"
	"cel.dev/cel-go/common/ast"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/celx"
)

// MaxFilter is the longest filter, in characters, as selector.yml has it.
const MaxFilter = 2000

// maxCachedFilters bounds how many compiled filters are kept.
const maxCachedFilters = 256

// filterEnv is the CEL a filter has: celx's functions, the entity as
// catalog.v1 answers it, and the user, a map with ref and groups, or null
// when the caller has no verified user.
var filterEnv = sync.OnceValues(func() (*cel.Env, error) {
	return cel.NewEnv(append(celx.Options(),
		cel.Variable("entity", cel.MapType(cel.StringType, cel.DynType)),
		cel.Variable("user", cel.DynType))...)
})

// filterProg is a compiled filter.
type filterProg struct {
	prog     cel.Program
	usesUser bool
}

// filters keeps compiled filters by source, so a filter that many
// entities, or many requests, are tested with is compiled once.
var filters = struct {
	sync.Mutex
	m map[string]*filterProg
}{m: map[string]*filterProg{}}

// compileFilter compiles src, or says why it cannot be a filter: it does
// not compile, or it does not give a bool.
func compileFilter(src string) (*filterProg, error) {
	filters.Lock()
	f, ok := filters.m[src]
	filters.Unlock()
	if ok {
		return f, nil
	}
	if len(src) > MaxFilter {
		return nil, fmt.Errorf("at most %d characters", MaxFilter)
	}
	env, err := filterEnv()
	if err != nil {
		return nil, err
	}
	checked, iss := env.Compile(src)
	if iss != nil && iss.Err() != nil {
		return nil, iss.Err()
	}
	if t := checked.OutputType(); !t.IsAssignableType(cel.BoolType) && !t.IsAssignableType(cel.DynType) {
		return nil, fmt.Errorf("must give a bool, not %s", t)
	}
	f = &filterProg{}
	ast.PreOrderVisit(checked.NativeRep().Expr(), ast.NewExprVisitor(func(e ast.Expr) {
		f.usesUser = f.usesUser || e.Kind() == ast.IdentKind && e.AsIdent() == "user"
	}))
	if f.prog, err = env.Program(checked, cel.CostLimit(celx.CostLimit)); err != nil {
		return nil, err
	}
	filters.Lock()
	if len(filters.m) >= maxCachedFilters {
		for k := range filters.m { // any one: the cache only has to stay small
			delete(filters.m, k)
			break
		}
	}
	filters.m[src] = f
	filters.Unlock()
	return f, nil
}

// HasFilter reports whether m, or an entry of its not, has a filter.
func (m *Match) HasFilter() bool {
	return m.uses(func(n *Match) bool { return n.Filter != "" })
}

// WithoutFilters is a match that selects every entity m does, and perhaps
// more: m without its filter, and without the entries of its not that have
// one, which could leave out less than they say. A caller that can tell an
// entity's view of the user only later uses it to narrow down first, then
// applies m itself.
func (m Match) WithoutFilters() Match {
	m.Filter = ""
	m.Not = slices.DeleteFunc(slices.Clone(m.Not), func(n Match) bool { return n.Filter != "" })
	return m
}

// usesUserVar reports whether m, or an entry of its not, has a filter that
// reads user.
func (m *Match) usesUserVar() bool {
	return m.uses(func(n *Match) bool {
		if n.Filter == "" {
			return false
		}
		f, err := compileFilter(n.Filter)
		return err == nil && f.usesUser
	})
}

// filterHolds evaluates the filter of m, if it has one, for e and who. It
// fails closed: a filter that does not compile, errors, costs more than
// celx.CostLimit or does not give a bool holds for no entity.
func (m *Match) filterHolds(e Entity, who *Identity) bool {
	if m.Filter == "" {
		return true
	}
	f, err := compileFilter(m.Filter)
	if err != nil {
		return false
	}
	var user any
	if who != nil {
		groups := who.groups(m.GroupDepth)
		user = map[string]any{"ref": normalizeRef(who.Ref, ""), "groups": slices.Clone(groups)}
	}
	envTier := e.EnvTier
	if envTier == nil {
		envTier = func(string) (string, error) { return "", fmt.Errorf("the tier of an environment is not known here") }
	}
	ancestors := e.AncestorsOf
	if ancestors == nil {
		ancestors = func(string) ([]string, error) { return nil, fmt.Errorf("what an entity is inside is not known here") }
	}
	vars, err := cel.FunctionVars(map[string]any{"entity": e.doc(), "user": user},
		map[string]cel.LateBoundFunction{celx.TierFn: celx.TierBinding(envTier), celx.WithinFn: celx.WithinBinding(ancestors)})
	if err != nil {
		return false
	}
	out, _, err := f.prog.Eval(vars)
	if err != nil {
		return false
	}
	ok, isBool := out.Value().(bool)
	return isBool && ok
}

// doc is the entity as catalog.v1 answers it, which is what a filter reads:
// apiVersion, kind, metadata, spec and relations. An entity made without
// its metadata has the name, namespace, labels, annotations and tags that
// it has.
func (e Entity) doc() map[string]any {
	meta := e.Metadata
	if meta == nil {
		labels, annotations := map[string]any{}, map[string]any{}
		for k, v := range e.Labels {
			labels[k] = v
		}
		for k, v := range e.Annotations {
			annotations[k] = v
		}
		tags := make([]any, len(e.Tags))
		for i, t := range e.Tags {
			tags[i] = t
		}
		meta = map[string]any{"name": e.Name, "namespace": e.Namespace, "labels": labels, "annotations": annotations, "tags": tags}
	}
	spec := e.Spec
	if spec == nil {
		spec = map[string]any{}
	}
	rels := make([]any, len(e.Relations))
	for i, r := range e.Relations {
		rels[i] = map[string]any{"type": r.Type, "targetRef": r.Target}
	}
	return map[string]any{"apiVersion": e.APIVersion, "kind": e.Kind, "metadata": meta, "spec": spec, "relations": rels}
}
