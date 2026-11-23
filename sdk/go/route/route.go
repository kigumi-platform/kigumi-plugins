// Package route names the route that answers each request to core, in
// the X-Kigumi-Route response header, so core's request metrics count a
// plugin's requests by route pattern, such as "GET /api/things/{id}",
// rather than by raw path:
//
//	s.mux = http.NewServeMux()
//	s.mux.HandleFunc("GET /api/things/{id}", s.handleThing)
//	...
//	route.Named(s.mux).ServeHTTP(w, r)
//
// Core removes the header before the client sees it.
package route

import "net/http"

// Header is the response header naming the route.
const Header = "X-Kigumi-Route"

// Set names the route of a request routed by hand, as its OpenAPI path
// goes, such as "GET /workflows/{namespace}/{name}/gate", before the
// answer starts. It replaces what Named set for a catch-all.
func Set(w http.ResponseWriter, pattern string) {
	w.Header().Set(Header, pattern)
}

// Named serves mux, naming the pattern of the route that answers each
// request; none when no route does.
func Named(mux *http.ServeMux) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, pattern := mux.Handler(r); pattern != "" {
			w.Header().Set(Header, pattern)
		}
		mux.ServeHTTP(w, r)
	})
}
