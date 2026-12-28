package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"maps"
	"slices"
	"strings"

	"cel.dev/cel-go/common/ast"
	"cel.dev/cel-go/common/types"
)

// What a condition reads of the resource, so that the catalog, which asks
// about thousands of entities at once, need not send each one whole.

// resourceVar is the condition variable with the resource's attributes.
const resourceVar = "resource"

// reads are paths into the resource's attributes, such as spec.owner, each
// with everything below it; all is the whole of them.
type reads struct {
	all   bool
	paths map[string]bool
	ref   map[string]bool // the parts of its ref: kind, namespace, name
	named map[string]bool // refs selectors name, whose resources are told apart
}

// maxNamedRefs is how many refs an answer lists; with more, every resource
// is told apart.
const maxNamedRefs = 1000

func (r *reads) addRef(parts ...string) {
	if r.ref == nil {
		r.ref = map[string]bool{}
	}
	for _, p := range parts {
		r.ref[p] = true
	}
}

// addSelector adds what a selector looks at.
func (r *reads) addSelector(sel *Selector) {
	if sel == nil {
		return
	}
	if len(sel.Kinds) > 0 {
		r.addRef("kind")
	}
	if len(sel.Namespaces) > 0 {
		r.addRef("namespace")
	}
	for _, ref := range sel.Refs {
		if r.named == nil {
			r.named = map[string]bool{}
		}
		r.named[ref] = true
	}
}

// addAll adds what o reads.
func (r *reads) addAll(o reads) {
	r.all = r.all || o.all
	for p := range o.paths {
		r.add(strings.Split(p, "."))
	}
	for p := range o.ref {
		r.addRef(p)
	}
}

// refList is the parts of the ref, never nil, and the refs named, in order.
func (r *reads) refList() (parts, named []string) {
	if len(r.named) > maxNamedRefs {
		return []string{"kind", "name", "namespace"}, nil
	}
	return append([]string{}, slices.Sorted(maps.Keys(r.ref))...), slices.Sorted(maps.Keys(r.named))
}

func (r *reads) add(path []string) {
	// A key with a dot, such as an annotation's, ends the path above it:
	// written as a path it would read as two.
	if i := slices.IndexFunc(path, func(s string) bool { return s == "" || strings.Contains(s, ".") }); i >= 0 {
		path = path[:i]
	}
	if len(path) == 0 {
		r.all = true
		return
	}
	if r.paths == nil {
		r.paths = map[string]bool{}
	}
	r.paths[strings.Join(path, ".")] = true
}

// list is the paths in order, without those below another; nil for all.
func (r *reads) list() []string {
	if r.all {
		return nil
	}
	out := []string{}
	for p := range r.paths {
		covered := false
		for q := range r.paths {
			covered = covered || strings.HasPrefix(p, q+".")
		}
		if !covered {
			out = append(out, p)
		}
	}
	slices.Sort(out)
	return out
}

// visit adds what e reads of the resource.
func (r *reads) visit(e ast.Expr) {
	if path, ok := resourcePath(e); ok {
		r.add(path)
		return
	}
	switch e.Kind() {
	case ast.IdentKind:
		if e.AsIdent() == "resourceRef" {
			r.addRef("kind", "namespace", "name")
		}
	case ast.CallKind:
		c := e.AsCall()
		if c.FunctionName() == withinFn {
			r.all = true // it reads the entity's relations and its name
			r.addRef("kind", "namespace", "name")
		}
		if c.IsMemberFunction() {
			r.visit(c.Target())
		}
		for _, a := range c.Args() {
			r.visit(a)
		}
	case ast.SelectKind:
		r.visit(e.AsSelect().Operand())
	case ast.ListKind:
		for _, x := range e.AsList().Elements() {
			r.visit(x)
		}
	case ast.MapKind:
		for _, x := range e.AsMap().Entries() {
			r.visit(x.AsMapEntry().Key())
			r.visit(x.AsMapEntry().Value())
		}
	case ast.StructKind:
		for _, x := range e.AsStruct().Fields() {
			r.visit(x.AsStructField().Value())
		}
	case ast.ComprehensionKind:
		c := e.AsComprehension()
		for _, x := range []ast.Expr{c.IterRange(), c.AccuInit(), c.LoopCondition(), c.LoopStep(), c.Result()} {
			r.visit(x)
		}
	}
}

// resourcePath is the path e names in the resource, by fields and by keys
// written out: resource.spec.owner, resource.?spec.?owner,
// resource["spec"]["owner"]. ok is false for anything else.
func resourcePath(e ast.Expr) (path []string, ok bool) {
	switch e.Kind() {
	case ast.IdentKind:
		return nil, e.AsIdent() == resourceVar
	case ast.SelectKind:
		if path, ok = resourcePath(e.AsSelect().Operand()); ok {
			return append(path, e.AsSelect().FieldName()), true
		}
	case ast.CallKind:
		c := e.AsCall()
		switch c.FunctionName() {
		case "_[_]", "_[?_]", "_?._":
		default:
			return nil, false
		}
		if len(c.Args()) != 2 || c.Args()[1].Kind() != ast.LiteralKind {
			return nil, false
		}
		key, isString := c.Args()[1].AsLiteral().(types.String)
		if !isString {
			return nil, false
		}
		if path, ok = resourcePath(c.Args()[0]); ok {
			return append(path, string(key)), true
		}
	}
	return nil, false
}

// revisionOf names what a set decides by: replicas that loaded the same
// answer the same, and any change answers another.
func revisionOf(parts ...any) string {
	h := sha256.New()
	enc := json.NewEncoder(h)
	for _, p := range parts {
		_ = enc.Encode(p) // strings, and lists and maps of them
	}
	return hex.EncodeToString(h.Sum(nil)[:16])
}
