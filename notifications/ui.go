package main

import (
	"bytes"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"net/http"
	"regexp"
	"slices"
	"strings"
)

//go:embed web
var webFS embed.FS

// openapiDoc documents the plugin's own API; the manifest points core at it
// (api.openapi).
//
//go:embed openapi.yml
var openapiDoc []byte

// pageCSP allows only this origin. shell.js adds inline speculation rules for
// prefetching.
const pageCSP = "default-src 'none'; script-src 'self' 'inline-speculation-rules'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; " +
	"font-src 'self' data:; connect-src 'self'; form-action 'self'; frame-ancestors 'none'; base-uri 'none'"

// asset is a file the plugin serves, with its ETag.
type asset struct {
	body []byte
	etag string
}

func loadAsset(name string) asset {
	b, _ := webFS.ReadFile("web/" + name)
	sum := sha256.Sum256(b)
	return asset{b, `"` + hex.EncodeToString(sum[:8]) + `"`}
}

// loadAdminPage loads a page for /admin/<page>/, a level deeper than the
// others, so it loads its script from two levels up. It is an
// administrator's page, so the shell does not draw it as part of the
// person's Settings.
func loadAdminPage(name string) asset {
	a := loadAsset(name)
	a.body = bytes.ReplaceAll(a.body, []byte(`src="../assets/`), []byte(`src="../../assets/`))
	a.body = bytes.Replace(a.body, []byte(`<kigumi-shell>`), []byte(`<kigumi-shell admin>`), 1)
	sum := sha256.Sum256(a.body)
	a.etag = `"` + hex.EncodeToString(sum[:8]) + `"`
	return a
}

// pages are the plugin's pages, by path under the mount; scripts their
// scripts, by name under /assets/.
var (
	pages = map[string]asset{
		"/":             loadAsset("inbox.html"),
		"/preferences/": loadAsset("preferences.html"),
		"/silences/":    loadAsset("silences.html"),
		"/deliveries/":  loadAsset("deliveries.html"),
		// The same pages for administrators, with everyone's.
		"/admin/deliveries/": loadAdminPage("deliveries.html"),
		"/admin/groups/":     loadAdminPage("preferences.html"),
		"/admin/silences/":   loadAdminPage("silences.html"),
	}
	scripts = map[string]asset{}
)

func init() {
	for _, name := range []string{"common.js", "inbox.js", "preferences.js", "silences.js", "deliveries.js"} {
		scripts[name] = loadAsset(name)
	}
}

var prefixRE = regexp.MustCompile(`^(/[A-Za-z0-9._~-]+)+$`)

// mountPrefix reads X-Forwarded-Prefix. Only plain absolute paths are accepted
// (never "//host" or a scheme), so links built from it cannot leave the site.
func mountPrefix(r *http.Request) string {
	p := strings.TrimRight(r.Header.Get("X-Forwarded-Prefix"), "/")
	if prefixRE.MatchString(p) {
		return p
	}
	return defaultMount
}

// serveUI answers the pages, their scripts, /api<mount>/notifications
// and the API document.
func (s *server) serveUI(w http.ResponseWriter, r *http.Request) {
	prefix := mountPrefix(r)
	if r.URL.Path == "/api"+prefix+"/openapi.yml" && (r.Method == http.MethodGet || r.Method == http.MethodHead) {
		w.Header().Set("Content-Type", "application/yaml")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Write(openapiDoc)
		return
	}
	if rest, ok := strings.CutPrefix(r.URL.Path, "/api"+prefix+"/notifications"); ok && (rest == "" || strings.HasPrefix(rest, "/")) {
		s.serveAPI(w, r, rest)
		return
	}
	if rest, ok := strings.CutPrefix(r.URL.Path, "/api"+prefix+"/"); ok {
		what, sub, _ := strings.Cut(rest, "/")
		if slices.Contains([]string{"preferences", "groups", "silences", "deliveries", "channels"}, what) {
			if sub != "" {
				sub = "/" + sub
			}
			s.serveSettings(w, r, what, sub)
			return
		}
	}
	if strings.HasPrefix(r.URL.Path, "/api/") {
		writeError(w, http.StatusNotFound, "not_found", "not found")
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	rest, ok := strings.CutPrefix(r.URL.Path, prefix)
	h := w.Header()
	switch {
	case !ok:
		http.NotFound(w, r)
	case rest == "":
		http.Redirect(w, r, prefix+"/", http.StatusMovedPermanently)
	case strings.HasPrefix(rest, "/assets/") && scripts[rest[len("/assets/"):]].body != nil:
		js := scripts[rest[len("/assets/"):]]
		h.Set("Content-Type", "text/javascript; charset=utf-8")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Cache-Control", "no-cache")
		h.Set("ETag", js.etag)
		if r.Header.Get("If-None-Match") == js.etag {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Write(js.body)
	case pages[rest].body != nil:
		h.Set("Content-Type", "text/html; charset=utf-8")
		h.Set("Content-Security-Policy", pageCSP)
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "same-origin")
		h.Set("Cache-Control", "no-store")
		// The pages are the same at any mount: their scripts find the API
		// from where they were loaded.
		w.Write(pages[rest].body)
	case pages[rest+"/"].body != nil:
		// rest is the path of one of the pages.
		// nosemgrep: go.lang.security.injection.open-redirect.open-redirect
		http.Redirect(w, r, prefix+rest+"/", http.StatusMovedPermanently)
	default:
		http.NotFound(w, r)
	}
}
