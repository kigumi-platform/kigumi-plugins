package health

import (
	"bytes"
	"crypto/sha256"
	"io"
	"net/http"
	"sync"
)

// maxConfig is the most of a config TakeConfig compares; a longer one is
// always passed on.
const maxConfig = 8 << 20

// TakeConfig is the handler of PUT /_kigumi/config: it passes a config on to
// apply, one at a time, unless it is the same as the last one apply took,
// which it answers 204. Every replica of core sends the plugin its config, and
// applying it again would start over what the plugin loads and serves.
//
//	mux.HandleFunc("PUT /_kigumi/config", health.TakeConfig(s.handleConfig))
func TakeConfig(apply http.HandlerFunc) http.HandlerFunc {
	var mu sync.Mutex
	var taken bool
	var last [sha256.Size]byte
	return func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		b, err := io.ReadAll(io.LimitReader(r.Body, maxConfig))
		whole := err == nil && len(b) < maxConfig
		sum := sha256.Sum256(b)
		if whole && taken && sum == last {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		r.Body = struct {
			io.Reader
			io.Closer
		}{io.MultiReader(bytes.NewReader(b), r.Body), r.Body}
		sw := &statusWriter{ResponseWriter: w}
		taken = false // nothing is known of it if apply panics
		apply(sw, r)
		taken, last = whole && sw.code == http.StatusNoContent, sum
	}
}

type statusWriter struct {
	http.ResponseWriter
	code int
}

func (w *statusWriter) WriteHeader(code int) {
	if w.code == 0 {
		w.code = code
	}
	w.ResponseWriter.WriteHeader(code)
}
