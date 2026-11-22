package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"testing"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/events"
)

func comp(name, owner string) *Entity {
	return &Entity{APIVersion: "backstage.io/v1alpha1", Kind: "Component", Metadata: Metadata{Namespace: "default", Name: name},
		Spec: map[string]any{"owner": owner}}
}

func TestEntityChanges(t *testing.T) {
	old := buildIndex([]*Entity{comp("a", "x"), comp("b", "x"), comp("c", "x")}, nil)
	cur := buildIndex([]*Entity{comp("a", "x"), comp("b", "y"), comp("d", "x")}, nil)
	got := entityChanges(old, cur)
	want := []entityChange{
		{Kind: "component", KindName: "Component", Namespace: "default", Name: "b", Change: changeUpdated},
		{Kind: "component", KindName: "Component", Namespace: "default", Name: "d", Change: changeCreated},
		{Kind: "component", KindName: "Component", Namespace: "default", Name: "c", Change: changeDeleted},
	}
	if len(got) != len(want) {
		t.Fatalf("%+v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("%d: %+v, want %+v", i, got[i], want[i])
		}
	}
	if c := entityChanges(nil, cur); c != nil {
		t.Errorf("the first index told %+v", c)
	}
	if c := entityChanges(cur, buildIndex([]*Entity{comp("a", "x"), comp("b", "y"), comp("d", "x")}, nil)); len(c) != 0 {
		t.Errorf("an unchanged index told %+v", c)
	}

	// Past maxChangeEvents: once per kind.
	var many []*Entity
	for i := range maxChangeEvents + 1 {
		many = append(many, comp("n"+strconv.Itoa(i), "x"))
	}
	many = append(many, &Entity{APIVersion: "backstage.io/v1alpha1", Kind: "Group", Metadata: Metadata{Namespace: "default", Name: "g"}, Spec: map[string]any{}})
	c := entityChanges(old, buildIndex(many, nil))
	if len(c) != 2 || c[0] != (entityChange{Kind: "component", KindName: "Component", Change: changeMany}) || c[1].Kind != "group" || c[1].Change != changeMany {
		t.Errorf("many: %+v", c)
	}
}

// The events reach core with the entity's ref as subject and data that
// matches the manifest's schema, which core checks.
func TestPublishChanges(t *testing.T) {
	var mu sync.Mutex
	var got []map[string]any
	took := make(chan struct{}, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in struct{ Events []map[string]any }
		json.NewDecoder(r.Body).Decode(&in)
		mu.Lock()
		got = append(got, in.Events...)
		mu.Unlock()
		w.WriteHeader(http.StatusAccepted)
		took <- struct{}{}
	}))
	defer srv.Close()
	s := newServer(testToken)
	s.events = events.NewPublisher(srv.URL, testToken)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go s.events.Run(ctx)
	s.publishChanges(buildIndex([]*Entity{comp("a", "x")}, nil), buildIndex([]*Entity{comp("a", "y")}, nil))
	select {
	case <-took:
	case <-time.After(5 * time.Second):
		t.Fatal("nothing published")
	}
	mu.Lock()
	defer mu.Unlock()
	if len(got) != 1 || got[0]["type"] != "catalog.entity.changed.v1" || got[0]["subject"] != "component:default/a" {
		t.Fatalf("%v", got)
	}
	decl := s.manifest()["events"].(map[string]any)["publishes"].([]map[string]any)[0]
	if decl["type"] != got[0]["type"] || decl["visibility"] != "plugins" {
		t.Errorf("manifest declares %v", decl)
	}
}
