package main

import (
	"strings"
	"testing"
)

const discoverFixture = `apiVersion: kigumi/v1
kind: Group
metadata: {name: g1}
spec: {}
---
apiVersion: kigumi/v1
kind: Group
metadata: {name: g2, title: Team Two}
spec: {}
---
apiVersion: kigumi/v1
kind: Component
metadata: {name: c-open, description: open words, tags: [t]}
spec: {type: service, lifecycle: production, owner: g1}
---
apiVersion: kigumi/v1
kind: Component
metadata: {name: c-secret, title: Secret Thing, description: hidden words, tags: [t]}
spec: {type: hush-type, lifecycle: hush-life, owner: g2}
---
apiVersion: kigumi/v1
kind: Component
metadata: {name: c-gone, description: gone words}
spec: {type: service, lifecycle: production, owner: g1}
`

// discoverDeny: nobody reads c-secret or c-gone; c-secret may be found.
func discoverDeny(c map[string]any) bool {
	switch refOf(c) {
	case "component:default/c-secret":
		return c["permission"] != permEntityDiscover
	case "component:default/c-gone":
		return true
	}
	return false
}

func discoverServer(t *testing.T) (*server, *fakeCore) {
	s, f := authzServer(t, discoverFixture, "")
	f.deny = discoverDeny
	return s, f
}

// The list shows an entity the user may only find as a limited row: its
// name, title and owner, nothing else.
func TestDiscoverList(t *testing.T) {
	s, f := discoverServer(t)
	body := get(s, "/catalog/", userHdr, "a.b.c").Body.String()
	if !strings.Contains(body, "Secret Thing") || !strings.Contains(body, "Limited") || !strings.Contains(body, `<td><a href="/catalog/group/default/g2">Team Two</a></td>`) {
		t.Errorf("limited row missing: %s", body)
	}
	for _, hidden := range []string{"hidden words", "hush-type", "c-gone", "gone words"} {
		if strings.Contains(body, hidden) {
			t.Errorf("list shows %q", hidden)
		}
	}
	if !strings.Contains(body, "<th>Type</th>") || !strings.Contains(body, "<td>service</td>") {
		t.Error("readable row has no type")
	}
	if !strings.Contains(body, "open words") {
		t.Error("readable row lost its description")
	}
	// Discover is asked only about what may not be read, with the entity.
	f.mu.Lock()
	n := 0
	for _, p := range f.perms {
		if p == permEntityDiscover {
			n++
		}
	}
	f.mu.Unlock()
	if n != 2 {
		t.Errorf("%d discover checks, want 2 (c-secret, c-gone)", n)
	}
	if found := get(s, "/catalog/?q=c-secret", userHdr, "a.b.c").Body.String(); strings.Contains(found, "<th>Type</th>") {
		t.Error("a type column for a page without types to show")
	}
}

// Entities are found only by what finding shows: kind, namespace, owner,
// and name or title.
func TestDiscoverListFilters(t *testing.T) {
	s, _ := discoverServer(t)
	for query, want := range map[string]bool{
		"?q=secret":               true,
		"?q=c-secret":             true,
		"?q=hidden":               false, // only in the description
		"?kind=component":         true,
		"?namespace=default":      true,
		"?owner=g2":               true,
		"?owner=g1":               false,
		"?tag=t":                  false,
		"?lifecycle=hush-life":    false,
		"?type=hush-type":         false,
		"?kind=component&q=thing": true,
		"?kind=group":             false,
	} {
		body := get(s, "/catalog/"+query, userHdr, "a.b.c").Body.String()
		if got := strings.Contains(body, "Secret Thing"); got != want {
			t.Errorf("%s: found %v, want %v", query, got, want)
		}
		if strings.Contains(body, "hidden words") || strings.Contains(body, "c-gone") {
			t.Errorf("%s: shows what is hidden", query)
		}
	}
	// A readable entity still matches its description.
	if body := get(s, "/catalog/?q=open+words", userHdr, "a.b.c").Body.String(); !strings.Contains(body, "c-open") {
		t.Error("search by description lost")
	}
}

// The page of an entity the user may only find is the limited page; every
// other page of it, and the API, is as for a missing entity.
func TestDiscoverPage(t *testing.T) {
	s, _ := discoverServer(t)
	rec := get(s, "/catalog/component/default/c-secret", userHdr, "a.b.c")
	body := rec.Body.String()
	if rec.Code != 200 || !strings.Contains(body, "Limited") || !strings.Contains(body, "component:default/c-secret") ||
		!strings.Contains(body, `href="/catalog/group/default/g2">Team Two<`) || !strings.Contains(body, "ask its owner") {
		t.Fatalf("%d %s", rec.Code, body)
	}
	for _, hidden := range []string{"hidden words", "hush-life", "hush-type", "View YAML"} {
		if strings.Contains(body, hidden) {
			t.Errorf("limited page shows %q", hidden)
		}
	}
	for _, p := range []string{"/catalog/component/default/c-secret/source", "/catalog/component/default/c-secret/relations",
		"/catalog/component/default/c-secret/dependencies", "/catalog/component/default/c-gone"} {
		if rec := get(s, p, userHdr, "a.b.c"); rec.Code != 404 {
			t.Errorf("%s: %d", p, rec.Code)
		}
	}
	for _, p := range []string{"/entities/component/default/c-secret", "/entities?kind=component"} {
		if rec := userCall(s, p); strings.Contains(rec.Body.String(), "c-secret") {
			t.Errorf("API %s shows c-secret: %d %s", p, rec.Code, rec.Body)
		}
	}
}

// The owner is a link, by its title, only when the user may read it; else
// the name in its ref, and no title.
func TestDiscoverPageOwnerHidden(t *testing.T) {
	s, f := discoverServer(t)
	f.deny = func(c map[string]any) bool { return refOf(c) == "group:default/g2" || discoverDeny(c) }
	body := get(s, "/catalog/component/default/c-secret", userHdr, "a.b.c").Body.String()
	if !strings.Contains(body, "<dd>g2</dd>") || strings.Contains(body, `href="/catalog/group/default/g2"`) || strings.Contains(body, "Team Two") {
		t.Errorf("owner: %s", body)
	}
}

// A failed discover check is an outage, not an empty answer.
func TestDiscoverUnavailable(t *testing.T) {
	s, f := discoverServer(t)
	calls := 0
	f.hook = func() {
		f.mu.Lock()
		defer f.mu.Unlock()
		if calls++; calls > 1 {
			f.status = 500
		}
	}
	if rec := get(s, "/catalog/", userHdr, "a.b.c"); rec.Code != 503 {
		t.Errorf("list: %d", rec.Code)
	}
	f.status, calls = 0, 0
	if rec := get(s, "/catalog/component/default/c-secret", userHdr, "a.b.c"); rec.Code != 503 {
		t.Errorf("page: %d", rec.Code)
	}
}

func TestStub(t *testing.T) {
	e := &Entity{APIVersion: "kigumi/v1", Kind: "Component", Metadata: Metadata{Name: "n", Namespace: "ns", Title: "T", Description: "d", Tags: []string{"x"}},
		Spec: map[string]any{"owner": "g", "type": "service"}, Relations: []Relation{{"ownedBy", "group:ns/g"}, {"dependsOn", "component:ns/o"}}}
	c := stub(e)
	if c.Metadata.Description != "" || c.Metadata.Tags != nil || len(c.Spec) != 1 || c.Spec["owner"] != "g" ||
		len(c.Relations) != 1 || c.Relations[0].Type != "ownedBy" || c.Metadata.Title != "T" || c.Ref() != e.Ref() {
		t.Errorf("%+v", c)
	}
	if c := stub(&Entity{Kind: "Group", Metadata: Metadata{Name: "n"}, Relations: []Relation{{"ownedBy", "x"}}}); len(c.Spec) != 0 || len(c.Relations) != 0 {
		t.Errorf("without owner: %+v", c)
	}
}

// Filters count what may be found where finding shows it: kind, namespace
// and owner, never type, lifecycle or tag.
func TestDiscoverListFilterCounts(t *testing.T) {
	s, _ := discoverServer(t)
	body := get(s, "/catalog/", userHdr, "a.b.c").Body.String()
	for _, want := range []string{">Component (2)<", ">Team Two (1)<", ">service (1)<"} {
		if !strings.Contains(body, want) {
			t.Errorf("no option %s", want)
		}
	}
	for _, hidden := range []string{"hush-type", "hush-life", ">t (2)<"} {
		if strings.Contains(body, hidden) {
			t.Errorf("option shows %s", hidden)
		}
	}
	// An owner the user may not read is no option.
	s2, f2 := discoverServer(t)
	f2.deny = func(c map[string]any) bool { return refOf(c) == "group:default/g2" || discoverDeny(c) }
	if body := get(s2, "/catalog/", userHdr, "a.b.c").Body.String(); strings.Contains(body, ">g2 (") || strings.Contains(body, "Team Two") || !strings.Contains(body, "<td>g2</td>") {
		t.Error("unreadable owner is an option, or named by its title")
	}
	// Of an entity they can read, it is hidden, as on the entity's page.
	f2.deny = func(c map[string]any) bool { return refOf(c) == "group:default/g1" || discoverDeny(c) }
	if body := get(s2, "/catalog/?q=c-open", userHdr, "a.b.c").Body.String(); !strings.Contains(body, "open words") || strings.Contains(body, "<th>Owner</th>") || strings.Contains(body, "g1") {
		t.Error("the list shows an owner the user may not read")
	}
}

// A default kind of which the user may only find entities still applies.
func TestDiscoverListDefaultKind(t *testing.T) {
	s, f := authzServer(t, discoverFixture, `,"entityList":{"defaults":{"kind":"Component"}}`)
	f.deny = func(c map[string]any) bool {
		return refOf(c) == "component:default/c-open" || discoverDeny(c)
	}
	body := get(s, "/catalog/", userHdr, "a.b.c").Body.String()
	if !strings.Contains(body, " selected>Component (1)<") || !strings.Contains(body, "Secret Thing") || strings.Contains(body, ">g1<") {
		t.Errorf("default kind not kept: %s", body)
	}
}
