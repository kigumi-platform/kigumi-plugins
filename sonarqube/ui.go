package main

import (
	"context"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"log/slog"
	"mime"
	"net/http"
	"path"
	"regexp"
	"slices"
	"strings"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/authz"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/catalog"
	openapiroute "kigumi.sadman.xyz/kigumi-plugins/sdk/go/route/openapi"
)

// The SonarQube tab and card (catalog-entity-ui.v1), and the plugin's own
// API, which they call as the signed-in user.

const (
	uiCapability  = "catalog-entity-ui.v1"
	defaultPrefix = "/sonarqube"
	tabID         = "quality"
	cardID        = "summary"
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
	case "/quality":
		s.handleQuality(w, r)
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

// kinds have the tab and card: those its rules are for.
func (st *settings) kinds() []string {
	var out []string
	for i := range st.rules {
		ks := st.rules[i].match.Kinds
		if len(ks) == 0 {
			ks = factKinds
		}
		for _, k := range ks {
			if !slices.Contains(out, k) {
				out = append(out, k)
			}
		}
	}
	slices.Sort(out)
	return out
}

func (s *server) handleExtensions(w http.ResponseWriter, r *http.Request) {
	items := []any{}
	if st := s.settings.Load(); st != nil && st.quality {
		match := map[string]any{"kinds": st.kinds()}
		items = append(items,
			map[string]any{"id": tabID, "title": "SonarQube", "placement": "tab",
				"module": "/assets/quality.js", "element": "sonarqube-quality", "match": match, "kit": true, "presence": true},
			map[string]any{"id": cardID, "title": "SonarQube", "placement": "card", "width": "small",
				"module": "/assets/quality.js", "element": "sonarqube-summary", "match": match, "kit": true, "presence": true})
	}
	body, _ := json.Marshal(map[string]any{"items": items})
	etag := etagOf(body)
	w.Header().Set("ETag", etag)
	if r.Header.Get("If-None-Match") == etag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Write(body)
}

// asker answers the project of the entity that the signed-in person asks
// about, when they may see it. t is nil when it has none, and may false
// without the permission. When ok is false, the answer is written.
func (s *server) asker(w http.ResponseWriter, r *http.Request) (ref string, t *target, why string, may, ok bool) {
	st, who := s.settings.Load(), r.Header.Get("X-Kigumi-Identity")
	if who == "" {
		writeError(w, http.StatusUnauthorized, "unauthenticated", "sign in first")
		return
	}
	if st == nil {
		writeError(w, http.StatusServiceUnavailable, "unavailable", "the plugin is starting; try again")
		return
	}
	ref = strings.ToLower(r.URL.Query().Get("entity"))
	if !refRE.MatchString(ref) {
		writeError(w, http.StatusBadRequest, "bad_entity", "entity is kind:namespace/name")
		return
	}
	away := func(err error) {
		if !errors.Is(err, context.Canceled) {
			slog.WarnContext(r.Context(), "can't read the entity", "entity", ref, "err", err)
		}
		writeError(w, http.StatusServiceUnavailable, "catalog_unavailable", "the catalog is unavailable right now")
	}
	switch _, err := s.catalog().ReadAs(r.Context(), ref, who); {
	case errors.Is(err, catalog.ErrNotFound):
		writeError(w, http.StatusNotFound, "not_found", "no such entity")
		return
	case err != nil:
		away(err)
		return
	}
	may, err := s.permissions().Allowed(r.Context(), who, authz.Check{Permission: s.permRead(), Resource: &authz.Resource{Type: "catalog-entity", Ref: ref}})
	if err != nil {
		slog.WarnContext(r.Context(), "can't check a permission", "permission", s.permRead(), "err", err)
		writeError(w, http.StatusServiceUnavailable, "permission_unavailable", "permissions can't be checked right now")
		return
	}
	if !st.quality || !may {
		return ref, nil, "", may, true
	}
	t, why, _, err = s.resolve(r.Context(), st, ref)
	if err != nil {
		away(err)
		return
	}
	return ref, t, why, true, true
}

// handlePresence says whether the tab and card have something to show. An
// annotation that finds nothing does: why.
func (s *server) handlePresence(w http.ResponseWriter, r *http.Request) {
	_, t, _, may, ok := s.asker(w, r)
	if !ok {
		return
	}
	has := false
	if may && t != nil {
		h := t.look()
		has = t.annotated || h.data != nil || h.tried && !h.missing
	}
	one := map[string]bool{"present": has}
	writeJSON(w, http.StatusOK, map[string]any{"items": map[string]any{tabID: one, cardID: one}})
}

// States of an entity's code quality.
const (
	stateMeasured    = "measured"
	stateNotAnalyzed = "notAnalyzed"
	stateNoProject   = "noProject"
	statePending     = "pending"
	stateUnavailable = "unavailable"
)

// pair is a measure of new code and of all.
type pair struct {
	New     *float64 `json:"new,omitempty"`
	Overall *float64 `json:"overall,omitempty"`
}

// rated is a measure with a rating, A to E, and what makes it.
type rated struct {
	NewRating any  `json:"newRating,omitempty"`
	Rating    any  `json:"rating,omitempty"`
	Issues    pair `json:"issues"`
}

type qualityJSON struct {
	State   string       `json:"state"`
	Message string       `json:"message,omitempty"`
	Project *projectJSON `json:"project,omitempty"`

	AnalyzedAt *time.Time `json:"analyzedAt,omitempty"`
	NewSince   *time.Time `json:"newSince,omitempty"`
	ReadAt     *time.Time `json:"readAt,omitempty"`

	Gate            *gate  `json:"gate,omitempty"`
	Coverage        *pair  `json:"coverage,omitempty"`
	Duplication     *pair  `json:"duplication,omitempty"`
	Lines           *pair  `json:"lines,omitempty"`
	Reliability     *rated `json:"reliability,omitempty"`
	Maintainability *rated `json:"maintainability,omitempty"`
	// Security is left out when a plugin that asks for the findings shows
	// them.
	Security *rated `json:"security,omitempty"`
}

type projectJSON struct {
	Key     string `json:"key"`
	Name    string `json:"name"`
	Version string `json:"version,omitempty"`
	Server  string `json:"server"`
	URL     string `json:"url"`
}

func (s *server) handleQuality(w http.ResponseWriter, r *http.Request) {
	_, t, why, may, ok := s.asker(w, r)
	if !ok {
		return
	}
	if !may {
		writeError(w, http.StatusForbidden, "forbidden", "you don't have permission to see its code quality ("+s.permRead()+")")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	if t == nil {
		if why == "" {
			why = "It has no project in SonarQube."
		}
		writeJSON(w, http.StatusOK, qualityJSON{State: stateNoProject, Message: why})
		return
	}
	h := t.look()
	p := h.data
	switch {
	case h.missing:
		writeJSON(w, http.StatusOK, qualityJSON{State: stateNoProject, Message: t.notFound()})
		return
	case p == nil && !h.tried:
		writeJSON(w, http.StatusOK, qualityJSON{State: statePending, Message: "Reading its project in " + t.server.title + "."})
		return
	case p == nil:
		writeJSON(w, http.StatusOK, qualityJSON{State: stateUnavailable, Message: t.server.title + " can't be read right now."})
		return
	}
	at := h.at.UTC()
	out := qualityJSON{State: stateNotAnalyzed, ReadAt: &at,
		Project: &projectJSON{Key: t.key, Name: p.Name, Version: p.Version, Server: t.server.title, URL: t.server.projectURL(t.key)}}
	if p.AnalyzedAt.IsZero() {
		writeJSON(w, http.StatusOK, out)
		return
	}
	analyzed := p.AnalyzedAt.UTC()
	out.State, out.AnalyzedAt, out.Gate = stateMeasured, &analyzed, p.Gate
	if !p.NewSince.IsZero() {
		since := p.NewSince.UTC()
		out.NewSince = &since
	}
	both := func(n, all *float64) *pair {
		if n == nil && all == nil {
			return nil
		}
		return &pair{n, all}
	}
	rate := func(rating, standard, newStandard, issues, standardIssues string) *rated {
		out := &rated{Rating: letter(p.either("software_quality_"+rating, standard)), NewRating: letter(p.either("new_software_quality_"+rating, newStandard)),
			Issues: pair{p.either("new_software_quality_"+issues, "new_"+standardIssues), p.either("software_quality_"+issues, standardIssues)}}
		if out.Rating == nil && out.Issues.Overall == nil {
			return nil
		}
		return out
	}
	out.Coverage = both(p.number("new_coverage"), p.number("coverage"))
	out.Duplication = both(p.number("new_duplicated_lines_density"), p.number("duplicated_lines_density"))
	out.Lines = both(p.number("new_lines"), p.number("ncloc"))
	out.Reliability = rate("reliability_rating", "reliability_rating", "new_reliability_rating", "reliability_issues", "bugs")
	out.Maintainability = rate("maintainability_rating", "sqale_rating", "new_maintainability_rating", "maintainability_issues", "code_smells")
	if !s.asked.Load() {
		out.Security = rate("security_rating", "security_rating", "new_security_rating", "security_issues", "vulnerabilities")
	}
	writeJSON(w, http.StatusOK, out)
}
