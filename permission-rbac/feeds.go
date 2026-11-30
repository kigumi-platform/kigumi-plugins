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

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/celx"
)

// A feed is a built-in kind of the catalog that a condition function reads,
// such as the Schedules activeDuring reads. It is fetched only while some
// condition calls the function, on each poll, so a change applies within a
// poll; an incomplete catalog answer keeps the last complete one.
type feed struct {
	kind  string // as refs name it, such as schedule
	title string // as people name it, such as Schedule
	fn    string // the condition function that reads it
	// unavailable says what conditions get while the kind is unavailable.
	unavailable string
	// parse reads an entity's spec into what fn uses.
	parse func(spec map[string]any) (any, error)
	// fetch, when set, fetches the set instead of listing the kind, and
	// known says whether a ref a condition names is in it, instead of
	// lookup.
	fetch func(c *coreClient, ctx context.Context) (feedSet, string, bool, error)
	known func(set feedSet, ref string) error
}

// feeds are every feed, in the order their problems are listed.
var feeds = []*feed{scheduleFeed, environmentFeed, hierarchyFeed}

func (f *feed) plural() string { return f.title + "s" }

// source is the problem source for the feed's kind.
func (f *feed) source() string { return "catalog:" + f.kind + "s" }

// feedOf returns the feed fn reads, or nil.
func feedOf(fn string) *feed {
	for _, f := range feeds {
		if f.fn == fn {
			return f
		}
	}
	return nil
}

// feedSet is the catalog's entities of a feed's kind by ref. One whose spec
// cannot be read is there with its error.
type feedSet map[string]feedEntry

type feedEntry struct {
	v   any
	err error
}

// feedRef is an entity a condition names as a literal, with where.
type feedRef struct {
	f     *feed
	ref   string
	where Problem
}

// feed lists every entity of f's kind, in all namespaces. key changes when
// any of them does, and complete says the catalog had read every source.
func (c *coreClient) feed(ctx context.Context, f *feed) (set feedSet, key string, complete bool, err error) {
	if f.fetch != nil {
		return f.fetch(c, ctx)
	}
	es, complete, probs, err := c.list(ctx, f.kind, nil)
	if errors.Is(err, errNoCatalogProvider) {
		return nil, "", false, errors.New("no catalog.v1 provider")
	}
	if err != nil {
		return nil, "", false, err
	}
	if len(probs) > 0 {
		return nil, "", false, fmt.Errorf("%s: %s", probs[0].Source, probs[0].Message)
	}
	set = feedSet{}
	specs := map[string]json.RawMessage{}
	for _, e := range es {
		m, _ := e.Spec.(map[string]any)
		v, err := f.parse(m)
		set[e.ref()] = feedEntry{v, err}
		specs[e.ref()], _ = json.Marshal(e.Spec)
	}
	refs := make([]string, 0, len(specs))
	for r := range specs {
		refs = append(refs, r)
	}
	sort.Strings(refs)
	h := sha256.New()
	for _, r := range refs {
		fmt.Fprintf(h, "%s\x00%s\n", r, specs[r])
	}
	return set, hex.EncodeToString(h.Sum(nil)), complete, nil
}

// needs reports whether a condition calls f's function.
func (ps *PolicySet) needs(f *feed) bool { return ps != nil && ps.feedsUsed[f] }

// use gives the set what the catalog has of f's kind, before it is
// published, and returns a problem for each entity a condition names that
// is not there or cannot be used. set is nil when the kind is unavailable.
func (ps *PolicySet) use(f *feed, set feedSet) []Problem {
	if ps.feedData == nil {
		ps.feedData = map[*feed]feedSet{}
	}
	ps.feedData[f] = set
	if set == nil {
		return nil
	}
	var probs []Problem
	for _, r := range ps.feedRefs {
		if r.f != f {
			continue
		}
		var err error
		if f.known != nil {
			var ref string
			if ref, err = celx.WithinRef(r.ref); err == nil {
				err = f.known(set, ref)
			}
		} else {
			_, err = ps.lookup(f, r.ref)
		}
		if err != nil {
			p := r.where
			p.Message += ": " + fmt.Sprintf("%s(%q): %v", f.fn, r.ref, err)
			probs = append(probs, p)
		}
	}
	return probs
}

// lookup returns what f parsed of the entity s names, a ref as ref() reads
// it with f's kind by default. An entity the catalog does not have, one
// whose spec cannot be read, and any while the kind is unavailable, are
// errors.
func (ps *PolicySet) lookup(f *feed, s string) (any, error) {
	r := celx.NormalizeRef(s, f.kind)
	kind, _, _, ok := parseRef(r)
	switch {
	case !ok:
		return nil, fmt.Errorf("not %s ref", article(f.title))
	case kind != f.kind:
		return nil, fmt.Errorf("%s is not %s", r, article(f.title))
	case ps == nil || ps.feedData[f] == nil:
		return nil, fmt.Errorf("the catalog's %s are unavailable", f.plural())
	}
	e, ok := ps.feedData[f][r]
	switch {
	case !ok:
		return nil, fmt.Errorf("the catalog has no %s", r)
	case e.err != nil:
		return nil, fmt.Errorf("%s cannot be read: %v", r, e.err)
	}
	return e.v, nil
}

func article(s string) string {
	if strings.ContainsRune("AEIOU", rune(s[0])) {
		return "an " + s
	}
	return "a " + s
}
