package main

import (
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"net/http"
	"regexp"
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

var (
	inboxPage   = loadAsset("inbox.html")
	inboxScript = loadAsset("inbox.js")
)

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

// serveUI answers the inbox page, its script, /api<mount>/notifications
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
	case rest == "/assets/inbox.js":
		h.Set("Content-Type", "text/javascript; charset=utf-8")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Cache-Control", "no-cache")
		h.Set("ETag", inboxScript.etag)
		if r.Header.Get("If-None-Match") == inboxScript.etag {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Write(inboxScript.body)
	case rest == "/":
		h.Set("Content-Type", "text/html; charset=utf-8")
		h.Set("Content-Security-Policy", pageCSP)
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "same-origin")
		h.Set("Cache-Control", "no-store")
		// The page is the same at any mount: its script finds the API from
		// where it was loaded.
		w.Write(inboxPage.body)
	default:
		http.NotFound(w, r)
	}
}
