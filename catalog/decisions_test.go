package main

import (
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func decisionsDoc(n int, change map[int]string) string {
	var b strings.Builder
	for i := range n {
		owner := fmt.Sprintf("team-%d", i%5)
		if o := change[i]; o != "" {
			owner = o
		}
		fmt.Fprintf(&b, "---\napiVersion: kigumi/v1\nkind: Component\nmetadata: {name: c%d, description: words}\nspec: {type: service, lifecycle: production, owner: %s}\n", i, owner)
	}
	return b.String()
}

// What the provider answered is asked again only for what changed, and not
// at all kept once its rules change.
func TestDecisionsKept(t *testing.T) {
	const n = 1200
	s, ticks := newTestServer(t)
	f := newFakeCore(t)
	s.core = f.srv.URL
	root := t.TempDir()
	writeFile(t, root, "all.yaml", decisionsDoc(n, nil))
	configure(t, s, root, "")

	hides := "team-0"
	var sent []map[string]any
	f.seen = func(c map[string]any) { sent = append(sent, c) }
	f.deny = func(c map[string]any) bool {
		r, _ := c["resource"].(map[string]any)
		a, _ := r["attributes"].(map[string]any)
		spec, _ := a["spec"].(map[string]any)
		return spec["owner"] == "group:default/"+hides
	}
	f.about = map[string]any{"revision": "r1", "reads": []string{"metadata.access", "spec.owner"}}
	list := func(who string, total, atMost int) {
		t.Helper()
		sent = nil
		rec := call(s, "GET", "/_kigumi/cap/catalog.v1/entities?limit=1", "", testToken, userHdr, f.token(who, false))
		var l listResp
		json.Unmarshal(rec.Body.Bytes(), &l)
		if rec.Code != 200 || l.Total != total {
			t.Errorf("%d, total %d, want %d", rec.Code, l.Total, total)
		}
		if len(sent) == 0 || len(sent) > atMost {
			t.Errorf("asked %d checks, want 1 to %d", len(sent), atMost)
		}
	}
	const all = n * 4 / 5
	list("user:default/ann", all, n+1)
	if got := fmt.Sprint(sent[len(sent)-1]["resource"].(map[string]any)["attributes"]); got != "map[metadata:map[] spec:map[owner:group:default/team-4]]" {
		t.Errorf("sent %v, with what no rule reads", got)
	}
	list("user:default/ann", all, 1)
	list("user:default/bob", all, n) // another person's are their own

	// A right taken away is gone at once.
	hides, f.about = "team-1", map[string]any{"revision": "r2", "reads": []string{"spec.owner"}}
	list("user:default/ann", all, n+1)
	hides = "none"
	list("user:default/ann", all, 1) // the same revision: the answer kept

	// An entity that changes is asked about again, the others are not.
	hides = "team-1"
	writeFile(t, root, "all.yaml", decisionsDoc(n, map[int]string{7: "team-1"}))
	ticks.tick()
	list("user:default/ann", all-1, 2)
	writeFile(t, root, "all.yaml", decisionsDoc(n+5, map[int]string{7: "team-1"})) // others move
	ticks.tick()
	list("user:default/ann", all-1+4, 6)

	// Entities the rules cannot tell apart are asked about once.
	f.about = map[string]any{"revision": "r5", "reads": []string{"spec.owner"}, "readsRef": []string{"kind"}}
	list("user:default/cat", all-1+4, 3*n)
	list("user:default/dan", all-1+4, 5)
	// One the rules name is asked about by itself.
	f.about = map[string]any{"revision": "r6", "reads": []string{"spec.owner"}, "readsRef": []string{"kind"}, "namedRefs": []string{"component:default/c1"}}
	list("user:default/dan", all-1+4, n)
	list("user:default/fay", all-1+4, 6)
	if !slices.ContainsFunc(sent, func(c map[string]any) bool { return refOf(c) == "component:default/c1" }) {
		t.Error("the entity the rules name was not asked about")
	}
	f.about["readsRef"] = []string{"kind", "name"} // now they can
	list("user:default/dan", all-1+4, 5+n+5)
	list("user:default/eve", all-1+4, n+5)
	if len(sent) < n {
		t.Errorf("asked only %d checks though the rules read names", len(sent))
	}

	// Rules that read more get more.
	f.about = map[string]any{"revision": "r3", "reads": []string{"metadata.description", "spec.owner"}}
	list("user:default/ann", all-1+4, 3*n)
	if got := fmt.Sprint(sent[len(sent)-1]); !strings.Contains(got, "words") {
		t.Errorf("sent %s", got)
	}

	// Without a revision nothing is kept.
	f.about = map[string]any{"reads": []string{"spec.owner"}}
	list("user:default/ann", all-1+4, 3*n)
	list("user:default/ann", all-1+4, n+6)
	if len(sent) < n {
		t.Errorf("asked only %d checks without a revision", len(sent))
	}

	// An outage is no less one for what is kept.
	f.about = map[string]any{"revision": "r4", "reads": []string{"spec.owner"}}
	list("user:default/ann", all-1+4, 3*n)
	f.mu.Lock()
	f.status = 503
	f.mu.Unlock()
	if rec := call(s, "GET", "/_kigumi/cap/catalog.v1/entities?limit=1", "", testToken, userHdr, f.token("user:default/ann", false)); rec.Code != 503 {
		t.Errorf("%d while the provider is down", rec.Code)
	}
}

// What is sent of an entity is what its JSON has at the same place.
// A plugin that calls for a person and took less than all of the catalog's
// permissions gets what is kept for them, but never of a permission it did
// not take.
func TestDecisionsWithheld(t *testing.T) {
	const n = 1200
	s, _ := newTestServer(t)
	f := newFakeCore(t)
	s.core = f.srv.URL
	root := t.TempDir()
	writeFile(t, root, "all.yaml", decisionsDoc(n, nil))
	configure(t, s, root, "")
	f.about = map[string]any{"revision": "r1", "reads": []string{"spec.owner"}}
	asked, denies := 0, false
	f.seen = func(map[string]any) { asked++ }
	f.deny = func(map[string]any) bool { return denies } // as core does for what is withheld
	list := func(total, atMost int, withheld ...string) {
		t.Helper()
		asked = 0
		rec := call(s, "GET", "/_kigumi/cap/catalog.v1/entities?limit=1", "", testToken, userHdr, f.token("user:default/ann", false, withheld...))
		var l listResp
		json.Unmarshal(rec.Body.Bytes(), &l)
		if rec.Code != 200 || l.Total != total || asked == 0 || asked > atMost {
			t.Errorf("withheld %v: %d, total %d, asked %d; want total %d, asked 1 to %d", withheld, rec.Code, l.Total, asked, total, atMost)
		}
	}
	list(n, n+1)
	list(n, 1, permEntityDiscover, "catalog.entity.delete")
	denies = true
	list(0, n+1, permEntityRead)
	denies = false
	list(n, 1)
	denies = true
	list(0, 1, permEntityRead)
}

func TestPart(t *testing.T) {
	e := &Entity{APIVersion: "kigumi/v1", Kind: "Component",
		Metadata: Metadata{Name: "a", Namespace: "default", Title: "A", Description: "d", Labels: map[string]string{"team": "x"}, Annotations: map[string]string{"k": "v"},
			Tags: []string{"t"}, Access: []any{map[string]any{"role": "r"}}, Links: []Link{{URL: "https://example.com"}}},
		Spec: map[string]any{"owner": "x", "deep": map[string]any{"a": 1.0, "b": 2.0}}, Relations: []Relation{{Type: "ownedBy", TargetRef: "group:default/x"}},
		History: &History{}, Defaults: []Fill{{Path: []string{"spec", "owner"}}}}
	read := func(v any) (m map[string]any) {
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		json.Unmarshal(b, &m)
		return m
	}
	whole := read(e)
	paths := [][]string{}
	for k := range whole { // every field an entity has, so a new one is not forgotten
		paths = append(paths, []string{k})
	}
	if got := read(part(e, paths)); !reflect.DeepEqual(got, whole) {
		t.Errorf("all of it:\n%v\nwant\n%v", got, whole)
	}
	bare := &Entity{Kind: "Component", Metadata: Metadata{Name: "b"}}
	if got := read(part(bare, paths)); !reflect.DeepEqual(got, read(bare)) {
		t.Errorf("a bare one:\n%v\nwant\n%v", got, read(bare))
	}
	got := read(part(e, [][]string{{"metadata", "labels", "team"}, {"metadata", "access"}, {"spec", "deep", "a"}, {"spec", "none", "x"}, {"nothing"}}))
	want := map[string]any{"metadata": map[string]any{"labels": map[string]any{"team": "x"}, "access": []any{map[string]any{"role": "r"}}}, "spec": map[string]any{"deep": map[string]any{"a": 1.0}}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("%v, want %v", got, want)
	}
	if _, ok := e.Spec["deep"].(map[string]any)["b"]; !ok {
		t.Error("the entity itself was changed")
	}
	if got := topmost([]string{"spec.owner", "spec", "metadata.a", "metadata.ab"}); !slices.Equal(got, []string{"metadata.a", "metadata.ab", "spec"}) {
		t.Error(got)
	}
}
