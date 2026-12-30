package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
)

// BenchmarkList is the pages that ask about the whole catalog, with 50,000
// entities and permissions on:
// for someone whose answers are kept, and for someone new.
func BenchmarkList(b *testing.B) {
	t := &testing.T{}
	s, _ := newTestServer(t)
	f := newFakeCore(t)
	s.core = f.srv.URL
	root := b.TempDir()
	writeFile(t, root, "all.yaml", decisionsDoc(50000, nil))
	configure(t, s, root, "")
	f.about = map[string]any{"revision": "r1", "reads": []string{"spec.owner"}, "readsRef": []string{"kind"}}
	f.deny = func(c map[string]any) bool {
		r, _ := c["resource"].(map[string]any)
		return c["permission"] == permEntityRead && fmt.Sprint(r["attributes"]) != "map[spec:map[owner:group:default/team-1]]"
	}
	get := func(b *testing.B, who, path string) {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set("Authorization", "Bearer "+testToken)
		req.Header.Set(userHdr, f.token(who, false))
		rec := httptest.NewRecorder()
		s.ServeHTTP(rec, req)
		if rec.Code != 200 {
			b.Fatal(rec.Code, rec.Body)
		}
	}
	for name, path := range map[string]string{"list": "/catalog/?kind=component", "find": "/_kigumi/cap/picker.v1/pickers/entity?q=c1",
		"outline": "/_kigumi/cap/catalog.v1/outline?kind=component"} {
		b.Run(name+"/kept", func(b *testing.B) {
			get(b, "user:default/ann", path)
			for b.Loop() {
				get(b, "user:default/ann", path)
			}
		})
		b.Run(name+"/new", func(b *testing.B) {
			n := 0
			for b.Loop() {
				n++
				get(b, fmt.Sprint("user:default/", name, n), path)
			}
		})
	}
}

// BenchmarkChange is what one changed entity of 50,000 costs, until it shows.
func BenchmarkChange(b *testing.B) {
	t := &testing.T{}
	s, ticks := newTestServer(t)
	root := b.TempDir()
	writeFile(t, root, "all.yaml", decisionsDoc(50000, nil))
	configure(t, s, root, "")
	n := 0
	for b.Loop() {
		n++
		b.StopTimer()
		writeFile(t, root, "all.yaml", decisionsDoc(50000, map[int]string{7: fmt.Sprint("team-", n%4)}))
		b.StartTimer()
		ticks.tick()
	}
}
