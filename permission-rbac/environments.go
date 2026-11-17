package main

import (
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/celx"
)

// environmentFeed is the catalog's Environments, by tier, which tier reads.
var environmentFeed = &feed{
	kind: "environment", title: "Environment", fn: celx.TierFn,
	unavailable: "tier is an error for an entity that names an environment, so deny rules that ask deny and allow rules that ask grant nothing",
	parse: func(spec map[string]any) (any, error) {
		t, _ := spec["tier"].(string)
		return t, celx.CheckTier(t)
	},
}

// envTier is the tier of the Environment r names, for celx.TierBinding.
func (ps *PolicySet) envTier(r string) (string, error) {
	v, err := ps.lookup(environmentFeed, r)
	if err != nil {
		return "", err
	}
	return v.(string), nil
}
