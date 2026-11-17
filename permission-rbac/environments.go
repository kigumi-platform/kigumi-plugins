package main

import (
	"fmt"
	"slices"
	"strings"

	"cel.dev/cel-go/common/types"
	"cel.dev/cel-go/common/types/ref"
	"cel.dev/cel-go/common/types/traits"

	catalogspec "kigumi.sadman.xyz/kigumi/spec/catalog"
)

// tierFn is the condition function giving an entity's tier; see
// PolicySet.tier.
const tierFn = "tier"

// environmentFeed is the catalog's Environments, by tier, which tier reads.
var environmentFeed = &feed{
	kind: "environment", title: "Environment", fn: tierFn,
	unavailable: "tier is an error for an entity that names an environment, so deny rules that ask deny and allow rules that ask grant nothing",
	parse: func(spec map[string]any) (any, error) {
		t, _ := spec["tier"].(string)
		return t, checkTier(t)
	},
}

func checkTier(t string) error {
	if !slices.Contains(catalogspec.Tiers, t) {
		return fmt.Errorf("tier %q is not one of %s", t, strings.Join(catalogspec.Tiers, ", "))
	}
	return nil
}

// tier is the tier of e: of a catalog entity as JSON, an Environment's
// own, else that of the Environment its spec.environment names, else ""
// for one that names none; of a string, that of the Environment it names,
// a ref as ref() reads it with kind environment, "" for "". An Environment
// the catalog does not have, and one without a usable tier, are errors: a
// deny rule that asks then denies, a rule that grants grants nothing.
func (ps *PolicySet) tier(e ref.Val) (string, error) {
	if s, ok := e.(types.String); ok {
		return ps.envTier(string(s))
	}
	if slices.Contains(catalogspec.CoreAPIVersions(), str(e, "apiVersion")) && str(e, "kind") == "Environment" {
		t := str(e, "spec", "tier")
		if err := checkTier(t); err != nil {
			return "", fmt.Errorf("tier(): environment %s: %v", str(e, "metadata", "name"), err)
		}
		return t, nil
	}
	return ps.envTier(str(e, "spec", "environment"))
}

// envTier is the tier of the Environment s names, "" for "".
func (ps *PolicySet) envTier(s string) (string, error) {
	if s == "" {
		return "", nil
	}
	v, err := ps.lookup(environmentFeed, s)
	if err != nil {
		return "", fmt.Errorf("tier(%q): %w", s, err)
	}
	return v.(string), nil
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
