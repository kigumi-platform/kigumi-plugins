package workflowsecrets

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/core"
)

func TestLocate(t *testing.T) {
	status, body, asked := 200, "", 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked++
		if r.URL.Path != "/_kigumi/cap/secrets.v1/locations" || r.URL.Query().Get("entity") != "workflow:default/deploy" || r.Header.Get("X-Kigumi-Identity") != "" {
			t.Errorf("asked %s", r.URL)
		}
		w.WriteHeader(status)
		w.Write([]byte(body))
	}))
	defer srv.Close()
	c := &core.Client{URL: srv.URL, Token: "t", HTTP: srv.Client()}
	spec := map[string]any{"secrets": map[string]any{"git": map[string]any{"key": "github"}, "db": map[string]any{"key": "db"}}}
	locate := func() (Locations, error) { return Locate(t.Context(), c, "workflow:default/deploy", spec) }

	if l, err := Locate(t.Context(), c, "workflow:default/plain", map[string]any{}); err != nil || l.Param() != "{}" || asked != 0 {
		t.Errorf("none: %v %v, asked %d", l, err, asked)
	}
	body = `{"items": [{"field": "spec.secrets.db", "name": "db", "location": {"type": "vault", "path": "teams/a b/db"}},
		{"field": "spec.secrets.git", "name": "git", "location": {"type": "vault", "path": "teams/git", "property": "token"}}]}`
	l, err := locate()
	p := l.Param()
	var back Locations
	if err != nil || strings.ContainsAny(p, " \n\t") || json.Unmarshal([]byte(p), &back) != nil || back["db"]["path"] != "teams/a b/db" || back["git"]["property"] != "token" {
		t.Errorf("%s %v", p, err)
	}

	body = `{"items": [{"field": "spec.secrets.db", "name": "db", "reason": "Not yours."}, {"field": "spec.secrets.git", "name": "git", "location": {"type": "vault", "path": "x"}}]}`
	var u *Unusable
	if _, err := locate(); !errors.As(err, &u) || err.Error() != "secret db: Not yours." {
		t.Errorf("unusable: %v", err)
	}
	// One left out is not known yet, never "none".
	body = `{"items": [{"field": "spec.secrets.db", "name": "db", "location": {"type": "vault", "path": "x"}}]}`
	if _, err := locate(); !errors.Is(err, core.ErrUnavailable) {
		t.Errorf("left out: %v", err)
	}
	status, body = 404, `{"error": {"code": "capability_not_found", "message": "x"}}`
	if _, err := locate(); !errors.Is(err, core.ErrNotInstalled) || !strings.Contains(Unavailable(err), "install the secrets plugin") {
		t.Errorf("not installed: %v", err)
	}
	status = 503
	if _, err := locate(); err == nil || !strings.Contains(Unavailable(err), "Try again") {
		t.Errorf("down: %v", err)
	}
}
