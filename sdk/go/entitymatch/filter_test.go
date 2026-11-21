package entitymatch

import (
	"errors"
	"strings"
	"sync"
	"testing"
)

func TestFilterChecks(t *testing.T) {
	long := `"` + strings.Repeat("a", MaxFilter) + `" == ""`
	for src, want := range map[string]string{
		`entity.spec.region.startsWith('eu')`: "",
		`user != null && 'x' in user.groups`:  "",
		`tier(entity) == 'production'`:        "",
		`entity.spec.port`:                    "", // dyn: judged when evaluated
		`entity.spec.`:                        "filter:",
		`1 + 1`:                               "must give a bool",
		`nope == 1`:                           "filter:",
		long:                                  "at most",
	} {
		m := Match{Filter: src}
		err := m.CheckWithFilter()
		if want == "" && err != nil || want != "" && (err == nil || !strings.Contains(err.Error(), want)) {
			t.Errorf("%.40s: got %v, want %q", src, err, want)
		}
		// Check, for a caller that does not apply it, refuses any filter.
		if err := m.Check(); err == nil || !strings.Contains(err.Error(), "not supported here") {
			t.Errorf("Check %.40s: %v", src, err)
		}
	}
	// A filter in not is checked too, and not may not nest.
	n := Match{Not: []Match{{Filter: `entity.spec.`}}}
	if err := n.CheckWithFilter(); err == nil || !strings.Contains(err.Error(), "not[0]") {
		t.Errorf("not filter: %v", err)
	}
}

func TestFilterMatches(t *testing.T) {
	e := payments(t)
	for src, want := range map[string]bool{
		`entity.spec.region.startsWith('eu-')`:                             true,
		`entity.spec.region == 'us-east'`:                                  false,
		`entity.metadata.labels.env == 'prod-eu'`:                          true,
		`entity.spec.port > 8000 && entity.spec.ha`:                        true,
		`entity.relations.exists(r, r.type == 'dependsOn')`:                true,
		`entity.kind == 'Component'`:                                       true,
		`entity.spec.nope == 'x'`:                                          false, // an error selects nothing
		`entity.spec.port`:                                                 false, // not a bool
		`ref('billing', 'system') in entity.relations.map(r, r.targetRef)`: true,
	} {
		m := Match{Filter: src}
		if got := m.Matches(e); got != want {
			t.Errorf("%s: got %v", src, got)
		}
	}
	// Every other field must hold too, and a filter works inside not.
	if m := (Match{Kinds: []string{"api"}, Filter: `true`}); m.Matches(e) {
		t.Error("kinds and filter are both needed")
	}
	if m := (Match{Not: []Match{{Filter: `entity.spec.region == 'eu-west'`}}}); m.Matches(e) {
		t.Error("a not filter that holds leaves the entity out")
	}
	if m := (Match{Not: []Match{{Filter: `entity.spec.region == 'us'`}}}); !m.Matches(e) {
		t.Error("a not filter that does not hold leaves it in")
	}
	// A filter that errors in not leaves nothing out of its own accord: the
	// entry selects nothing, so the entity stays.
	if m := (Match{Not: []Match{{Filter: `entity.spec.nope == 'x'`}}}); !m.Matches(e) {
		t.Error("a not filter that errors excludes nothing")
	}
}

func TestFilterUser(t *testing.T) {
	e := payments(t)
	in := Match{Filter: `user != null && user.ref == 'user:default/alice' && 'group:default/dev' in user.groups`}
	if !in.UsesIdentity() {
		t.Error("a filter that reads user uses the identity")
	}
	if (&Match{Filter: `entity.spec.ha`}).UsesIdentity() {
		t.Error("a filter without user does not")
	}
	if !in.MatchesFor(e, alice()) {
		t.Error("alice is in her groups")
	}
	// Without a user, user is null: the filter sees it and can allow that.
	if in.Matches(e) {
		t.Error("no user, nothing selected by a filter that needs one")
	}
	anon := Match{Filter: `user == null`}
	if !anon.Matches(e) || anon.MatchesFor(e, alice()) {
		t.Error("user is null exactly without a user")
	}
	// A filter that reads a field of a missing user errors: selects nothing.
	if m := (Match{Filter: `user.ref == 'x'`}); m.Matches(e) {
		t.Error("user.ref of null is an error")
	}
	// groupDepth widens user.groups as my-groups is.
	d0 := Match{Filter: `'group:default/finance' in user.groups`}
	w := alice()
	w.Groups = []string{"group:default/payments"}
	if d0.MatchesFor(e, w) {
		t.Error("depth 0 is direct groups")
	}
	d2 := Match{GroupDepth: 2, Filter: `'group:default/finance' in user.groups`}
	if !d2.MatchesFor(e, w) {
		t.Error("depth 2 reaches the grandparent")
	}
	// An entry of not that reads user needs the identity as well.
	if !(&Match{Not: []Match{{Filter: `user == null`}}}).UsesIdentity() {
		t.Error("not filter user")
	}
}

func TestFilterTier(t *testing.T) {
	e := payments(t)
	e.Spec["environment"] = "prod-eu"
	m := Match{Filter: `tier(entity) == 'production'`}
	if m.Matches(e) {
		t.Error("no EnvTier: tier cannot be told, so nothing is selected")
	}
	e.EnvTier = func(ref string) (string, error) {
		if ref != "environment:default/prod-eu" {
			return "", errors.New("unknown " + ref)
		}
		return "production", nil
	}
	if !m.Matches(e) {
		t.Error("tier of the environment")
	}
	if m := (Match{Filter: `tier('other') == 'production'`}); m.Matches(e) {
		t.Error("an environment it cannot find is an error")
	}
}

func TestFilterCostLimit(t *testing.T) {
	e := payments(t)
	cheap := Match{Filter: `entity.spec.list.all(x, x == 'x')`}
	if !cheap.Matches(e) {
		t.Fatal("a cheap filter holds")
	}
	// Far above celx.CostLimit: it is not an error to ask, it selects nothing.
	dear := Match{Filter: `[1,2,3,4,5,6,7,8,9,10].all(a, [1,2,3,4,5,6,7,8,9,10].all(b, [1,2,3,4,5,6,7,8,9,10].all(c, [1,2,3,4,5,6,7,8,9,10].all(d, [1,2,3,4,5,6,7,8,9,10].all(f, a+b+c+d+f > 0)))))`}
	if err := dear.CheckWithFilter(); err != nil {
		t.Fatal(err)
	}
	if dear.Matches(e) {
		t.Error("a filter over its cost limit selects nothing")
	}
}

func TestFilterWithoutFilters(t *testing.T) {
	m := Match{Kinds: []string{"component"}, Filter: `true`, Not: []Match{{Tags: []string{"x"}}, {Filter: `true`}}}
	if !m.HasFilter() || !(&Match{Not: []Match{{Filter: "true"}}}).HasFilter() || (&Match{Kinds: []string{"a"}}).HasFilter() {
		t.Error("HasFilter")
	}
	w := m.WithoutFilters()
	if w.HasFilter() || len(w.Not) != 1 || len(m.Not) != 2 || m.Filter == "" {
		t.Errorf("WithoutFilters: %+v, and m must be left alone: %+v", w, m)
	}
}

func TestFilterCacheAndConcurrency(t *testing.T) {
	e := payments(t)
	var wg sync.WaitGroup
	for i := range 64 {
		wg.Go(func() {
			src := strings.Repeat(" ", i%8) + `entity.spec.ha` // different sources, one meaning
			m := Match{Filter: src}
			if !m.Matches(e) {
				t.Error("held")
			}
		})
	}
	wg.Wait()
	for i := range maxCachedFilters * 2 {
		m := Match{Filter: strings.Repeat(" ", i) + `true`}
		m.Matches(e)
	}
	filters.Lock()
	n := len(filters.m)
	filters.Unlock()
	if n > maxCachedFilters {
		t.Errorf("the cache holds %d programs, more than %d", n, maxCachedFilters)
	}
}

func TestFilterHasNoParams(t *testing.T) {
	q := Match{Filter: `true`, Kinds: []string{"a"}}.Params()
	for k := range q {
		if k == "filter" {
			t.Error("a filter has no query form")
		}
	}
	if m, _ := FromParams(map[string][]string{"filter": {"true"}}); m.Filter != "" {
		t.Error("FromParams must not read CEL from a query string")
	}
}
