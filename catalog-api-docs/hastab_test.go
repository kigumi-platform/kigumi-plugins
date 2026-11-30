package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/entitymatch"
)

// An entityTab match with what only the catalog knows, such as within, is
// asked of the catalog as the plugin, so the tab it shows and what this
// plugin answers agree, whoever looks; one it cannot answer takes nothing.
func TestHasTabAsksTheCatalog(t *testing.T) {
	s := newServer(testToken)
	const pay = `{"apiVersion": "kigumi/v1", "kind": "Component", "metadata": {"name": "pay", "namespace": "default"}}`
	down := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in struct{ Selector entitymatch.Match }
		json.NewDecoder(r.Body).Decode(&in)
		if down || r.URL.Path != "/_kigumi/cap/catalog.v1/entities/query" || r.Header.Get("X-Kigumi-Identity") != "" {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		items := []json.RawMessage{}
		if len(in.Selector.Within) == 1 && in.Selector.Within[0] == "domain:commerce" {
			items = append(items, json.RawMessage(pay))
		}
		json.NewEncoder(w).Encode(map[string]any{"items": items})
	}))
	t.Cleanup(srv.Close)
	s.core = srv.URL
	var e catalogEntity
	if err := json.Unmarshal([]byte(pay), &e); err != nil {
		t.Fatal(err)
	}
	for within, want := range map[string]bool{"domain:commerce": true, "domain:other": false} {
		if got := s.hasTab(t.Context(), &entitymatch.Match{Within: []string{within}}, &e); got != want {
			t.Errorf("within %s: %v", within, got)
		}
	}
	down = true
	if s.hasTab(t.Context(), &entitymatch.Match{Within: []string{"domain:commerce"}}, &e) {
		t.Error("a catalog that cannot answer gave the tab")
	}
	if !s.hasTab(t.Context(), &entitymatch.Match{Kinds: []string{"component"}}, &e) {
		t.Error("what the entity says needs no catalog")
	}
}
