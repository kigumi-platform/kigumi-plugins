package catalog

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestLookupRepository(t *testing.T) {
	var got map[string]any
	var identity string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != lookupPath || r.Header.Get("Authorization") != "Bearer tok" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		identity = r.Header.Get("X-Kigumi-Identity")
		got = nil
		json.NewDecoder(r.Body).Decode(&got)
		if got["url"] == "nope" {
			w.WriteHeader(http.StatusBadRequest)
			json.NewEncoder(w).Encode(map[string]any{"error": map[string]string{"code": "bad_request", "message": "x"}})
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"identity": "github.com/acme/pay", "repositories": []any{map[string]any{"kind": "Repository"}},
			"entities": []any{map[string]any{"entity": map[string]any{"kind": "Component"}, "repository": "repository:default/pay", "path": "svc", "paths": []string{"svc/a.go"}}},
			"complete": true})
	}))
	defer srv.Close()
	c := &Client{Core: srv.URL, Token: "tok"}
	ans, err := c.LookupRepository(t.Context(), "https://github.com/acme/pay", []string{"svc/a.go"}, "id-token")
	if err != nil || ans.Identity != "github.com/acme/pay" || len(ans.Repositories) != 1 || len(ans.Entities) != 1 || ans.Entities[0].Path != "svc" || !ans.Complete {
		t.Fatalf("%+v %v", ans, err)
	}
	if identity != "id-token" || got["url"] != "https://github.com/acme/pay" || len(got["paths"].([]any)) != 1 {
		t.Errorf("asked %v as %q", got, identity)
	}
	// Without paths, none are sent; as the plugin, no identity.
	if _, err := c.LookupRepository(t.Context(), "https://github.com/acme/pay", nil, ""); err != nil || identity != "" || got["paths"] != nil {
		t.Errorf("%v %q %v", err, identity, got)
	}
	var e *Error
	if _, err := c.LookupRepository(t.Context(), "nope", nil, ""); !errors.As(err, &e) || e.Status != http.StatusBadRequest {
		t.Errorf("bad url: %v", err)
	}
}
