// Package celx is the CEL that kigumi's expressions share, so every plugin
// that takes CEL offers the same functions, meaning the same: CEL's
// standard ones, its strings extension, ref, which normalizes an entity
// ref as catalog.v1 does, tier, which reads an entity's tier from its
// Environment, and within, which says whether an entity is inside another
// at any depth. A plugin builds its environment from Options with its own
// variables, and binds tier and within for each evaluation to the
// Environments and the hierarchy it has. guides/expressions.md lists the functions, from a test that runs
// each of its examples.
package celx

import (
	"fmt"
	"slices"
	"strings"

	"cel.dev/cel-go/cel"
	"cel.dev/cel-go/common/types"
	"cel.dev/cel-go/common/types/ref"
	"cel.dev/cel-go/common/types/traits"
	"cel.dev/cel-go/ext"

	catalogspec "kigumi.sadman.xyz/kigumi/spec/catalog"
)

// CostLimit bounds the work one expression may do per evaluation.
const CostLimit = 10000

// TierFn is the name of the tier function, which a plugin binds for each
// evaluation with TierBinding.
const TierFn = "tier"

// Options are the CEL every kigumi expression has: optional types, the
// strings extension at a fixed version, so an upgrade of cel-go changes
// nothing by itself, ref, tier and within.
func Options() []cel.EnvOption {
	return []cel.EnvOption{cel.OptionalTypes(), ext.Strings(ext.StringsVersion(stringsVersion)), Ref(), Tier(), Within()}
}

// stringsVersion is the version of CEL's strings extension: 5 has cost
// estimates, so its functions count toward CostLimit.
const stringsVersion = 5

// Ref declares ref(s, defaultKind), which normalizes an entity ref as
// NormalizeRef does.
func Ref() cel.EnvOption {
	return cel.Function("ref",
		cel.Overload("ref_string_string", []*cel.Type{cel.StringType, cel.StringType}, cel.StringType,
			cel.BinaryBinding(func(s, kind ref.Val) ref.Val {
				return types.String(NormalizeRef(string(s.(types.String)), string(kind.(types.String))))
			})))
}

// Tier declares tier(e) of an entity and tier(s) of an Environment ref,
// bound late: see TierBinding.
func Tier() cel.EnvOption {
	strMap := cel.MapType(cel.StringType, cel.DynType)
	return cel.Function(TierFn,
		cel.Overload("tier_map", []*cel.Type{strMap}, cel.StringType, cel.LateFunctionBinding()),
		cel.Overload("tier_string", []*cel.Type{cel.StringType}, cel.StringType, cel.LateFunctionBinding()))
}

// TierBinding binds tier for one evaluation. envTier answers the tier of
// the Environment a full ref names, or why there is none, such as the
// catalog not having it.
//
// tier(e) of a catalog entity as JSON is an Environment's own tier, else
// that of the Environment its spec.environment names, else "" for one that
// names none; tier(s) is that of the Environment s names, a ref as ref()
// reads it with kind environment, and "" for "". An Environment that is
// not there, and one without a usable tier, are errors.
func TierBinding(envTier func(ref string) (string, error)) cel.LateBoundFunction {
	return func(_ string, args ...ref.Val) ref.Val {
		t, err := tierOf(args[0], envTier)
		if err != nil {
			return types.NewErr("%s", err.Error())
		}
		return types.String(t)
	}
}

func tierOf(e ref.Val, envTier func(string) (string, error)) (string, error) {
	if s, ok := e.(types.String); ok {
		return refTier(string(s), envTier)
	}
	if slices.Contains(catalogspec.CoreAPIVersions(), str(e, "apiVersion")) && str(e, "kind") == "Environment" {
		t := str(e, "spec", "tier")
		if err := CheckTier(t); err != nil {
			return "", fmt.Errorf("tier(): environment %s: %v", str(e, "metadata", "name"), err)
		}
		return t, nil
	}
	return refTier(str(e, "spec", "environment"), envTier)
}

func refTier(s string, envTier func(string) (string, error)) (string, error) {
	if s == "" {
		return "", nil
	}
	r := NormalizeRef(s, "environment")
	kind, _, ok := strings.Cut(r, ":")
	switch {
	case r == "" || !ok || strings.Count(r, "/") != 1 || strings.Count(r, ":") != 1:
		return "", fmt.Errorf("tier(%q): not an Environment ref", s)
	case kind != "environment":
		return "", fmt.Errorf("tier(%q): %s is not an Environment", s, r)
	}
	t, err := envTier(r)
	if err != nil {
		return "", fmt.Errorf("tier(%q): %w", s, err)
	}
	return t, nil
}

// CheckTier says why t is not one of the contract's tiers.
func CheckTier(t string) error {
	if !slices.Contains(catalogspec.Tiers, t) {
		return fmt.Errorf("tier %q is not one of %s", t, strings.Join(catalogspec.Tiers, ", "))
	}
	return nil
}

// str is the string at path in v, or "" when there is none.
func str(v ref.Val, path ...string) string {
	for _, k := range path {
		m, ok := v.(traits.Mapper)
		if !ok {
			return ""
		}
		if v, ok = m.Find(types.String(k)); !ok {
			return ""
		}
	}
	s, _ := v.(types.String)
	return string(s)
}

// NormalizeRef normalizes an entity ref like catalog.v1: the kind is
// lowercased, a missing kind takes defaultKind and a missing namespace
// becomes "default". An empty input or empty name yields "".
func NormalizeRef(s, defaultKind string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	kind := defaultKind
	if k, rest, ok := strings.Cut(s, ":"); ok {
		if k != "" {
			kind = k
		}
		s = rest
	}
	ns, name, ok := strings.Cut(s, "/")
	if !ok {
		ns, name = "default", s
	}
	if name == "" {
		return ""
	}
	return strings.ToLower(kind) + ":" + ns + "/" + name
}
