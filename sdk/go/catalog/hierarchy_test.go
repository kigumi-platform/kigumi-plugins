package catalog

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestHierarchy(t *testing.T) {
	asked := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked++
		if r.URL.Path != ancestorsPath || r.Header.Get("X-Kigumi-Identity") != "" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("ETag", `"t1"`)
		if r.Header.Get("If-None-Match") == `"t1"` {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Write([]byte(`{"items": [{"ref": "Component:default/Pay", "ancestors": ["system:default/billing"]}, {"ref": "system:default/billing", "ancestors": []}], "complete": false}`))
	}))
	t.Cleanup(srv.Close)
	c := &Client{Core: srv.URL, Token: "tok"}
	h, err := c.Hierarchy(t.Context(), nil)
	if err != nil || h.ETag != `"t1"` || h.Complete || len(h.Ancestors) != 2 {
		t.Fatalf("%+v %v", h, err)
	}
	if again, err := c.Hierarchy(t.Context(), h); err != nil || again != h || asked != 2 {
		t.Errorf("unchanged: %v %v", again, err)
	}
	if as, err := h.Of("component:default/pay"); err != nil || len(as) != 1 {
		t.Errorf("pay: %v %v", as, err)
	}
	if as, err := h.Of("system:default/billing"); err != nil || len(as) != 0 {
		t.Errorf("billing: %v %v", as, err)
	}
	// Not in an incomplete answer: cannot be told; in a complete one,
	// inside nothing.
	if _, err := h.Of("component:default/new"); err == nil {
		t.Error("incomplete: no error")
	}
	h.Complete = true
	if as, err := h.Of("component:default/new"); err != nil || as != nil {
		t.Errorf("complete: %v %v", as, err)
	}
	if _, err := (*Hierarchy)(nil).Of("x:default/y"); err == nil {
		t.Error("unavailable: no error")
	}
	srv.Config.Handler = http.NotFoundHandler()
	if _, err := c.Hierarchy(t.Context(), nil); err != ErrNoCatalog {
		t.Errorf("no catalog: %v", err)
	}
}
