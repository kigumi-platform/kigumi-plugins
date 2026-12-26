package main

import (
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
	"strings"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/authz"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/catalog"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/entitymatch"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/permissions"
	openapiroute "kigumi.sadman.xyz/kigumi-plugins/sdk/go/route/openapi"
)

// The plugin's tabs on a Repository's page (catalog-entity-ui.v1): its
// pull requests and its branches, read from the git host as scm.v1's
// listPullRequests and listBranches answer them, through the plugin's own
// API, which the tabs call as the signed-in user.

const (
	entityUICapability = "catalog-entity-ui.v1"
	defaultPrefix      = "/scm"
	tabPullRequests    = "pull-requests"
	tabBranches        = "branches"
	// tabEntity is the Pull requests tab of an entity kept in
	// repositories, such as a component in a monorepo.
	tabEntity = "entity-pull-requests"
	// maxSources is the most repositories of an entity looked at, as its
	// tab shows.
	maxSources = 5
)

// defaultTab is the entities with the tabs unless config says: git
// Repositories.
func defaultTab() *entitymatch.Match {
	return &entitymatch.Match{Kinds: []string{"repository"}, Types: []string{"git"}}
}

// defaultEntityTab is the entities with the Pull requests tab of their
// folders unless config says: those kept in repositories whose pages
// people browse by.
func defaultEntityTab() *entitymatch.Match {
	return &entitymatch.Match{Kinds: []string{"component", "api", "resource", "system"}}
}

// extensionsAnswer is an answer to the catalog's extensions call.
type extensionsAnswer struct {
	body     []byte
	etag     string
	withheld bool // the tabs are left out: their match has not, which the catalog does not apply
}

// extensionsFor is the catalog-entity-ui.v1 answer: the Repository's two
// tabs on the entities tab selects and the Pull requests tab of their
// folders on those entity selects, drawn with the page's kit, and hidden
// where the viewer can't read them (presence). withNot says the catalog
// applies not; one that does not gets no tab whose match has a not.
func extensionsFor(tab, entity *entitymatch.Match, withNot bool) extensionsAnswer {
	items := []any{}
	ans := extensionsAnswer{}
	for _, t := range []struct {
		id, title, element string
		match              *entitymatch.Match
	}{
		{tabPullRequests, "Pull requests", "scm-pull-requests", tab},
		{tabBranches, "Branches", "scm-branches", tab},
		{tabEntity, "Pull requests", "scm-pull-requests", entity},
	} {
		if !withNot && len(t.match.Not) > 0 {
			ans.withheld = true
			continue
		}
		items = append(items, map[string]any{"id": t.id, "title": t.title, "placement": "tab", "module": "/assets/tab.js",
			"element": t.element, "match": t.match, "kit": true, "presence": true})
	}
	ans.body, _ = json.Marshal(map[string]any{"items": items})
	sum := sha256.Sum256(ans.body)
	ans.etag = `"` + hex.EncodeToString(sum[:8]) + `"`
	return ans
}

func (s *server) handleExtensions(w http.ResponseWriter, r *http.Request) {
	c := s.config()
	if c == nil {
		writeJSON(w, http.StatusOK, map[string]any{"items": []any{}})
		return
	}
	ans := c.tabs[0]
	if entitymatch.Supports(r, "not") {
		ans = c.tabs[1]
	}
	if ans.withheld {
		slog.WarnContext(r.Context(), "scm tabs left out: repositoryTabs.match has not, which the catalog does not apply; upgrade the catalog")
	}
	h := w.Header()
	h.Set("Vary", entitymatch.Header)
	h.Set("ETag", ans.etag)
	if r.Header.Get("If-None-Match") == ans.etag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	h.Set("Content-Type", "application/json")
	w.Write(ans.body)
}

// handlePresence says whether the tabs have something for the user: on a
// Repository, that it is on a host scm is configured for and the user
// holds scm.pullrequest.read on it; on another entity, that one of the
// Repositories it is kept in is so. It never asks the host, so it answers
// fast.
func (s *server) handlePresence(w http.ResponseWriter, r *http.Request) {
	identity := r.Header.Get("X-Kigumi-Identity")
	c := s.config()
	if identity == "" || c == nil {
		writeError(w, http.StatusServiceUnavailable, "unavailable", "asked without a user, or scm is starting")
		return
	}
	ref := strings.ToLower(r.URL.Query().Get("entity"))
	if !refRE.MatchString(ref) {
		writeError(w, http.StatusBadRequest, "bad_entity", "entity is kind:namespace/name")
		return
	}
	raw, err := s.catalog.ReadAs(r.Context(), ref, identity)
	switch {
	case errors.Is(err, catalog.ErrNotFound):
		writeError(w, http.StatusNotFound, "not_found", "no such entity")
		return
	case err != nil:
		writeError(w, http.StatusServiceUnavailable, "catalog_unavailable", "the catalog is unavailable right now")
		return
	}
	e, err := entitymatch.FromJSON(raw)
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "catalog_unavailable", "the catalog answered an entity that can't be read")
		return
	}
	items := map[string]any{}
	if strings.HasPrefix(ref, "repository:") {
		if ok, _ := s.catalog.Selects(r.Context(), *c.tab, e); ok {
			present, err := s.readable(r, c, identity, ref, raw)
			if err != nil {
				writeError(w, http.StatusServiceUnavailable, "permission_unavailable", "permissions can't be checked right now")
				return
			}
			p := map[string]bool{"present": present}
			items[tabPullRequests], items[tabBranches] = p, p
		}
	} else if ok, _ := s.catalog.Selects(r.Context(), *c.entity, e); ok {
		present := false
		for _, repo := range keptIn(e)[:min(len(keptIn(e)), maxSources)] {
			repoRaw, err := s.catalog.ReadAs(r.Context(), repo, identity)
			if err != nil {
				continue // one the user may not read, or that is gone, shows nothing
			}
			yes, err := s.readable(r, c, identity, repo, repoRaw)
			if err != nil {
				writeError(w, http.StatusServiceUnavailable, "permission_unavailable", "permissions can't be checked right now")
				return
			}
			if present = yes; present {
				break
			}
		}
		items[tabEntity] = map[string]bool{"present": present}
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

// readable says whether the Repository ref, raw as the catalog answered
// it, is on a configured host and the user holds scm.pullrequest.read on
// it.
func (s *server) readable(r *http.Request, c *config, identity, ref string, raw []byte) (bool, error) {
	var spec struct {
		Spec struct {
			URL string `json:"url"`
		} `json:"spec"`
	}
	json.Unmarshal(raw, &spec)
	if h, _ := hostOf(c, spec.Spec.URL); h == nil {
		return false, nil
	}
	return s.authz.Allowed(r.Context(), identity, authz.Check{Permission: permissions.ScmPullRequestRead, Resource: &authz.Resource{Type: "catalog-entity", Ref: ref}})
}

// keptIn are the Repositories an entity is kept in, its usesRepository
// relations, full refs.
func keptIn(e entitymatch.Entity) []string {
	var out []string
	for _, rel := range e.Relations {
		if rel.Type == "usesRepository" && strings.HasPrefix(strings.ToLower(rel.Target), "repository:") {
			out = append(out, strings.ToLower(rel.Target))
		}
	}
	return out
}

var refRE = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]*:[a-z0-9][a-z0-9._-]*/[a-z0-9][a-z0-9._-]*$`)

// ---- the plugin's own API and assets ----

// openapiDoc documents the plugin's own API; the manifest points core at it
// (api.openapi).
//
//go:embed openapi.yml
var openapiDoc []byte

// apiRoutes names the API's requests for core's metrics.
var apiRoutes = openapiroute.MustPaths(openapiDoc)

//go:embed web
var webFS embed.FS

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

var prefixRE = regexp.MustCompile(`^(/[A-Za-z0-9._~-]+)+$`)

// mountPrefix reads X-Forwarded-Prefix: plain absolute paths only.
func mountPrefix(r *http.Request) string {
	p := strings.TrimRight(r.Header.Get("X-Forwarded-Prefix"), "/")
	if prefixRE.MatchString(p) {
		return p
	}
	return defaultPrefix
}

// serveUI answers the plugin's own API, under /api<mount>, and its tab's
// module, under <mount>/assets/.
func (s *server) serveUI(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		writeError(w, http.StatusMethodNotAllowed, "method_not_allowed", "use GET")
		return
	}
	api := "/api" + mountPrefix(r)
	switch r.URL.Path {
	case api + "/openapi.yml":
		w.Header().Set("Content-Type", "application/yaml")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Write(openapiDoc)
		return
	case api + "/pullrequests":
		if s.byRef(w, r) {
			s.handlePullRequests(w, r)
		}
		return
	case api + "/branches":
		if s.byRef(w, r) {
			s.handleBranches(w, r)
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

// byRef puts the Repository the ref parameter names in the request's path
// values, as scm.v1's operations name it, or answers 400.
func (s *server) byRef(w http.ResponseWriter, r *http.Request) bool {
	ns, name, ok := strings.Cut(strings.TrimPrefix(strings.ToLower(r.URL.Query().Get("ref")), "repository:"), "/")
	if !ok || !refRE.MatchString("repository:"+ns+"/"+name) {
		writeError(w, http.StatusBadRequest, "bad_request", "ref is repository:namespace/name")
		return false
	}
	r.SetPathValue("namespace", ns)
	r.SetPathValue("name", name)
	return true
}
