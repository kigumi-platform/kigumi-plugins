package health

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestTakeConfig: a config the plugin has is not applied again; one it
// refused, or another one, is.
func TestTakeConfig(t *testing.T) {
	var got []string
	h := TakeConfig(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		got = append(got, string(b))
		if strings.Contains(string(b), "bad") {
			http.Error(w, "no", http.StatusBadRequest)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	for i, c := range []struct {
		body    string
		code    int
		applied int
	}{
		{`{"a":1}`, 204, 1}, {`{"a":1}`, 204, 1}, {`{"a":2}`, 204, 2}, {`{"a":1}`, 204, 3},
		{`{"bad":1}`, 400, 4}, {`{"bad":1}`, 400, 5}, {`{"a":1}`, 204, 6}, {`{"a":1}`, 204, 6},
	} {
		rec := httptest.NewRecorder()
		h(rec, httptest.NewRequest("PUT", "/_kigumi/config", strings.NewReader(c.body)))
		if rec.Code != c.code || len(got) != c.applied {
			t.Errorf("%d: %s: status %d, applied %d times; want %d, %d", i, c.body, rec.Code, len(got), c.code, c.applied)
		}
	}
}
