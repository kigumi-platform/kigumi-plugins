package main

import (
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"io/fs"
	"mime"
	"net/http"
	"path"
	"regexp"
	"strconv"
	"strings"

	openapiroute "kigumi.sadman.xyz/kigumi-plugins/sdk/go/route/openapi"
)

const (
	uiCapability    = "catalog-entity-ui.v1"
	badgeCapability = "badge.v1"
	defaultPrefix   = "/security"
	cardID          = "summary"
	badgeID         = "problems"
	pageName        = "page.html"
)

//go:embed web
var webFS embed.FS

// openapiDoc documents the plugin's own API; the manifest points core at it
// (api.openapi).
//
//go:embed openapi.yml
var openapiDoc []byte

// apiRoutes names the API's requests for core's metrics, by the API
// document's paths.
var apiRoutes = openapiroute.MustPaths(openapiDoc)

// asset is a static file with its ETag, computed once.
type asset struct {
	body  []byte
	ctype string
	etag  string
}

var assets = loadAssets()

func loadAssets() map[string]asset {
	out := map[string]asset{}
	_ = fs.WalkDir(webFS, "web", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, _ := webFS.ReadFile(p)
		ctype := mime.TypeByExtension(path.Ext(p))
		if ctype == "" {
			ctype = "text/plain; charset=utf-8"
		}
		out[strings.TrimPrefix(p, "web/")] = asset{b, ctype, etagOf(b)}
		return nil
	})
	return out
}

func etagOf(b []byte) string {
	sum := sha256.Sum256(b)
	return `"` + hex.EncodeToString(sum[:8]) + `"`
}

// pageCSP allows only this origin. shell.js adds inline speculation rules for
// prefetching.
const pageCSP = "default-src 'none'; script-src 'self' 'inline-speculation-rules'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; " +
	"font-src 'self' data:; connect-src 'self'; form-action 'self'; frame-ancestors 'none'; base-uri 'none'"

// servePage answers the page; its script asks for the rest.
func servePage(w http.ResponseWriter) {
	h := w.Header()
	h.Set("Content-Type", assets[pageName].ctype)
	h.Set("Content-Security-Policy", pageCSP)
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("X-Frame-Options", "DENY")
	h.Set("Referrer-Policy", "same-origin")
	h.Set("Cache-Control", "no-store")
	w.Write(assets[pageName].body)
}

var prefixRE = regexp.MustCompile(`^(/[A-Za-z0-9._~-]+)+$`)

// mountPrefix reads X-Forwarded-Prefix. Only plain absolute paths are accepted
// (never "//host" or a scheme).
func mountPrefix(r *http.Request) string {
	p := strings.TrimRight(r.Header.Get("X-Forwarded-Prefix"), "/")
	if prefixRE.MatchString(p) {
		return p
	}
	return defaultPrefix
}

func (s *server) serveUI(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		writeError(w, http.StatusMethodNotAllowed, "method_not_allowed", "use GET")
		return
	}
	mount := mountPrefix(r)
	switch strings.TrimPrefix(r.URL.Path, "/api"+mount) {
	case "/openapi.yml":
		w.Header().Set("Content-Type", "application/yaml")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Write(openapiDoc)
		return
	case "/overview":
		s.handleOverview(w, r)
		return
	case "/export":
		s.handleExport(w, r)
		return
	case "/teams":
		s.handleTeams(w, r)
		return
	case "/problem":
		s.handleProblem(w, r)
		return
	case "/entity":
		s.handleEntity(w, r)
		return
	case "/entity/problems":
		s.handleEntityProblems(w, r)
		return
	case "/images":
		s.handleImages(w, r)
		return
	case mount:
		http.Redirect(w, r, mount+"/", http.StatusMovedPermanently)
		return
	case mount + "/":
		servePage(w)
		return
	}
	rest, ok := strings.CutPrefix(r.URL.Path, mount+"/assets/")
	a, found := assets[rest]
	if !ok || !found {
		writeError(w, http.StatusNotFound, "not_found", "no such endpoint")
		return
	}
	h := w.Header()
	h.Set("Content-Type", a.ctype)
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Cache-Control", "no-cache")
	h.Set("ETag", a.etag)
	if r.Header.Get("If-None-Match") == a.etag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.Write(a.body)
}

// cardKinds have the card: what runs software, and Repositories, for the
// code in them that is no service's.
var cardKinds = []string{"component", "instance", "resource", "repository"}

// handleExtensions answers the card.
func (s *server) handleExtensions(w http.ResponseWriter, r *http.Request) {
	body, _ := json.Marshal(map[string]any{"items": []any{
		map[string]any{"id": cardID, "title": "Security", "placement": "card", "width": "medium",
			"module": "/assets/security.js", "element": "security-summary", "match": map[string]any{"kinds": cardKinds}, "kit": true, "presence": true},
	}})
	etag := etagOf(body)
	w.Header().Set("ETag", etag)
	if r.Header.Get("If-None-Match") == etag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Write(body)
}

// handlePresence says whether the card has something to show: not for a
// library, which nothing deploys, unless somebody scanned it.
func (s *server) handlePresence(w http.ResponseWriter, r *http.Request) {
	_, k, ok := s.one(w, r, "entity")
	if !ok {
		return
	}
	has := k != nil && k.standing != nil && (k.standing.How != "" || k.standing.Images > 0 || k.standing.Scanned || k.standing.Searched || k.tries > 0 || k.standing.numbers(0) != countsJSON{})
	writeJSON(w, http.StatusOK, map[string]any{"items": map[string]any{cardID: map[string]bool{"present": has}}})
}

// handleBadges answers a badge only for what someone has to act on at once.
func (s *server) handleBadges(w http.ResponseWriter, r *http.Request) {
	items := map[string]any{}
	if r.URL.Query().Get("entity") == "" { // it has no global badges
		writeJSON(w, http.StatusOK, map[string]any{"items": items})
		return
	}
	p, k, ok := s.one(w, r, "entity")
	if !ok {
		return
	}
	if k != nil && k.standing != nil {
		late, most := k.standing.late(p.today)
		switch now := k.standing.FixNow; {
		case now > 0:
			items[badgeID] = map[string]any{"subject": "Security", "icon": "shield", "text": "Fix now", "tone": "danger", "label": plural(now, "problem", "problems") + " to fix now"}
		case late > 0:
			items[badgeID] = map[string]any{"subject": "Security", "icon": "shield", "text": "Overdue", "tone": "warning", "label": plural(late, "problem", "problems") + " late, by up to " + plural(most, "day", "days")}
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func plural(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return strconv.Itoa(n) + " " + many
}
