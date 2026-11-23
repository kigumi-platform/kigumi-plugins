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

import (
	"net/http"
	"slices"
	"strings"
)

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

// Paths names requests by the paths of an OpenAPI document, for an API
// routed by hand: the document is the one list of its routes.
type Paths struct {
	routes []pathRoute
}

type pathRoute struct {
	segs    []string // "" for a {parameter}
	path    string
	methods map[string]bool
}

// NewPaths names requests by paths, each a path of the API with
// {parameters} and the methods it takes, such as
// {"/things/{id}": {"GET", "DELETE"}}. The openapi package reads them from
// an OpenAPI document.
func NewPaths(paths map[string][]string) *Paths {
	p := &Paths{}
	for path, ms := range paths {
		pr := pathRoute{path: path, methods: map[string]bool{}}
		for _, s := range strings.Split(strings.Trim(path, "/"), "/") {
			if strings.HasPrefix(s, "{") && strings.HasSuffix(s, "}") {
				s = ""
			}
			pr.segs = append(pr.segs, s)
		}
		for _, m := range ms {
			if op := strings.ToUpper(m); slices.Contains(methods, op) {
				pr.methods[op] = true
			}
		}
		p.routes = append(p.routes, pr)
	}
	return p
}

var methods = []string{"GET", "PUT", "POST", "DELETE", "PATCH", "HEAD", "OPTIONS"}

// Name is the route of a request for path, relative to where the
// document's paths start, such as "GET /things/{id}"; "" when the
// document has no such operation. A literal segment wins over a
// parameter, as in OpenAPI. HEAD is named as GET when only GET is there.
func (p *Paths) Name(method, path string) string {
	segs := strings.Split(strings.Trim(path, "/"), "/")
	best, bestLit := "", -1
	for _, pr := range p.routes {
		if len(pr.segs) != len(segs) {
			continue
		}
		lit := 0
		ok := true
		for i, s := range pr.segs {
			switch {
			case s == "":
				if segs[i] == "" {
					ok = false
				}
			case s == segs[i]:
				lit++
			default:
				ok = false
			}
			if !ok {
				break
			}
		}
		if !ok || lit <= bestLit {
			continue
		}
		m := method
		if m == http.MethodHead && !pr.methods[m] {
			m = http.MethodGet
		}
		if !pr.methods[m] {
			continue
		}
		best, bestLit = m+" "+pr.path, lit
	}
	return best
}

// SetFrom names the request by p, when p has its operation; otherwise
// what was set stays.
func SetFrom(w http.ResponseWriter, p *Paths, method, path string) {
	if name := p.Name(method, path); name != "" {
		Set(w, name)
	}
}

// Names of a plugin's pages and assets, whatever page or file is asked.
const (
	PageRoute  = "/{page...}"
	AssetRoute = "/assets/{file...}"
)

// Page names a request a plugin routes by hand under its mount prefix:
// one to /api<prefix> by api's paths ("GET /openapi.yml" for the
// document itself), an asset under <prefix>/assets/ or <prefix>/-/assets/
// as AssetRoute, and any other page as PageRoute. An API call api has no
// operation for keeps what was set; so does a method that is not HTTP's.
func Page(w http.ResponseWriter, r *http.Request, prefix string, api *Paths) {
	if !slices.Contains(methods, r.Method) {
		return
	}
	if rest, ok := strings.CutPrefix(r.URL.Path, "/api"+prefix); ok && (rest == "" || rest[0] == '/') {
		if rest == "/openapi.yml" && (r.Method == http.MethodGet || r.Method == http.MethodHead) {
			Set(w, "GET /openapi.yml")
		} else if api != nil {
			SetFrom(w, api, r.Method, rest)
		}
		return
	}
	rest, ok := strings.CutPrefix(r.URL.Path, prefix)
	if !ok {
		return
	}
	if strings.HasPrefix(rest, "/assets/") || strings.HasPrefix(rest, "/-/assets/") {
		Set(w, r.Method+" "+AssetRoute)
		return
	}
	Set(w, r.Method+" "+PageRoute)
}

// Hand serves mux as Named does, and names a request its catch-all, such
// as "/" or "/api/", takes with Page.
func Hand(mux *http.ServeMux, api *Paths, prefix func(*http.Request) string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, pattern := mux.Handler(r)
		switch {
		case pattern == "":
		case !strings.Contains(pattern, " ") && strings.HasSuffix(pattern, "/"):
			Page(w, r, prefix(r), api)
		default:
			w.Header().Set(Header, pattern)
		}
		mux.ServeHTTP(w, r)
	})
}
