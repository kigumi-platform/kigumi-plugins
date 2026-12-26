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

// The plugin's Tags tabs (catalog-entity-ui.v1): an oci Repository's tags,
// read from its registry as registry.v1's listTags answers them, and the
// tags of the images an entity is built into (its oci Repositories),
// through the plugin's own API, which the tabs call as the signed-in user.

const (
	entityUICapability = "catalog-entity-ui.v1"
	defaultPrefix      = "/registry"
	tabTags            = "tags"
	// tabEntity is the Images tab of an entity with oci Repositories,
	// such as a component and the images it ships as.
	tabEntity = "entity-images"
	// maxSources is the most repositories of an entity looked at.
	maxSources = 5
)

// defaultTab is the entities with the Tags tab unless config says: oci
// Repositories.
func defaultTab() *entitymatch.Match {
	return &entitymatch.Match{Kinds: []string{"repository"}, Types: []string{"oci"}}
}

// defaultEntityTab is the entities with the Images tab unless config says.
func defaultEntityTab() *entitymatch.Match {
	return &entitymatch.Match{Kinds: []string{"component", "api", "resource", "system"}}
}

// tabConfig is a tab's config: the entities that get it.
type tabConfig struct {
	Match *entitymatch.Match `json:"match"`
}

// extensionsAnswer is an answer to the catalog's extensions call.
type extensionsAnswer struct {
	body     []byte
	etag     string
	withheld bool // a tab is left out: its match has not, which the catalog does not apply
}

// extensionsFor is the catalog-entity-ui.v1 answer: the Tags tab on the
// entities tab selects and the Images tab on those entity selects, drawn
// with the page's kit, and hidden where the viewer can't read them
// (presence). withNot says the catalog applies not.
func extensionsFor(tab, entity *entitymatch.Match, withNot bool) extensionsAnswer {
	items := []any{}
	ans := extensionsAnswer{}
	for _, t := range []struct {
		id, title, element string
		match              *entitymatch.Match
	}{
		{tabTags, "Tags", "registry-tags", tab},
		{tabEntity, "Images", "registry-tags", entity},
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
		slog.WarnContext(r.Context(), "registry tabs left out: their match has not, which the catalog does not apply; upgrade the catalog")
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
// Repository, that its registry is one whose tags are read and the user
// holds registry.tag.read on it; on another entity, that one of its oci
// Repositories is so. It never asks the registry, so it answers fast.
func (s *server) handlePresence(w http.ResponseWriter, r *http.Request) {
	identity := r.Header.Get("X-Kigumi-Identity")
	c := s.config()
	if identity == "" || c == nil {
		writeError(w, http.StatusServiceUnavailable, "unavailable", "asked without a user, or registry is starting")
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
			items[tabTags] = map[string]bool{"present": present}
		}
	} else if ok, _ := s.catalog.Selects(r.Context(), *c.entity, e); ok {
		present := false
		repos := keptIn(e)
		for _, repo := range repos[:min(len(repos), maxSources)] {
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
// it, is on a registry whose tags are read and the user holds
// registry.tag.read on it.
func (s *server) readable(r *http.Request, c *config, identity, ref string, raw []byte) (bool, error) {
	if reg, _ := ociOf(c, specURL(raw)); reg == nil || !tagsReadable(reg) {
		return false, nil
	}
	return s.authz.Allowed(r.Context(), identity, authz.Check{Permission: permissions.RegistryTagRead, Resource: &authz.Resource{Type: "catalog-entity", Ref: ref}})
}

// keptIn are the Repositories an entity is kept in, its usesRepository
// relations, full refs; which are oci is for readable to say.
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
	case api + "/tags":
		if s.byRef(w, r) {
			s.handleTags(w, r)
		}
		return
	case api + "/images":
		s.handleImages(w, r)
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
// values, as registry.v1's operations name it, or answers 400.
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

// handleImages answers an entity's oci Repositories whose tags the user
// can read, up to maxSources, for its Images tab to show each one's tags.
func (s *server) handleImages(w http.ResponseWriter, r *http.Request) {
	identity := r.Header.Get("X-Kigumi-Identity")
	c := s.config()
	switch {
	case identity == "":
		writeError(w, http.StatusUnauthorized, "unauthenticated", "X-Kigumi-Identity is required")
		return
	case c == nil:
		writeError(w, http.StatusServiceUnavailable, "not_configured", "registry is starting; try again")
		return
	}
	ref := strings.ToLower(r.URL.Query().Get("entity"))
	if !refRE.MatchString(ref) {
		writeError(w, http.StatusBadRequest, "bad_request", "entity is kind:namespace/name")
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
	items := []map[string]string{}
	repos := keptIn(e)
	for _, repo := range repos[:min(len(repos), maxSources)] {
		repoRaw, err := s.catalog.ReadAs(r.Context(), repo, identity)
		if err != nil {
			continue
		}
		ok, err := s.readable(r, c, identity, repo, repoRaw)
		if err != nil {
			writeError(w, http.StatusServiceUnavailable, "permission_unavailable", "permissions can't be checked right now")
			return
		}
		if !ok {
			continue
		}
		reg, p := ociOf(c, specURL(repoRaw))
		var meta struct {
			Metadata struct {
				Title string `json:"title"`
			} `json:"metadata"`
		}
		json.Unmarshal(repoRaw, &meta)
		items = append(items, map[string]string{"ref": repo, "title": meta.Metadata.Title, "image": reg.Host + "/" + p})
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}
