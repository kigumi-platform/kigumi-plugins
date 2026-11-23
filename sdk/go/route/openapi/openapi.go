// Package openapi reads route names from a plugin's OpenAPI document, for
// route.Page and route.Hand: the document is the one list of the routes
// of an API routed by hand.
package openapi

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/route"
)

// Paths reads the paths and their operations of an OpenAPI document.
func Paths(doc []byte) (*route.Paths, error) {
	var d struct {
		Paths map[string]map[string]any `yaml:"paths"`
	}
	if err := yaml.Unmarshal(doc, &d); err != nil {
		return nil, fmt.Errorf("openapi: read the document: %w", err)
	}
	paths := map[string][]string{}
	for path, ops := range d.Paths {
		for m := range ops {
			paths[path] = append(paths[path], m) // parameters, summary and such are not methods: dropped
		}
	}
	return route.NewPaths(paths), nil
}

// MustPaths is Paths for a document embedded in the plugin.
func MustPaths(doc []byte) *route.Paths {
	p, err := Paths(doc)
	if err != nil {
		panic(err)
	}
	return p
}

// Check sends h, a plugin's handler, one request for each operation of
// its API document, under base such as "/api/things" and with header
// (the plugin token), and answers what h did not name as the document
// does, so a plugin test can tie its routing to its document. Parameters
// are filled with "x"; each request may take at most two seconds.
func Check(h http.Handler, doc []byte, base string, header http.Header) ([]string, error) {
	var d struct {
		Paths map[string]map[string]any `yaml:"paths"`
	}
	if err := yaml.Unmarshal(doc, &d); err != nil {
		return nil, fmt.Errorf("openapi: read the document: %w", err)
	}
	var problems []string
	for path, ops := range d.Paths {
		filled := param.ReplaceAllString(path, "x")
		for m := range ops {
			method := strings.ToUpper(m)
			if !slices.Contains([]string{"GET", "PUT", "POST", "DELETE", "PATCH"}, method) {
				continue
			}
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			r := httptest.NewRequestWithContext(ctx, method, base+filled, strings.NewReader("{}"))
			maps.Copy(r.Header, header)
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, r)
			cancel()
			if want, got := method+" "+path, rec.Header().Get(route.Header); got != want {
				problems = append(problems, fmt.Sprintf("%s %s is named %q", method, base+filled, got))
			}
		}
	}
	slices.Sort(problems)
	return problems, nil
}

var param = regexp.MustCompile(`\{[^}]+\}`)
