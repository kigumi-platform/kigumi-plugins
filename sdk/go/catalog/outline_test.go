package catalog

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
)

func TestOutline(t *testing.T) {
	status := http.StatusOK
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != outlinePath || r.Header.Get("X-Kigumi-Identity") != "who" || !slices.Equal(r.URL.Query()["kind"], []string{"component", "system"}) {
			t.Errorf("asked %s as %q", r.URL, r.Header.Get("X-Kigumi-Identity"))
		}
		if status == http.StatusOK {
			w.Header().Set("ETag", `"one"`)
			if r.Header.Get("If-None-Match") == `"one"` {
				w.WriteHeader(http.StatusNotModified)
				return
			}
		}
		w.WriteHeader(status)
		w.Write([]byte(`{"items": [{"ref": "component:default/pay", "title": "Pay", "owner": "group:default/team", "ancestors": ["system:default/billing"]}], "complete": true}`))
	}))
	t.Cleanup(srv.Close)
	c := &Client{Core: srv.URL, Token: "tok"}
	out, err := c.Outline(t.Context(), "who", nil, "component", "system")
	if err != nil || !out.Complete || len(out.Items) != 1 || out.Items[0].Owner != "group:default/team" || len(out.Items[0].Ancestors) != 1 {
		t.Errorf("%+v %v", out, err)
	}
	if again, err := c.Outline(t.Context(), "who", out, "component", "system"); err != nil || again != out {
		t.Errorf("unchanged: %+v %v", again, err)
	}
	if other, err := c.Outline(t.Context(), "who", &Outline{ETag: `"two"`}, "component", "system"); err != nil || len(other.Items) != 1 || other.ETag != `"one"` {
		t.Errorf("changed: %+v %v", other, err)
	}
	status = http.StatusServiceUnavailable
	var e *Error
	if _, err := c.Outline(t.Context(), "who", nil, "component", "system"); !errors.As(err, &e) || e.Status != status {
		t.Errorf("down: %v", err)
	}
}
