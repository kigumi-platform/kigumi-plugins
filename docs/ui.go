package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"errors"
	"html/template"
	"io/fs"
	"log/slog"
	"mime"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/buildinfo"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/core"
)

//go:embed web templates
var webFS embed.FS

// openapiDoc documents the plugin's own API; the manifest points core at it
// (api.openapi).
//
//go:embed openapi.yml
var openapiDoc []byte

// pageCSP allows only this origin, and images from it only, so a page cannot
// make readers' browsers call anywhere else. shell.js adds inline
// speculation rules for prefetching.
const pageCSP = "default-src 'none'; script-src 'self' 'inline-speculation-rules'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; " +
	"font-src 'self' data:; connect-src 'self'; form-action 'self'; frame-ancestors 'none'; base-uri 'none'"

// fileCSP is for a source's own files, such as images: an SVG cannot run
// scripts or load anything.
const fileCSP = "default-src 'none'; style-src 'unsafe-inline'; sandbox"

var pages = template.Must(template.New("").Funcs(template.FuncMap{
	"lower": strings.ToLower,
}).ParseFS(webFS, "templates/*.html"))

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

var prefixRE = regexp.MustCompile(`^(/[A-Za-z0-9._~-]+)+$`)

// mountPrefix reads X-Forwarded-Prefix. Only plain absolute paths are accepted
// (never "//host" or a scheme), so links built from it cannot leave the site.
func mountPrefix(r *http.Request) string {
	p := strings.TrimRight(r.Header.Get("X-Forwarded-Prefix"), "/")
	if prefixRE.MatchString(p) {
		return p
	}
	return defaultPrefix
}

// link is a titled URL.
type link struct {
	Title string
	Href  string
}

// view is what every page's template gets.
type view struct {
	Prefix  string
	Version string
	Title   string
	Crumbs  []link
	Message string // for the message page
	Hub     *hubView
	Page    *pageView
}

func (s *server) render(w http.ResponseWriter, code int, name string, v *view) {
	v.Version = buildinfo.Version()
	var buf bytes.Buffer
	if err := pages.ExecuteTemplate(&buf, name, v); err != nil {
		slog.Error("render", "page", name, "err", err)
		http.Error(w, "render error", http.StatusInternalServerError)
		return
	}
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Content-Security-Policy", pageCSP)
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "same-origin")
	h.Set("Cache-Control", "no-cache")
	w.WriteHeader(code)
	w.Write(buf.Bytes())
}

func (s *server) message(w http.ResponseWriter, code int, v *view, title, msg string) {
	v.Title, v.Message = title, msg
	s.render(w, code, "message.html", v)
}

func (s *server) serveUI(w http.ResponseWriter, r *http.Request) {
	prefix := mountPrefix(r)
	if r.URL.Path == "/api"+prefix+"/openapi.yml" && (r.Method == http.MethodGet || r.Method == http.MethodHead) {
		w.Header().Set("Content-Type", "application/yaml")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Write(openapiDoc)
		return
	}
	if rest, ok := strings.CutPrefix(r.URL.Path, "/api"+prefix+"/"); ok {
		s.serveAPI(w, r, rest)
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	rest, ok := strings.CutPrefix(r.URL.Path, prefix)
	switch {
	case !ok:
		http.NotFound(w, r)
	case rest == "":
		http.Redirect(w, r, prefix+"/", http.StatusMovedPermanently)
	case strings.HasPrefix(rest, "/-/diagrams/"):
		s.serveDiagram(w, r, strings.TrimPrefix(rest, "/-/diagrams/"))
	case strings.HasPrefix(rest, "/-/assets/"):
		a, ok := assets[strings.TrimPrefix(rest, "/-/assets/")]
		if !ok {
			http.NotFound(w, r)
			return
		}
		h := w.Header()
		h.Set("Content-Type", a.ctype)
		h.Set("X-Content-Type-Options", "nosniff")
		if strings.HasPrefix(rest, "/-/assets/vendor/") {
			h.Set("Cache-Control", "public, max-age=31536000, immutable") // versioned paths
		} else {
			h.Set("Cache-Control", "no-cache")
		}
		h.Set("ETag", a.etag)
		if r.Header.Get("If-None-Match") == a.etag {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Write(a.body)
	default:
		identity := r.Header.Get("X-Kigumi-Identity") // UI requests always come through core with a user
		v := &view{Prefix: prefix}
		if rest == "/" {
			s.hubPage(w, r, v, identity)
			return
		}
		segs := strings.SplitN(rest[1:], "/", 3)
		if len(segs) < 2 || !nameRE.MatchString(segs[0]) || !nameRE.MatchString(segs[1]) {
			s.message(w, http.StatusNotFound, v, "Not found", "Page not found.")
			return
		}
		if len(segs) == 2 {
			http.Redirect(w, r, prefix+"/"+segs[0]+"/"+segs[1]+"/", http.StatusMovedPermanently)
			return
		}
		s.docPage(w, r, v, identity, segs[0], segs[1], segs[2])
	}
}

// docFailed shows why a doc cannot be shown.
func (s *server) docFailed(w http.ResponseWriter, v *view, d *doc, err error) {
	if errors.Is(err, errNotFound) {
		s.message(w, http.StatusNotFound, v, "Not found", "This documentation doesn't exist, or you don't have access to it.")
		return
	}
	if d != nil && d.entity != nil {
		v.Crumbs = append(v.Crumbs, link{d.entity.title(), ""})
	}
	var se *sourceError
	if errors.As(err, &se) {
		slog.Warn("docs source", "code", se.errCode, "err", se.msg)
		if se.errCode == errSourceDown {
			s.message(w, http.StatusServiceUnavailable, v, "Couldn't load this documentation", se.msg+". Try again in a moment.")
			return
		}
		s.message(w, http.StatusServiceUnavailable, v, "Couldn't load this documentation", "Its source returned an error: "+se.msg)
		return
	}
	slog.Error("docs", "err", err)
	s.message(w, http.StatusServiceUnavailable, v, "Couldn't load this documentation", "Its pages are unavailable right now. Try again in a moment.")
}

// docPage serves the page, folder or file at rest, relative to the doc.
func (s *server) docPage(w http.ResponseWriter, r *http.Request, v *view, identity, ns, name, rest string) {
	v.Crumbs = []link{{"Docs", v.Prefix + "/"}}
	d, err := s.loadDoc(r.Context(), identity, v.Prefix, ns, name)
	if err != nil {
		s.docFailed(w, v, d, err)
		return
	}
	st := d.site
	v.Crumbs = append(v.Crumbs, link{d.entity.title(), st.base})
	if rest == "-/problems" {
		s.problemsPage(w, v, d)
		return
	}
	if rest == "-/search" {
		s.docSearchPage(w, r, v, identity, d)
		return
	}
	p := st.byURL[rest]
	switch {
	case p != nil:
	case st.files[rest] && !isPage(rest):
		s.showFile(w, r, v, identity, d, rest)
		return
	case st.pages[rest] != nil: // a link to the .md file itself
		http.Redirect(w, r, st.href(st.pages[rest].url), http.StatusMovedPermanently)
		return
	case st.byURL[rest+"/"] != nil || st.folders[rest+"/"]:
		http.Redirect(w, r, st.href(rest+"/"), http.StatusMovedPermanently)
		return
	case st.folders[rest]:
		// A folder without a page of its own: what is in it.
		s.showPage(w, r, v, identity, d, nil, rest)
		return
	default:
		s.message(w, http.StatusNotFound, v, "Not found", "Page not found in this documentation.")
		return
	}
	s.showPage(w, r, v, identity, d, p, p.url)
}

// EditHost is where EditHref goes, for its tooltip.
func (pv *pageView) EditHost() string {
	if u, err := url.Parse(pv.EditHref); err == nil {
		return u.Host
	}
	return ""
}

// pageView is a page of a doc.
type pageView struct {
	Doc          docHead
	Title        string
	HTML         template.HTML
	TOC          []heading
	Nav          []*navView
	Folder       []*navView    // a folder without a page: what is in it
	Code         template.HTML // a text file, shown as code
	RawHref      string
	EditHref     string // where the page's file is edited, in a new tab; "" for nowhere
	Backlinks    []link
	Broken       []string
	Problems     int
	ProblemsHref string
	SearchHref   string
	Search       *searchView // the doc's search page
}

// searchView is what a search found.
type searchView struct {
	Q        string
	Results  []searchResult
	Indexing bool // the index has not looked at every doc yet
	ShowDoc  bool // results are of several docs
	TooLong  bool
}

func (s *server) searchView(ctx context.Context, prefix, q string, docs []*entity, showDoc bool) *searchView {
	sv := &searchView{Q: q, ShowDoc: showDoc, Indexing: !s.index.isReady()}
	if utf8.RuneCountInString(q) > maxQueryRunes {
		sv.TooLong = true
		return sv
	}
	sv.Results = s.find(ctx, prefix, q, docs, maxResults)
	return sv
}

// docHead is the doc a page belongs to.
type docHead struct {
	Title     string
	Href      string
	Entity    string // the Documentation entity's catalog page; "" without a catalog page
	Type      string
	Owner     link
	Documents []link
	Related   []link // other docs about the same entities
}

type navView struct {
	Title    string     `json:"title"`
	Href     string     `json:"href,omitempty"` // "" for a section without a page
	External bool       `json:"external,omitempty"`
	Current  bool       `json:"current,omitempty"`
	Open     bool       `json:"open,omitempty"` // the current page is in it
	Children []*navView `json:"children,omitempty"`
}

func (s *server) showPage(w http.ResponseWriter, r *http.Request, v *view, identity string, d *doc, p *page, at string) {
	st := d.site
	pv := &pageView{Doc: s.head(r, identity, d), Problems: s.problemCount(d), ProblemsHref: st.base + "-/problems", SearchHref: st.base + "-/search"}
	pv.Nav = navViews(st, st.nav, at)
	if p != nil {
		pv.Title, pv.TOC = p.title, p.toc
		pv.HTML = template.HTML(s.linkPage(r.Context(), identity, v.Prefix, p))
		for _, b := range p.backlinks {
			pv.Backlinks = append(pv.Backlinks, link{b.title, st.href(b.url)})
		}
		pv.Broken = p.broken
		pv.EditHref = st.editHref(p)
	} else {
		pv.Title = titleOf(at)
		pv.Folder = navViews(st, st.folderListing(at), at)
	}
	s.showIn(w, v, d, pv, at)
}

// showIn shows pv, the page, folder or file at at, with the folders between
// the doc and it in the breadcrumbs.
func (s *server) showIn(w http.ResponseWriter, v *view, d *doc, pv *pageView, at string) {
	st := d.site
	dir := strings.TrimSuffix(at, "/")
	if !strings.HasSuffix(at, "/") {
		dir = path.Dir(at)
	}
	var crumbs []link
	for dir != "" && dir != "." {
		u := dir + "/"
		title := titleOf(u)
		if idx := st.byURL[u]; idx != nil {
			title = idx.title
		}
		if u != at {
			crumbs = append([]link{{title, st.href(u)}}, crumbs...)
		}
		dir = path.Dir(dir)
	}
	v.Crumbs = append(v.Crumbs, crumbs...)
	if at != "" {
		v.Crumbs = append(v.Crumbs, link{pv.Title, ""})
	} else {
		v.Crumbs[len(v.Crumbs)-1].Href = ""
	}
	v.Title, v.Page = pv.Title+" · "+d.entity.title(), pv
	s.render(w, http.StatusOK, "page.html", v)
}

// maxCodeBytes is the largest text file shown as code; larger ones are served
// as they are.
const maxCodeBytes = 1 << 20

// showFile shows a text file the doc links to, such as a config example, as
// code on a page of the doc; an image, a binary or a large file, and any
// file asked for with ?raw, as itself.
func (s *server) showFile(w http.ResponseWriter, r *http.Request, v *view, identity string, d *doc, rel string) {
	c, err := s.fetchFile(r.Context(), d.provider, d.entity.spec("source"), d.site.root+rel)
	if err != nil {
		slog.WarnContext(r.Context(), "cannot read a doc file", "path", rel, "err", err)
		http.Error(w, "the file cannot be read", http.StatusServiceUnavailable)
		return
	}
	if isImage(rel) || r.URL.Query().Has("raw") || len(c.Body) > maxCodeBytes || !utf8.Valid(c.Body) || bytes.IndexByte(c.Body, 0) >= 0 {
		serveFile(w, rel, c)
		return
	}
	st := d.site
	pv := &pageView{Doc: s.head(r, identity, d), Title: path.Base(rel), Code: template.HTML(highlight(lexerForFile(rel), string(c.Body))), RawHref: st.href(rel) + "?raw",
		Problems: s.problemCount(d), ProblemsHref: st.base + "-/problems", SearchHref: st.base + "-/search"}
	pv.Nav = navViews(st, st.nav, rel)
	if st.edit != nil {
		pv.EditHref = st.edit.Expand(st.root+rel, nil)
	}
	s.showIn(w, v, d, pv, rel)
}

// navViews marks the current page and opens the sections it is in.
func navViews(st *site, items []*navItem, at string) []*navView {
	var out []*navView
	for _, it := range items {
		nv := &navView{Title: it.Title, External: it.External, Children: navViews(st, it.Children, at)}
		switch {
		case it.External:
			nv.Href = it.URL
		case it.Page != nil || it.URL != "":
			nv.Href = st.href(it.URL)
			nv.Current = it.URL == at
		}
		nv.Open = nv.Current || slices.ContainsFunc(nv.Children, func(c *navView) bool { return c.Current || c.Open })
		out = append(out, nv)
	}
	return out
}

// head is a doc's title, type, owner and what it documents, linked to the
// catalog where the user may read them.
func (s *server) head(r *http.Request, identity string, d *doc) docHead {
	e := d.entity
	h := docHead{Title: e.title(), Href: d.site.base, Type: e.spec("type")}
	catalog := ""
	if p, err := s.providers(r.Context(), false); err == nil {
		catalog = p.catalog
	}
	refLink := func(ref string) link {
		l := link{Title: refName(ref)}
		if catalog != "" {
			kind, rest, _ := strings.Cut(ref, ":")
			l.Href = catalog + "/" + kind + "/" + rest
		}
		return l
	}
	h.Entity = refLink(e.ref()).Href
	if owners := e.related("ownedBy"); len(owners) > 0 {
		h.Owner = refLink(owners[0])
	}
	documents := e.related("documents")
	for _, ref := range documents {
		h.Documents = append(h.Documents, refLink(ref))
	}
	h.Related = s.relatedDocs(r, identity, e, documents)
	return h
}

// maxRelated is how many related docs a page lists.
const maxRelated = 10

// relatedDocs lists the other docs the user may read that document any of
// the same entities, by title.
func (s *server) relatedDocs(r *http.Request, identity string, e *entity, documents []string) []link {
	if len(documents) == 0 {
		return nil
	}
	docs, err := s.listDocs(r.Context(), identity)
	if err != nil {
		slog.WarnContext(r.Context(), "related docs", "err", err)
		return nil
	}
	prefix := mountPrefix(r)
	var out []link
	for _, o := range docs {
		if o.ref() == e.ref() || !slices.ContainsFunc(o.related("documents"), func(t string) bool { return slices.Contains(documents, t) }) {
			continue
		}
		out = append(out, link{o.title(), prefix + "/" + url.PathEscape(o.Metadata.Namespace) + "/" + url.PathEscape(o.Metadata.Name) + "/"})
	}
	slices.SortFunc(out, func(a, b link) int { return strings.Compare(strings.ToLower(a.Title), strings.ToLower(b.Title)) })
	return out[:min(len(out), maxRelated)]
}

// refName is the name part of kind:namespace/name.
func refName(ref string) string {
	if i := strings.LastIndex(ref, "/"); i >= 0 {
		return ref[i+1:]
	}
	return ref
}

// serveFile passes on a file of the doc's source, such as an image. Markup
// other than SVG is served as text, and a binary that is not an image as a
// download.
func serveFile(w http.ResponseWriter, rel string, c *core.Answer) {
	ctype := c.Header.Get("Content-Type")
	mt, _, _ := mime.ParseMediaType(ctype)
	switch {
	case isImage(rel) && strings.HasPrefix(mt, "image/"):
	case utf8.Valid(c.Body) && bytes.IndexByte(c.Body, 0) < 0:
		ctype = "text/plain; charset=utf-8"
	default:
		ctype = "application/octet-stream"
		w.Header().Set("Content-Disposition", "attachment")
	}
	h := w.Header()
	h.Set("Content-Type", ctype)
	h.Set("Content-Security-Policy", fileCSP)
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Cache-Control", "private, no-cache")
	if et := c.Header.Get("ETag"); et != "" {
		h.Set("ETag", et)
	}
	w.Write(c.Body)
}

// problemCount is how many links of d lead nowhere: in its site, and to
// other docs (crossBroken).
func (s *server) problemCount(d *doc) int {
	return len(d.site.problems) + len(s.index.crossBroken(d.entity.Metadata.Namespace+"/"+d.entity.Metadata.Name))
}

func (s *server) problemsPage(w http.ResponseWriter, v *view, d *doc) {
	st := d.site
	pv := &pageView{Title: "Problems", Nav: navViews(st, st.nav, "-/problems"), SearchHref: st.base + "-/search"}
	pv.Doc.Title, pv.Doc.Href = d.entity.title(), st.base
	v.Crumbs = append(v.Crumbs, link{"Problems", ""})
	v.Title, v.Page = "Problems · "+d.entity.title(), pv
	type row struct {
		Page   link
		Target string
	}
	var rows []row
	for _, b := range st.problems {
		rows = append(rows, row{link{b.Page.title, st.href(b.Page.url)}, b.Target})
	}
	// Links to other docs are judged against the index, once both are in it.
	for _, l := range s.index.crossBroken(d.entity.Metadata.Namespace + "/" + d.entity.Metadata.Name) {
		rows = append(rows, row{link{l.pageTitle, st.href(l.pageURL)}, l.xref})
	}
	slices.SortStableFunc(rows, func(a, b row) int { return strings.Compare(a.Page.Title, b.Page.Title) })
	var buf bytes.Buffer
	if err := pages.ExecuteTemplate(&buf, "problems-body", map[string]any{"Rows": rows, "Notes": st.notes}); err != nil {
		slog.Error("render", "err", err)
	}
	pv.HTML = template.HTML(buf.String())
	s.render(w, http.StatusOK, "page.html", v)
}

// hubView is the Docs page: featured docs, then all of them.
type hubView struct {
	Featured []card
	All      []card
	Search   *searchView // pages that match Q
	Filtered bool
	Q        string
	Type     string
	Owner    string
	Entity   string
	Types    []string
	Owners   []option
	Entities []option
}

type card struct {
	Title       string
	Description string
	Href        string
	Type        string
	Owner       string
}

type option struct {
	Value string
	Label string
}

func (s *server) hubPage(w http.ResponseWriter, r *http.Request, v *view, identity string) {
	v.Title = "Docs"
	items, err := s.listDocs(r.Context(), identity)
	if err != nil {
		slog.ErrorContext(r.Context(), "docs list", "err", err)
		s.message(w, http.StatusServiceUnavailable, v, "Docs", "The catalog is unavailable right now. Try again in a moment.")
		return
	}
	q := r.URL.Query()
	hv := &hubView{Q: strings.TrimSpace(q.Get("q")), Type: q.Get("type"), Owner: q.Get("owner"), Entity: q.Get("entity")}
	hv.Filtered = hv.Q != "" || hv.Type != "" || hv.Owner != "" || hv.Entity != ""
	var featured []string
	if st := s.settings.Load(); st != nil {
		featured = st.featured
	}
	types, owners, entities := map[string]bool{}, map[string]bool{}, map[string]bool{}
	needle := strings.ToLower(hv.Q)
	var scope []*entity // the docs the filters other than Q leave
	for _, e := range items {
		t := e.spec("type")
		owner := ""
		if o := e.related("ownedBy"); len(o) > 0 {
			owner = o[0]
		}
		docs := e.related("documents")
		if t != "" {
			types[t] = true
		}
		if owner != "" {
			owners[owner] = true
		}
		for _, d := range docs {
			entities[d] = true
		}
		switch {
		case hv.Type != "" && t != hv.Type,
			hv.Owner != "" && owner != hv.Owner,
			hv.Entity != "" && !slices.Contains(docs, hv.Entity):
			continue
		}
		scope = append(scope, e)
		if needle != "" && !strings.Contains(strings.ToLower(e.title()+"\n"+e.Metadata.Name+"\n"+e.Metadata.Description), needle) {
			continue
		}
		c := card{Title: e.title(), Description: e.Metadata.Description, Type: t, Owner: refName(owner),
			Href: v.Prefix + "/" + url.PathEscape(e.Metadata.Namespace) + "/" + url.PathEscape(e.Metadata.Name) + "/"}
		if !hv.Filtered && slices.Contains(featured, e.Metadata.Namespace) {
			hv.Featured = append(hv.Featured, c)
		}
		hv.All = append(hv.All, c)
	}
	byTitle := func(a, b card) int { return strings.Compare(strings.ToLower(a.Title), strings.ToLower(b.Title)) }
	slices.SortFunc(hv.Featured, byTitle)
	slices.SortFunc(hv.All, byTitle)
	for t := range types {
		hv.Types = append(hv.Types, t)
	}
	slices.Sort(hv.Types)
	hv.Owners = options(owners)
	hv.Entities = options(entities)
	if hv.Q != "" {
		hv.Search = s.searchView(r.Context(), v.Prefix, hv.Q, scope, true)
	}
	v.Hub = hv
	s.render(w, http.StatusOK, "hub.html", v)
}

// options lists entity refs by name, the kind after it when not a component.
func options(refs map[string]bool) []option {
	var out []option
	for ref := range refs {
		label := refName(ref)
		if kind, _, _ := strings.Cut(ref, ":"); kind != "component" && kind != "group" {
			label += " (" + kind + ")"
		}
		out = append(out, option{ref, label})
	}
	slices.SortFunc(out, func(a, b option) int { return strings.Compare(a.Label, b.Label) })
	return out
}

// docSearchPage shows what a search of one doc found.
func (s *server) docSearchPage(w http.ResponseWriter, r *http.Request, v *view, identity string, d *doc) {
	st := d.site
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	pv := &pageView{Doc: s.head(r, identity, d), Title: "Search", Nav: navViews(st, st.nav, "-/search"),
		Problems: s.problemCount(d), ProblemsHref: st.base + "-/problems", SearchHref: st.base + "-/search"}
	pv.Search = &searchView{}
	if q != "" {
		pv.Search = s.searchView(r.Context(), v.Prefix, q, []*entity{d.entity}, false)
	}
	v.Crumbs = append(v.Crumbs, link{"Search", ""})
	v.Title, v.Page = "Search · "+d.entity.title(), pv
	s.render(w, http.StatusOK, "page.html", v)
}
