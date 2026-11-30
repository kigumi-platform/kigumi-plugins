package celx

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"cel.dev/cel-go/cel"
	"cel.dev/cel-go/common/types"
	"cel.dev/cel-go/common/types/ref"
	"cel.dev/cel-go/common/types/traits"

	catalogspec "kigumi.sadman.xyz/kigumi/spec/catalog"
)

// WithinFn is the name of the within function, which a plugin binds for
// each evaluation with WithinBinding.
const WithinFn = "within"

// Within declares within(e, s) of an entity and within(r, s) of an entity
// ref, bound late: see WithinBinding.
func Within() cel.EnvOption {
	strMap := cel.MapType(cel.StringType, cel.DynType)
	return cel.Function(WithinFn,
		cel.Overload("within_map_string", []*cel.Type{strMap, cel.StringType}, cel.BoolType, cel.LateFunctionBinding()),
		cel.Overload("within_string_string", []*cel.Type{cel.StringType, cel.StringType}, cel.BoolType, cel.LateFunctionBinding()))
}

// Ancestors answers what the entity a full ref names is inside, the full
// refs in lower case of the entities its chain of containment reaches at
// any depth, as the catalog's listAncestors does: nil for one inside
// nothing, or that is not there; an error when that cannot be told, such
// as the catalog's hierarchy being unavailable.
type Ancestors func(ref string) ([]string, error)

// WithinBinding binds within for one evaluation, to what ancestors says.
//
// within(e, s) of a catalog entity as JSON is whether it is inside the
// entity s names, at any depth: what holds it is read from its own
// relations (partOf and childOf, catalogspec.Containment), which are as
// current as e, and what holds those from ancestors; an e without
// relations is looked up by its ref. Not the entity itself. within(r, s)
// is that of the entity the ref r names, by ancestors alone. s, and r,
// must name their kind; without a namespace they are in default. A ref
// that does not is an error, and so is any ancestors cannot tell.
func WithinBinding(ancestors Ancestors) cel.LateBoundFunction {
	return func(_ string, args ...ref.Val) ref.Val {
		in, err := within(args[0], args[1], ancestors)
		if err != nil {
			return types.NewErr("%s", err.Error())
		}
		return types.Bool(in)
	}
}

func within(e, s ref.Val, ancestors Ancestors) (bool, error) {
	target, err := WithinRef(string(s.(types.String)))
	if err != nil {
		return false, err
	}
	inside := func(r string) (bool, error) {
		as, err := ancestors(r)
		if err != nil {
			return false, fmt.Errorf("within(%q, %q): %w", r, target, err)
		}
		return slices.Contains(as, target), nil
	}
	if r, ok := e.(types.String); ok {
		full, err := WithinRef(string(r))
		if err != nil {
			return false, err
		}
		return inside(full)
	}
	m, _ := e.(traits.Mapper)
	if m == nil {
		return false, errors.New("within: not an entity")
	}
	rels, ok := m.Find(types.String("relations"))
	if !ok {
		self := strings.ToLower(catalogspec.KindRefOf(str(e, "apiVersion"), str(e, "kind")) + ":" + cmpOr(str(e, "metadata", "namespace"), "default") + "/" + str(e, "metadata", "name"))
		return inside(self)
	}
	l, _ := rels.(traits.Lister)
	if l == nil {
		return false, errors.New("within: relations is not a list")
	}
	for it := l.Iterator(); it.HasNext() == types.True; {
		rel := it.Next()
		if !slices.Contains(catalogspec.Containment, str(rel, "type")) {
			continue
		}
		parent := strings.ToLower(str(rel, "targetRef"))
		if parent == target {
			return true, nil
		}
		if parent == "" {
			continue
		}
		if ok, err := inside(parent); err != nil || ok {
			return ok, err
		}
	}
	return false, nil
}

// WithinRef is the full ref, in lower case, s names for within: it must
// name its kind, such as domain:commerce; without a namespace it is in
// default.
func WithinRef(s string) (string, error) {
	k, rest, ok := strings.Cut(strings.TrimSpace(s), ":")
	if !ok || k == "" || rest == "" || strings.Contains(rest, ":") || strings.Count(rest, "/") > 1 || strings.HasPrefix(rest, "/") || strings.HasSuffix(rest, "/") {
		return "", fmt.Errorf("within: %q is not a ref with its kind, such as domain:commerce", s)
	}
	if !strings.Contains(rest, "/") {
		rest = "default/" + rest
	}
	return strings.ToLower(k + ":" + rest), nil
}

func cmpOr(s, d string) string {
	if s == "" {
		return d
	}
	return s
}
