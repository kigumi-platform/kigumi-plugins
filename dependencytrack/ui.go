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
	"maps"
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
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/toolprojects"
)

// The Dependency-Track tab and card (catalog-entity-ui.v1), and the plugin's own
// API, which they call as the signed-in user.

const (
	uiCapability  = "catalog-entity-ui.v1"
	defaultPrefix = "/dependencytrack"
	tabID         = "policies"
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
	case "/project":
		s.handleProject(w, r)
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

func (s *server) handleExtensions(w http.ResponseWriter, r *http.Request) {
	items := []any{}
	if st := s.settings.Load(); st != nil && st.policies {
		match := map[string]any{"kinds": append(st.config.Rules.Kinds(factKinds), "instance")}
		items = append(items,
			map[string]any{"id": tabID, "title": tool.Name, "placement": "tab",
				"module": "/assets/dependencytrack.js", "element": "dependencytrack-policies", "match": match, "kit": true, "presence": true},
			map[string]any{"id": cardID, "title": tool.Name, "placement": "card", "width": "small",
				"module": "/assets/dependencytrack.js", "element": "dependencytrack-summary", "match": match, "kit": true, "presence": true})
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
func (s *server) asker(w http.ResponseWriter, r *http.Request) (ref string, t *toolprojects.Target, why string, may, ok bool) {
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
	if !toolprojects.IsRef(ref) {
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
	if !st.policies || !may {
		return ref, nil, "", may, true
	}
	found, err := s.projects.Resolve(r.Context(), ref)
	if err != nil {
		away(err)
		return
	}
	return ref, found.Target, found.Why, true, true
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
		h := s.projects.Look(t)
		has = t.Annotated || h.Data != nil || h.Tried && !h.Missing
	}
	one := map[string]bool{"present": has}
	writeJSON(w, http.StatusOK, map[string]any{"items": map[string]any{tabID: one, cardID: one}})
}

// States of an entity's project.
const (
	stateKnown       = "known"
	stateNotDeployed = "notDeployed" // an instance nobody deployed to
	stateNoProject   = "noProject"
	statePending     = "pending"
	stateUnavailable = "unavailable"
)

type projectJSON struct {
	State   string `json:"state"`
	Message string `json:"message,omitempty"`
	// The rest comes with known.
	Name     string        `json:"name,omitempty"`
	Server   string        `json:"server,omitempty"`
	ReadAt   *time.Time    `json:"readAt,omitempty"`
	Versions []versionJSON `json:"versions,omitempty"`
}

// Why a version is shown.
const (
	becauseDeployed   = "deployed"
	becauseLatest     = "latest"
	becauseConfigured = "configured"
)

type versionJSON struct {
	Version string       `json:"version"`
	Because string       `json:"because"`
	RunsIn  []runsInJSON `json:"runsIn,omitempty"`
	// Found is false for one that Dependency-Track doesn't have. The rest is
	// left out then, and without an SBOM.
	Found      bool        `json:"found"`
	URL        string      `json:"url,omitempty"`
	UploadedAt *time.Time  `json:"uploadedAt,omitempty"`
	AnalyzedAt *time.Time  `json:"analyzedAt,omitempty"`
	Analyzing  bool        `json:"analyzing,omitempty"`
	Components int         `json:"components,omitempty"`
	Outdated   int         `json:"outdated,omitempty"`
	Violations []violation `json:"violations,omitempty"`
	// Total is how many there are in all, by level.
	Total           *levelsJSON `json:"total,omitempty"`
	Vulnerabilities *counts     `json:"vulnerabilities,omitempty"`
}

type levelsJSON struct {
	Violations int `json:"violations"`
	Warnings   int `json:"warnings"`
	Infos      int `json:"infos"`
}

type runsInJSON struct {
	Entity      string `json:"entity"`
	Environment string `json:"environment,omitempty"`
}

func (s *server) handleProject(w http.ResponseWriter, r *http.Request) {
	ref, t, why, may, ok := s.asker(w, r)
	if !ok {
		return
	}
	if !may {
		writeError(w, http.StatusForbidden, "forbidden", "you don't have permission to see its policy violations ("+s.permRead()+")")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	say := func(state, message string) {
		writeJSON(w, http.StatusOK, projectJSON{State: state, Message: message})
	}
	if t == nil {
		if why == "" {
			why = "It has no project in " + tool.Name + "."
		}
		say(stateNoProject, why)
		return
	}
	h := s.projects.Look(t)
	p := h.Data
	switch {
	case h.Missing:
		say(stateNoProject, t.NotFound())
		return
	case p == nil && !h.Tried:
		say(statePending, "Reading its project in "+t.Title+".")
		return
	case p == nil || p.Entities[ref] == nil && h.Err != nil:
		say(stateUnavailable, "Couldn't reach "+t.Title+". Trying again soon.")
		return
	case p.Entities[ref] == nil:
		say(statePending, "Reading its project in "+t.Title+".")
		return
	}
	at := h.At.UTC()
	out := projectJSON{State: stateKnown, Name: p.Name, Server: t.Title, ReadAt: &at, Versions: s.versionsOf(r, t, p, ref)}
	if len(out.Versions) == 0 {
		switch of := p.Entities[ref]; {
		case p.away(ref):
			say(stateUnavailable, "Couldn't load deployments. Trying again soon.")
		case of.Of != "":
			say(stateNotDeployed, "Nothing is deployed here yet.")
		default:
			say(stateNoProject, "Its project in "+t.Title+" has no SBOM yet. Upload one in the build.")
		}
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// versionsOf are the versions of ref to show: what it runs, or its instances
// that the person can see.
func (s *server) versionsOf(r *http.Request, t *toolprojects.Target, p *snapshot, ref string) []versionJSON {
	of := p.Entities[ref]
	byName := map[string]*versionJSON{}
	add := func(r *runs, at *runsInJSON) {
		take := func(name string, v *release) {
			j := byName[name]
			if j == nil {
				j = s.versionOf(t, name, v)
				byName[name] = j
			}
			switch {
			case r.Deployed:
				j.Because = becauseDeployed
			case r.Chosen:
				j.Because = becauseConfigured
			default:
				j.Because = becauseLatest
			}
			if at != nil {
				j.RunsIn = append(j.RunsIn, *at)
			}
		}
		for _, name := range r.Versions {
			take(name, p.Versions[name])
		}
		for _, name := range r.Absent {
			take(name, nil)
		}
	}
	add(of, nil)
	if of.Instances {
		for _, i := range slices.Sorted(maps.Keys(p.Entities)) {
			if x := p.Entities[i]; x.Of == ref {
				at := &runsInJSON{Entity: i, Environment: x.Environment}
				if _, err := s.catalog().ReadAs(r.Context(), i, r.Header.Get("X-Kigumi-Identity")); err != nil {
					at = nil // that it runs is no secret, where is
				}
				add(x, at)
			}
		}
	}
	out := []versionJSON{}
	for _, name := range slices.Sorted(maps.Keys(byName)) {
		out = append(out, *byName[name])
	}
	return out
}

func (s *server) versionOf(t *toolprojects.Target, name string, v *release) *versionJSON {
	if v == nil {
		return &versionJSON{Version: name}
	}
	out := &versionJSON{Version: v.Version, Found: true, URL: s.link(t, v, "policyViolations"), UploadedAt: orNil(v.UploadedAt), AnalyzedAt: orNil(v.AnalyzedAt), Analyzing: s.pending(v)}
	if v.UploadedAt.IsZero() {
		out.URL = s.link(t, v, "overview")
		return out
	}
	out.Components, out.Outdated, out.Total = v.Components, v.Outdated, &levelsJSON{}
	for _, x := range v.Violations {
		switch x.Level {
		case "violation":
			out.Total.Violations++
		case "warning":
			out.Total.Warnings++
		default:
			out.Total.Infos++
		}
	}
	out.Violations = v.Violations[:min(len(v.Violations), maxViolations)]
	out.Vulnerabilities = &v.Counts
	return out
}
