package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
)

const groupsSource = "catalog:groups"

// groupTree maps each group ref to the refs of its child groups, as catalog.v1
// reports them through childOf relations. It may contain cycles.
type groupTree map[string][]string

// hash identifies a tree, to notice hierarchy changes.
func (t groupTree) hash() string {
	b, _ := json.Marshal(t) // map keys are sorted, children were sorted on fetch
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// descendants adds to out every group at most depth levels below root (a child
// is one level). Each group is visited once per root, so cycles end.
func (t groupTree) descendants(root string, depth int, out map[string]bool) {
	seen := map[string]bool{root: true}
	level := []string{root}
	for d := 0; d < depth && len(level) > 0; d++ {
		var next []string
		for _, g := range level {
			for _, c := range t[g] {
				if !seen[c] {
					seen[c] = true
					out[c] = true
					next = append(next, c)
				}
			}
		}
		level = next
	}
}

// expansion is what a binding or rule with an inheritDepth matches beyond its
// listed subjects: the descendant groups of its group subjects or, when the
// hierarchy is unknown for a deny rule, any identity with a group. Nil matches
// nothing more.
type expansion struct {
	groups   map[string]bool
	anyGroup bool
}

func (x *expansion) matches(groups []string) bool {
	if x == nil {
		return false
	}
	if x.anyGroup && len(groups) > 0 {
		return true
	}
	for _, g := range groups {
		if x.groups[g] {
			return true
		}
	}
	return false
}

// expand works out the expansion of subjects at depth. Without a tree an allow
// falls back to the listed groups only and a deny to every group member, so a
// missing hierarchy never lets anyone through.
func expand(subjects []string, depth int, tree groupTree, deny bool) *expansion {
	if depth == 0 {
		return nil
	}
	var roots []string
	for _, s := range subjects {
		if strings.HasPrefix(s, "group:") {
			roots = append(roots, s)
		}
	}
	if len(roots) == 0 {
		return nil
	}
	if tree == nil {
		if deny {
			return &expansion{anyGroup: true}
		}
		return nil
	}
	x := &expansion{groups: map[string]bool{}}
	for _, r := range roots {
		tree.descendants(r, depth, x.groups)
	}
	return x
}

// needsGroups reports whether any binding or rule has an inheritDepth, or a
// condition reads ownerDepth.
func (ps *PolicySet) needsGroups() bool {
	if ps == nil {
		return false
	}
	if ps.usesOwner {
		return true
	}
	for _, b := range ps.Bindings {
		if b.InheritDepth > 0 {
			return true
		}
	}
	for _, p := range ps.Policies {
		for _, r := range p.Rules {
			if r.InheritDepth > 0 {
				return true
			}
		}
	}
	return false
}

// expandInherited precomputes, before the set is published, the groups each
// binding and rule with an inheritDepth matches, and each group's parents for
// ownerDepth. tree is nil when the hierarchy is unavailable.
func (ps *PolicySet) expandInherited(tree groupTree) {
	ps.parents = map[string][]string{}
	for parent, children := range tree {
		for _, c := range children {
			ps.parents[c] = append(ps.parents[c], parent)
		}
	}
	for _, b := range ps.Bindings {
		b.Expanded = expand(b.Subjects, b.InheritDepth, tree, false)
	}
	for _, p := range ps.Policies {
		for _, r := range p.Rules {
			r.Expanded = expand(r.Subjects, r.InheritDepth, tree, r.Effect == "deny")
		}
	}
}

// groupTree lists every group of the catalog, in all namespaces, and returns
// the hierarchy their childOf relations describe and whether the catalog's
// answer was complete.
func (c *coreClient) groupTree(ctx context.Context) (groupTree, bool, error) {
	es, complete, probs, err := c.list(ctx, "group", nil)
	if errors.Is(err, errNoCatalogProvider) {
		return nil, false, errors.New("no catalog.v1 provider")
	}
	if err != nil {
		return nil, false, err
	}
	if len(probs) > 0 {
		return nil, false, fmt.Errorf("%s: %s", probs[0].Source, probs[0].Message)
	}
	tree := groupTree{}
	for _, e := range es {
		for _, r := range e.Relations {
			if r.Type == "childOf" {
				parent := lowerKind(r.TargetRef)
				tree[parent] = append(tree[parent], e.ref())
			}
		}
	}
	for _, cs := range tree {
		sort.Strings(cs)
	}
	return tree, complete, nil
}
