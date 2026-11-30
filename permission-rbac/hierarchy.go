package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"

	catalogspec "kigumi.sadman.xyz/kigumi/spec/catalog"
)

// withinFn is the condition function saying whether the resource, a
// catalog entity, is inside the entity a ref names, at any depth; see
// PolicySet.within.
const withinFn = "within"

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

// hierarchyCache is the last listAncestors answer and its ETag, asked
// again with If-None-Match.
type hierarchyCache struct {
	mu       sync.Mutex
	tag      string
	set      feedSet
	complete bool
}

// hierarchy fetches listAncestors as the plugin: every entity on the
// hierarchy, by ref, with what it is inside. key is the answer's ETag.
func (c *coreClient) hierarchy(ctx context.Context) (feedSet, string, bool, error) {
	c.hc.mu.Lock()
	defer c.hc.mu.Unlock()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.base+"/_kigumi/cap/catalog.v1/ancestors", nil)
	if err != nil {
		return nil, "", false, err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	if c.hc.tag != "" {
		req.Header.Set("If-None-Match", c.hc.tag)
	}
	hc := c.client
	if hc == nil {
		hc = &http.Client{Timeout: catalogRequestTimeout}
	}
	resp, err := hc.Do(req)
	if err != nil {
		return nil, "", false, err
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusNotModified:
		return c.hc.set, c.hc.tag, c.hc.complete, nil
	case http.StatusOK:
	case http.StatusNotFound:
		return nil, "", false, errors.New("no catalog.v1 provider, or one older than listAncestors")
	default:
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return nil, "", false, fmt.Errorf("catalog answered %s: %s", resp.Status, strings.TrimSpace(string(b)))
	}
	var ans struct {
		Items []struct {
			Ref       string   `json:"ref"`
			Ancestors []string `json:"ancestors"`
		} `json:"items"`
		Complete bool `json:"complete"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&ans); err != nil {
		return nil, "", false, fmt.Errorf("catalog fetch failed: bad response: %w", err)
	}
	set := feedSet{}
	for _, it := range ans.Items {
		set[strings.ToLower(it.Ref)] = feedEntry{v: it.Ancestors}
	}
	c.hc.tag, c.hc.set, c.hc.complete = resp.Header.Get("ETag"), set, ans.Complete
	return set, c.hc.tag, ans.Complete, nil
}

// within says whether the resource of c, a catalog entity, is inside the
// entity s names (a ref with its kind, such as domain:commerce), at any
// depth, through its partOf and childOf relations, as the catalog follows
// them. Not the entity itself. What holds the resource is read from its
// own relations, which are current, and what holds those from the
// catalog's hierarchy, as of the last poll. Any other resource is inside
// nothing. A bad ref, and any while the hierarchy is unavailable, are
// errors.
func (ps *PolicySet) within(s string, c Check) (bool, error) {
	target, err := hierarchyRef(s)
	switch {
	case err != nil:
		return false, fmt.Errorf("within(%q): %w", s, err)
	case ps == nil || ps.feedData[hierarchyFeed] == nil:
		return false, fmt.Errorf("within(%q): the catalog's hierarchy is unavailable", s)
	case c.Resource == nil || c.Resource.Type != entityResource:
		return false, nil
	}
	set := ps.feedData[hierarchyFeed]
	inside := func(ref string) bool {
		ref = strings.ToLower(ref)
		e, ok := set[ref]
		as, _ := e.v.([]string)
		return ref == target || ok && slices.Contains(as, target)
	}
	rels, ok := c.Resource.Attributes["relations"].([]any)
	if !ok {
		e := set[strings.ToLower(c.Resource.Ref)]
		as, _ := e.v.([]string)
		return slices.Contains(as, target), nil
	}
	for _, r := range rels {
		rel, _ := r.(map[string]any)
		typ, _ := rel["type"].(string)
		to, _ := rel["targetRef"].(string)
		if slices.Contains(catalogspec.Containment, typ) && inside(to) {
			return true, nil
		}
	}
	return false, nil
}

// hierarchyRef is the full ref, in lower case, s names for within: it must
// name its kind; without a namespace it is in default.
func hierarchyRef(s string) (string, error) {
	k, rest, ok := strings.Cut(strings.TrimSpace(s), ":")
	if !ok || k == "" || rest == "" {
		return "", errors.New("not a ref with its kind, such as domain:commerce")
	}
	if !strings.Contains(rest, "/") {
		rest = "default/" + rest
	}
	r := strings.ToLower(k + ":" + rest)
	if _, _, _, ok := parseRef(r); !ok {
		return "", errors.New("not a ref with its kind, such as domain:commerce")
	}
	return r, nil
}
