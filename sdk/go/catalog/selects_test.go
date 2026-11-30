package catalog

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/entitymatch"
)

// Selects answers from the entity what it says, and asks the catalog, as
// the plugin, for the one entity, what only the catalog knows.
func TestSelects(t *testing.T) {
	var asked []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in struct{ Selector json.RawMessage }
		json.NewDecoder(r.Body).Decode(&in)
		asked = append(asked, r.Header.Get("X-Kigumi-Identity")+string(in.Selector))
		items := []string{`{"apiVersion": "kigumi/v1", "kind": "Component", "metadata": {"name": "pay", "namespace": "default"}}`}
		if string(in.Selector) == `{"namespaces":["default"],"names":["pay"],"within":["domain:other"]}` {
			items = append(items[:0], `{"apiVersion": "kigumi/v1", "kind": "API", "metadata": {"name": "pay", "namespace": "default"}}`)
		}
		raw := []json.RawMessage{}
		for _, it := range items {
			raw = append(raw, json.RawMessage(it))
		}
		json.NewEncoder(w).Encode(map[string]any{"items": raw})
	}))
	t.Cleanup(srv.Close)
	c := &Client{Core: srv.URL, Token: "tok"}
	e := entitymatch.Entity{APIVersion: "kigumi/v1", Kind: "Component", Name: "pay"}
	for _, tt := range []struct {
		m     entitymatch.Match
		want  bool
		asked string
	}{
		{entitymatch.Match{Kinds: []string{"component"}}, true, ""},
		{entitymatch.Match{Owners: []string{"me"}, Within: []string{"domain:x"}}, false, ""},
		{entitymatch.Match{Names: []string{"other"}, Within: []string{"domain:x"}}, false, ""},
		{entitymatch.Match{Names: []string{"pa*"}, Within: []string{"domain:commerce"}}, true, `{"namespaces":["default"],"names":["pay"],"within":["domain:commerce"]}`},
		// Another kind's entity of that name is not this one.
		{entitymatch.Match{Within: []string{"domain:other"}}, false, `{"namespaces":["default"],"names":["pay"],"within":["domain:other"]}`},
	} {
		asked = nil
		got, err := c.Selects(t.Context(), tt.m, e)
		if err != nil || got != tt.want || len(asked) != len(tt.asked[:min(len(tt.asked), 1)]) || len(asked) == 1 && asked[0] != tt.asked {
			t.Errorf("%+v: %v %v, asked %q, want %v asking %q", tt.m, got, err, asked, tt.want, tt.asked)
		}
	}
}
