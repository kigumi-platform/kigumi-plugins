package main

import (
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"io/fs"
	"maps"
	"mime"
	"net/http"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	openapiroute "kigumi.sadman.xyz/kigumi-plugins/sdk/go/route/openapi"
)

const (
	uiCapability    = "catalog-entity-ui.v1"
	badgeCapability = "badge.v1"
	defaultPrefix   = "/scorecards"
	cardID          = "summary"    // the card on the Overview
	tabID           = "scorecards" // the tab with every check
	levelBadgeID    = "level"
	maxBadgeText    = 16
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

// serveOpenAPI serves openapiDoc at /api<mount>/openapi.yml.
func serveOpenAPI(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/yaml")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Write(openapiDoc)
}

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
		sum := sha256.Sum256(b)
		ctype := mime.TypeByExtension(path.Ext(p))
		if ctype == "" {
			ctype = "text/plain; charset=utf-8"
		}
		out[strings.TrimPrefix(p, "web/")] = asset{b, ctype, `"` + hex.EncodeToString(sum[:8]) + `"`}
		return nil
	})
	return out
}

// pageCSP allows only this origin. shell.js adds inline speculation rules for
// prefetching.
const pageCSP = "default-src 'none'; script-src 'self' 'inline-speculation-rules'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; " +
	"font-src 'self' data:; connect-src 'self'; form-action 'self'; frame-ancestors 'none'; base-uri 'none'"

// servePage answers the Scorecards page; its script asks for the rest.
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
	if r.Method == http.MethodPost && r.URL.Path == "/api"+mountPrefix(r)+"/check" {
		s.handleCheck(w, r)
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		writeError(w, http.StatusMethodNotAllowed, "method_not_allowed", "use GET")
		return
	}
	switch strings.TrimPrefix(r.URL.Path, "/api"+mountPrefix(r)) {
	case "/openapi.yml":
		serveOpenAPI(w)
		return
	case "/results":
		s.handleEntity(w, r)
		return
	case "/overview":
		s.handleOverview(w, r)
		return
	case "/export":
		s.handleExport(w, r)
		return
	case mountPrefix(r):
		http.Redirect(w, r, mountPrefix(r)+"/", http.StatusMovedPermanently)
		return
	case mountPrefix(r) + "/":
		servePage(w)
		return
	case "/changes":
		if entityQuery(w, r) {
			s.handleChanges(w, r)
		}
		return
	}
	rest, ok := strings.CutPrefix(r.URL.Path, mountPrefix(r)+"/assets/")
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

// entityQuery reads the entity of the plugin's own API from ref, as the
// contract's paths name it.
func entityQuery(w http.ResponseWriter, r *http.Request) bool {
	kind, rest, ok := strings.Cut(r.URL.Query().Get("ref"), ":")
	ns, name, ok2 := strings.Cut(rest, "/")
	if !ok || !ok2 || kind == "" || ns == "" || name == "" || strings.Contains(name, "/") {
		writeError(w, http.StatusBadRequest, "bad_request", "ref is required: an entity's full ref, such as component:default/payments")
		return false
	}
	r.SetPathValue("kind", kind)
	r.SetPathValue("namespace", ns)
	r.SetPathValue("name", name)
	return true
}

// handleEntity answers the card and the tab: each scorecard with the
// entity's result.
func (s *server) handleEntity(w http.ResponseWriter, r *http.Request) {
	if !entityQuery(w, r) {
		return
	}
	results, complete, st, ok := s.resultsOf(w, r)
	if !ok {
		return
	}
	type itemJSON struct {
		Scorecard scorecardJSON `json:"scorecard"`
		Result    resultJSON    `json:"result"`
	}
	items := []itemJSON{}
	for _, res := range results {
		items = append(items, itemJSON{st.cards[res.Scorecard].json(s.now()), res})
	}
	// The platform's own first, as its level is the badge.
	slices.SortStableFunc(items, func(a, b itemJSON) int {
		first := func(x itemJSON) int {
			if st.cards[x.Scorecard.Ref].badge {
				return 0
			}
			return 1
		}
		return first(a) - first(b)
	})
	writeJSON(w, http.StatusOK, map[string]any{"items": items, "complete": complete})
}

// handleExtensions answers the card and the tab, on the kinds that
// scorecards measure.
func (s *server) handleExtensions(w http.ResponseWriter, r *http.Request) {
	st, ok := s.loadSet(w, r) // failing, the catalog keeps the list it has
	if !ok {
		return
	}
	kinds := map[string]bool{}
	for _, c := range st.cards {
		for _, k := range c.match.Kinds {
			kinds[k] = true
		}
	}
	items := []any{}
	if len(kinds) > 0 {
		match := map[string]any{"kinds": slices.Sorted(maps.Keys(kinds))}
		items = append(items,
			map[string]any{"id": cardID, "title": "Scorecards", "placement": "card", "width": "medium",
				"module": "/assets/scorecards.js", "element": "scorecards-summary", "match": match, "kit": true, "presence": true},
			map[string]any{"id": tabID, "title": "Scorecards", "placement": "tab",
				"module": "/assets/scorecards.js", "element": "scorecards-checks", "match": match, "kit": true, "presence": true})
	}
	body, _ := json.Marshal(map[string]any{"items": items})
	sum := sha256.Sum256(body)
	etag := `"` + hex.EncodeToString(sum[:8]) + `"`
	w.Header().Set("ETag", etag)
	if r.Header.Get("If-None-Match") == etag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Write(body)
}

// entityParam reads the entity of a question about one, given as entity.
func entityParam(w http.ResponseWriter, r *http.Request) bool {
	q := r.URL.Query()
	q.Set("ref", q.Get("entity"))
	r.URL.RawQuery = q.Encode()
	return entityQuery(w, r)
}

// handlePresence says whether an entity has results to show the person.
func (s *server) handlePresence(w http.ResponseWriter, r *http.Request) {
	if !entityParam(w, r) {
		return
	}
	results, complete, _, ok := s.resultsOf(w, r)
	if !ok {
		return
	}
	has := !complete || slices.ContainsFunc(results, func(x resultJSON) bool { return x.State != noneApply })
	writeJSON(w, http.StatusOK, map[string]any{"items": map[string]any{cardID: map[string]bool{"present": has}, tabID: map[string]bool{"present": has}}})
}

// handleBadges answers the level on the scorecard whose badge the platform
// shows (spec.badge): the first by name that has rated the entity.
func (s *server) handleBadges(w http.ResponseWriter, r *http.Request) {
	items := map[string]any{}
	if r.URL.Query().Get("entity") == "" { // it has no global badges
		writeJSON(w, http.StatusOK, map[string]any{"items": items})
		return
	}
	if !entityParam(w, r) {
		return
	}
	results, _, st, ok := s.resultsOf(w, r)
	if !ok {
		return
	}
	slices.SortFunc(results, func(a, b resultJSON) int { return strings.Compare(a.Scorecard, b.Scorecard) })
	for _, res := range results {
		c := st.cards[res.Scorecard]
		if !c.badge || res.State != rated {
			continue
		}
		title, color := c.scale.unrated, "gray"
		if i := c.scale.index(res.Level); i >= 0 {
			title, color = c.scale.levels[i].Title, c.scale.levels[i].Color
		}
		label := title + " on " + c.title
		if res.Score != nil {
			label += ", score " + strconv.Itoa(*res.Score) + " of 100"
		}
		items[levelBadgeID] = map[string]any{"subject": "Scorecard", "icon": "chart", "text": shorten(title, maxBadgeText), "tone": "neutral", "color": color, "label": label}
		break
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func shorten(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n-1]) + "…"
}
