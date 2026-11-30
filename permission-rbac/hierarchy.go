package main

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync"

	"cel.dev/cel-go/cel"
	"cel.dev/cel-go/common/types"
	"cel.dev/cel-go/common/types/ref"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/catalog"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/celx"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/logs"
)

// withinFn is the condition function saying whether an entity is inside
// the entity a ref names, at any depth: celx's, with within(s) of the
// resource; see PolicySet.withinBinding.
const withinFn = celx.WithinFn

// entityResource is the resource type of a catalog entity.
const entityResource = "catalog-entity"

// hierarchyFeed is the catalog's hierarchy, as catalog.v1 listAncestors
// answers it: what each entity is inside, which within reads. It is the
// catalog's, so within agrees with a selector's within.
var hierarchyFeed = &feed{
	kind: "ancestor", title: "Ancestor", fn: withinFn,
	unavailable: "within is an error, so deny rules that call it deny and allow rules that call it grant nothing",
	fetch:       (*coreClient).hierarchy,
	known: func(set feedSet, ref string) error {
		if _, ok := set[ref]; !ok {
			return errors.New("nothing in the catalog is inside it")
		}
		return nil
	},
}

// hierarchyCache is the last listAncestors answer, asked again with its
// ETag.
type hierarchyCache struct {
	mu   sync.Mutex
	last *catalog.Hierarchy
}

// hierarchy fetches listAncestors as the plugin: every entity on the
// hierarchy, by ref, with what it is inside. key is the answer's ETag.
func (c *coreClient) hierarchy(ctx context.Context) (feedSet, string, bool, error) {
	c.hc.mu.Lock()
	defer c.hc.mu.Unlock()
	hc := c.client
	if hc == nil {
		hc = &http.Client{Timeout: catalogRequestTimeout, Transport: logs.Transport(nil)}
	}
	h, err := (&catalog.Client{Core: c.base, Token: c.token, HTTP: hc}).Hierarchy(ctx, c.hc.last)
	if errors.Is(err, catalog.ErrNoCatalog) {
		return nil, "", false, errors.New("no catalog.v1 provider, or one older than listAncestors")
	}
	if err != nil {
		return nil, "", false, err
	}
	c.hc.last = h
	set := make(feedSet, len(h.Ancestors))
	for ref, as := range h.Ancestors {
		set[ref] = feedEntry{v: as}
	}
	return set, h.ETag, h.Complete, nil
}

// ancestors answers what the entity a full ref names is inside, from the
// catalog's hierarchy, for celx's within: nil for one inside nothing or
// not there, an error while the hierarchy is unavailable.
func (ps *PolicySet) ancestors(ref string) ([]string, error) {
	if ps == nil || ps.feedData[hierarchyFeed] == nil {
		return nil, errors.New("the catalog's hierarchy is unavailable")
	}
	as, _ := ps.feedData[hierarchyFeed][strings.ToLower(ref)].v.([]string)
	return as, nil
}

// withinBinding binds within for the check c: celx's within(e, s) and
// within(r, s), and within(s), which is within(resource, s) for a catalog
// entity resource and false for any other. What holds the resource is read
// from its own relations in the check, which are current, and what holds
// those from the catalog's hierarchy, as of the last poll. A bad ref, and
// any while the hierarchy is unavailable, are errors.
func (ps *PolicySet) withinBinding(c Check) cel.LateBoundFunction {
	shared := celx.WithinBinding(ps.ancestors)
	return func(name string, args ...ref.Val) ref.Val {
		if len(args) == 2 {
			return shared(name, args...)
		}
		s := string(args[0].(types.String))
		if _, err := celx.WithinRef(s); err != nil {
			return types.NewErr("%s", err.Error())
		}
		if _, err := ps.ancestors(""); err != nil {
			return types.NewErr("within(%q): %s", s, err.Error())
		}
		if c.Resource == nil || c.Resource.Type != entityResource {
			return types.False
		}
		var e ref.Val = types.String(c.Resource.Ref)
		if _, ok := c.Resource.Attributes["relations"]; ok {
			e = types.DefaultTypeAdapter.NativeToValue(c.Resource.Attributes)
		}
		return shared(name, e, args[0])
	}
}
