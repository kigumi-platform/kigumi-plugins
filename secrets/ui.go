package main

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"html/template"
	"io/fs"
	"log/slog"
	"mime"
	"net/http"
	"path"
	"regexp"
	"slices"
	"strings"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/buildinfo"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/catalog"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/entitymatch"
)

// The pages: a tab on a SecretStore to look through it, a tab on what names
// secrets, and the Secrets page with the stores a person can see into. They
// call the plugin's own API, which answers as secrets.v1 does.

const (
	entityUICapability = "catalog-entity-ui.v1"
	defaultPrefix      = "/secrets"
	tabStore           = "store"
	tabEntity          = "entity"
	maxInstances       = 20 // of a component or resource that name secrets, those shown
)

// instanced are the built-in kinds that have instances, whose secrets their
// tab shows too.
var instanced = []string{"component", "resource"}

// extensions answers the tabs: one on SecretStores, one on every kind that
// can name a secret, as the catalog's kinds say, so a plugin's own kind has
// it too.
func (s *server) extensions(w http.ResponseWriter, r *http.Request) {
	kinds := append([]string{"instance", "repository", "workflow"}, instanced...)
	if x := s.last.Load(); x != nil {
		kinds = append(kinds, x.kindRefs()...)
	}
	slices.Sort(kinds)
	kinds = slices.Compact(kinds)
	items := []map[string]any{}
	for _, t := range []struct {
		id    string
		kinds []string
	}{{tabStore, []string{storeKind}}, {tabEntity, kinds[:min(len(kinds), 50)]}} {
		items = append(items, map[string]any{"id": t.id, "title": "Secrets", "placement": "tab", "module": "/assets/tab.js",
			"element": "secrets-" + t.id, "match": entitymatch.Match{Kinds: t.kinds}, "kit": true, "presence": true})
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

// presence answers whether the person can see any secret of the entity. It
// asks no backend.
func (s *server) presence(w http.ResponseWriter, r *http.Request) {
	id, ok := person(w, r)
	if !ok {
		return
	}
	ref, ok := refParam(w, r, "entity", "component:default/payments")
	if !ok {
		return
	}
	x := s.loadIndex(w, r)
	if x == nil {
		return
	}
	raw, err := s.catalog.ReadAs(r.Context(), ref, id)
	if err != nil {
		catalogFailed(w, r, err)
		return
	}
	tab, stores := tabEntity, []string{}
	if strings.HasPrefix(ref, storeKind+":") {
		tab = tabStore
		if x.stores[ref] != nil {
			stores = append(stores, ref)
		}
	} else {
		for _, of := range append([]string{ref}, x.naming(instancesOf(raw))...) {
			if e := x.entities[of]; e != nil {
				stores = append(stores, e.storesOf()...)
			}
		}
		slices.Sort(stores)
		stores = slices.Compact(stores)
	}
	see, err := s.canSee(r.Context(), id, stores)
	if err != nil {
		permissionFailed(w, r, err)
		return
	}
	present := false
	for _, st := range stores {
		if present || !see[st] || x.stores[st] == nil {
			continue
		}
		// To see into a store they have to be able to read it too.
		_, err := s.catalog.ReadAs(r.Context(), st, id)
		if present = err == nil; !present && !errors.Is(err, catalog.ErrNotFound) {
			catalogFailed(w, r, err)
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": map[string]any{tab: map[string]bool{"present": present}}})
}

// instancesOf are the instances of an entity as the person reads it.
func instancesOf(raw json.RawMessage) []string {
	e, err := entitymatch.FromJSON(raw)
	if err != nil {
		return nil
	}
	var out []string
	for _, rel := range e.Relations {
		if rel.Type == "hasInstance" {
			out = append(out, strings.ToLower(rel.Target))
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// naming are those of refs that name a secret or a folder.
func (x *index) naming(refs []string) []string {
	return slices.DeleteFunc(refs, func(ref string) bool {
		e := x.entities[ref]
		return e == nil || len(e.Refs)+len(e.Folders) == 0
	})
}

// environment is where an instance runs.
type environment struct {
	Ref   string `json:"ref"`
	Title string `json:"title"`
	Tier  string `json:"tier,omitempty"`
}

// group is the secrets of the entity, or of one of its instances.
type group struct {
	Ref         string       `json:"ref"`
	Title       string       `json:"title"`
	Environment *environment `json:"environment,omitempty"`
	entityAnswer
}

// tiers is the order environments are shown in.
var tiers = []string{"production", "staging", "testing", "development", "other"}

// entityGroups answers the secrets of an entity and of each of its
// instances, by environment, with the stores they are in.
func (s *server) entityGroups(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	id, ok := person(w, r)
	if !ok {
		return
	}
	ref, ok := refParam(w, r, "entity", "component:default/payments")
	if !ok {
		return
	}
	x := s.loadIndex(w, r)
	if x == nil {
		return
	}
	raw, err := s.catalog.ReadAs(ctx, ref, id)
	if err != nil {
		catalogFailed(w, r, err)
		return
	}
	named := x.naming(instancesOf(raw))
	refs := append([]string{ref}, named[:min(len(named), maxInstances)]...)
	groups, errs := make([]*group, len(refs)), make([]error, len(refs))
	each(len(refs), func(i int) {
		doc := raw
		if i > 0 {
			var err error
			if doc, err = s.catalog.ReadAs(ctx, refs[i], id); err != nil {
				if !errors.Is(err, catalog.ErrNotFound) {
					errs[i] = err
				}
				return // one that is gone, or that they can't read
			}
		}
		ans, err := s.secretsOf(ctx, x, refs[i], id)
		if err != nil {
			errs[i] = err
			return
		}
		groups[i] = &group{Ref: refs[i], entityAnswer: *ans}
		if d, err := readDocument(doc); err == nil {
			groups[i].Title = d.title()
			if i > 0 {
				groups[i].Environment = s.environmentOf(r, d, id)
			}
		}
	})
	for i, err := range errs {
		if err != nil {
			slog.WarnContext(ctx, "cannot read the secrets of an entity", "entity", refs[i], "err", err)
			entityFailed(w, r, err)
			return
		}
	}
	groups = slices.DeleteFunc(groups, func(g *group) bool {
		return g == nil || len(g.Items)+len(g.Paths) == 0 && !g.Withheld
	})
	for _, g := range groups {
		s.looked(r, x, g.Ref, &g.entityAnswer)
	}
	rank := func(g *group) int {
		switch {
		case g.Ref == ref:
			return -1
		case g.Environment == nil:
			return len(tiers) + 1
		}
		if i := slices.Index(tiers, g.Environment.Tier); i >= 0 {
			return i
		}
		return len(tiers)
	}
	slices.SortStableFunc(groups, func(a, b *group) int {
		return cmp.Or(cmp.Compare(rank(a), rank(b)), strings.Compare(a.Title, b.Title))
	})
	var names []string
	for _, g := range groups {
		for _, it := range g.Items {
			if x.stores[it.Store] != nil {
				names = append(names, it.Store)
			}
		}
	}
	slices.Sort(names)
	names = slices.Compact(names)
	found := make([]storeHealth, len(names))
	each(len(names), func(i int) { found[i] = s.backends.storeOf(ctx, x.stores[names[i]]) })
	ans := map[string]any{"groups": groups, "stores": found}
	if len(named) > maxInstances {
		ans["more"] = true
	}
	writeJSON(w, http.StatusOK, ans)
}

func (d *document) title() string { return cmp.Or(d.Metadata.Title, d.Metadata.Name) }

// environmentOf reads the Environment of an instance, nil for one the person
// can't read.
func (s *server) environmentOf(r *http.Request, d *document, id string) *environment {
	var sp struct {
		Environment string `json:"environment"`
	}
	json.Unmarshal(d.Spec, &sp)
	if sp.Environment == "" {
		return nil
	}
	raw, err := s.catalog.ReadAs(r.Context(), sp.Environment, id)
	if err != nil {
		return nil
	}
	env, err := readDocument(raw)
	if err != nil {
		return nil
	}
	var tier struct {
		Tier string `json:"tier"`
	}
	json.Unmarshal(env.Spec, &tier)
	return &environment{env.ref(), env.title(), tier.Tier}
}

// ---- the page, its files and its API ----

//go:embed web
var webFS embed.FS

// openapiDoc documents the plugin's own API; the manifest points core at it
// (api.openapi).
//
//go:embed openapi.yml
var openapiDoc []byte

const pageCSP = "default-src 'none'; script-src 'self' 'inline-speculation-rules'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; " +
	"font-src 'self' data:; connect-src 'self'; form-action 'self'; frame-ancestors 'none'; base-uri 'none'"

var page = template.Must(template.ParseFS(webFS, "web/index.html"))

type asset struct {
	body  []byte
	ctype string
	etag  string
}

var assets = loadAssets()

func loadAssets() map[string]asset {
	out := map[string]asset{}
	_ = fs.WalkDir(webFS, "web", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || p == "web/index.html" {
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

// serveUI answers the Secrets page, the files of the pages, and their API
// under /api<mount>.
func (s *server) serveUI(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		writeError(w, http.StatusMethodNotAllowed, "method_not_allowed", "use GET")
		return
	}
	prefix := mountPrefix(r)
	h := w.Header()
	h.Set("X-Content-Type-Options", "nosniff")
	switch r.URL.Path {
	case "/api" + prefix + "/openapi.yml":
		h.Set("Content-Type", "application/yaml")
		w.Write(openapiDoc)
		return
	case "/api" + prefix + "/stores":
		s.listStores(w, r)
		return
	case "/api" + prefix + "/secrets":
		s.listSecrets(w, r)
		return
	case "/api" + prefix + "/secret":
		s.oneSecret(w, r)
		return
	case "/api" + prefix + "/entity":
		s.entityGroups(w, r)
		return
	case prefix:
		http.Redirect(w, r, prefix+"/", http.StatusMovedPermanently)
		return
	case prefix + "/":
		var buf bytes.Buffer
		if err := page.Execute(&buf, map[string]string{"Prefix": prefix, "Version": buildinfo.Version(), "Name": s.name}); err != nil {
			slog.ErrorContext(r.Context(), "render", "err", err)
			writeError(w, http.StatusInternalServerError, "internal", "render error")
			return
		}
		h.Set("Content-Type", "text/html; charset=utf-8")
		h.Set("Content-Security-Policy", pageCSP)
		h.Set("Referrer-Policy", "same-origin")
		h.Set("Cache-Control", "no-cache")
		w.Write(buf.Bytes())
		return
	}
	rest, ok := strings.CutPrefix(r.URL.Path, prefix+"/assets/")
	a, found := assets[rest]
	if !ok || !found {
		writeError(w, http.StatusNotFound, "not_found", "no such endpoint")
		return
	}
	h.Set("Content-Type", a.ctype)
	h.Set("Cache-Control", "no-cache")
	h.Set("ETag", a.etag)
	if r.Header.Get("If-None-Match") == a.etag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.Write(a.body)
}
