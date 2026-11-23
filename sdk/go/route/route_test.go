package route

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestNamed(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/things/{id}", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		Set(w, "GET /things/{id}") // routed by hand
	})
	h := Named(mux)
	for path, want := range map[string]string{"/api/things/42": "GET /api/things/{id}", "/hand/1": "GET /things/{id}"} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest("GET", path, nil))
		if got := rec.Header().Get(Header); got != want {
			t.Errorf("%s: %q, want %q", path, got, want)
		}
	}
}
