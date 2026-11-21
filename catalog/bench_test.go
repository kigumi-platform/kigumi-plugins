package main

import (
	"context"
	"fmt"
	"testing"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/entitymatch"
)

// benchIndex is a catalog of n entities: mostly components, with teams and
// people, as a large organization's might be.
func benchIndex(n int) *index {
	words := []string{"payments", "ledger", "checkout", "billing", "search", "gateway", "orders", "catalog", "auth", "notify"}
	var ents []*Entity
	add := func(kind, name, title, desc string, spec map[string]any, links ...link) {
		ents = append(ents, &Entity{APIVersion: "kigumi/v1", Kind: kind, Spec: spec, Relations: []Relation{}, links: links,
			Metadata: Metadata{Name: name, Namespace: "default", Title: title, Description: desc,
				Labels: map[string]string{"team": fmt.Sprint(len(ents) % 500)}, Tags: []string{"go", words[len(ents)%len(words)]}}})
	}
	for i := range 500 {
		add("Group", fmt.Sprintf("team-%03d", i), fmt.Sprintf("Team %d", i), "", map[string]any{"type": "team"})
	}
	for i := range 5000 {
		add("User", fmt.Sprintf("user%04d", i), "", "", map[string]any{"profile": map[string]any{
			"displayName": fmt.Sprintf("Person %d Example", i), "email": fmt.Sprintf("user%04d@corp.example", i)}},
			link{"memberOf", "memberOf", "hasMember", fmt.Sprintf("group:default/team-%03d", i%500)})
	}
	for len(ents) < n {
		i := len(ents)
		w := words[i%len(words)]
		add("Component", fmt.Sprintf("%s-%05d", w, i), fmt.Sprintf("%s service %d", w, i), "Handles "+w+" for the "+words[(i/7)%len(words)]+" team",
			map[string]any{"type": "service", "lifecycle": []string{"production", "experimental", "deprecated"}[i%3]},
			link{"owner", "ownedBy", "ownerOf", fmt.Sprintf("group:default/team-%03d", i%500)})
	}
	return buildIndex(ents, nil)
}

func benchSearch(b *testing.B, m entitymatch.Match, who *entitymatch.Identity, q string) {
	x := benchIndex(50000)
	s := newServer("t")
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		page, _, err := s.search(context.Background(), "", x, m, who, q, 20, "", false, nil)
		if err != nil || len(page) == 0 {
			b.Fatal(err, len(page))
		}
	}
}

// Ranked search over 50,000 entities, as a picker asks while a user types.
func BenchmarkSearchRanked(b *testing.B) { benchSearch(b, entitymatch.Match{}, nil, "pay") }

func BenchmarkSearchTwoWords(b *testing.B) {
	benchSearch(b, entitymatch.Match{}, nil, "handles billing")
}

func BenchmarkSearchWithSelector(b *testing.B) {
	benchSearch(b, entitymatch.Match{Kinds: []string{"component"}, Lifecycles: []string{"prod*"}, Tags: []string{"go"}}, nil, "orders")
}

// A selector with no text: the first suggestions on focus.
func BenchmarkSelectorOnly(b *testing.B) {
	benchSearch(b, entitymatch.Match{Kinds: []string{"component"}, Types: []string{"service"}}, nil, "")
}

func BenchmarkSelectorMyGroups(b *testing.B) {
	x := benchIndex(50000)
	who := x.whoIs("user:default/user0007")
	m := entitymatch.Match{Owners: []string{"my-groups"}, GroupDepth: 2}
	s := newServer("t")
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		if page, _, err := s.search(context.Background(), "", x, m, who, "", 20, "", false, nil); err != nil || len(page) == 0 {
			b.Fatal(err, len(page))
		}
	}
}

// The index with search text and selector views made once per load.
func BenchmarkBuildIndex(b *testing.B) {
	for range b.N {
		benchIndex(50000)
	}
}

// What making the search text and selector views of every entity adds to a load.
func BenchmarkPrepare(b *testing.B) {
	x := benchIndex(50000)
	b.ResetTimer()
	for range b.N {
		for _, e := range x.entities {
			e.prepare()
		}
	}
}
