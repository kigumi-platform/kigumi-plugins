package main

import (
	"context"
	"errors"
	"log/slog"
	"net/url"
	"path"
	"slices"
	"strings"
	"sync"

	"gopkg.in/yaml.v3"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/editurl"
)

const (
	maxPages     = 2000     // pages a site renders; the rest are left out
	maxSiteBytes = 64 << 20 // Markdown a site reads in all
	fetchWorkers = 8
)

// treeFile is a file of a source's tree.
type treeFile struct {
	Path string `json:"path"`
	Size int64  `json:"size"`
}

// site is a Documentation entity's pages at one revision of its source,
// rendered. Its links are absolute paths below base, the entity's page.
type site struct {
	revision string
	base     string           // "/docs/<namespace>/<name>/"
	root     string           // the folder of the source the site is, "" or "docs/" (mkdocs docs_dir)
	pages    map[string]*page // by file, relative to root
	byURL    map[string]*page // by URL, relative to base
	files    map[string]bool  // every file served, relative to root
	folders  map[string]bool  // every folder with a file in it, "a/b/"
	nav      []*navItem       // the site's navigation
	problems []brokenLink     // links to nothing, by page
	notes    []string         // what was left out, for the problems page
	edit     *editurl.Pattern // where the source's files are edited; nil, nowhere
	siblings []sibling        // where links that leave the source go, longest path first
}

// sibling is an entry of a Documentation's spec.siblings: links that leave
// the source for path, or below it, go to the Documentation doc.
type sibling struct {
	path string // from the source's folder, cleaned: "..", "../payments-api"
	doc  string // namespace/name
}

// siblingsOf reads e's spec.siblings, longest path first, leaving out an
// entry that is not one (the catalog's schema refuses it first). A doc
// without a namespace is in default, as refs are.
func siblingsOf(e *entity) []sibling {
	items, _ := e.Spec["siblings"].([]any)
	var out []sibling
	for _, it := range items {
		m, _ := it.(map[string]any)
		p, _ := m["path"].(string)
		ref, _ := m["doc"].(string)
		p = path.Clean(p)
		if p != ".." && !strings.HasPrefix(p, "../") {
			continue
		}
		if kind, rest, ok := strings.Cut(ref, ":"); ok {
			if !strings.EqualFold(kind, "documentation") {
				continue
			}
			ref = rest
		}
		ns, name, ok := strings.Cut(ref, "/")
		if !ok {
			ns, name = "default", ref
		}
		ns, name = strings.ToLower(ns), strings.ToLower(name)
		if !nameRE.MatchString(ns) || !nameRE.MatchString(name) {
			continue
		}
		out = append(out, sibling{p, ns + "/" + name})
	}
	slices.SortStableFunc(out, func(a, b sibling) int { return len(b.path) - len(a.path) })
	return out
}

// siblingsKey tells sites built with different siblings apart.
func siblingsKey(sibs []sibling) string {
	var b strings.Builder
	for _, s := range sibs {
		b.WriteString(s.path + "\x00" + s.doc + "\x00")
	}
	return b.String()
}

// outside implements outsider: the doc: link of a target that leaves the
// source, by its path relative to the site's root, through the sibling
// whose path it is in.
func (st *site) outside(target string) (string, bool) {
	full := path.Join(strings.TrimSuffix(st.root, "/"), target)
	if full != ".." && !strings.HasPrefix(full, "../") {
		return "", false // in the source, but not the site's: not a sibling's
	}
	for _, sb := range st.siblings {
		rest, ok := strings.CutPrefix(full, sb.path)
		if !ok || rest != "" && !strings.HasPrefix(rest, "/") {
			continue
		}
		return "doc:" + sb.doc + "/" + strings.TrimPrefix(rest, "/"), true
	}
	return "", false
}

// editPattern is the edit link pattern a source sent, or nil when it sent
// none or one that is not a pattern with {path} alone, which is logged.
func editPattern(ctx context.Context, source, raw string) *editurl.Pattern {
	if raw == "" {
		return nil
	}
	p, err := editurl.Parse(raw)
	if err != nil {
		slog.WarnContext(ctx, "docs source sent an unusable editUrl; no Edit link", "source", source, "err", err)
		return nil
	}
	return p
}

// editHref is where page p's file is edited, "" for nowhere.
func (st *site) editHref(p *page) string {
	if st.edit == nil || p == nil {
		return ""
	}
	return st.edit.Expand(st.root+p.file, nil)
}

// page is one Markdown file of a site.
type page struct {
	file      string // relative to the site's root, "a/b.md"
	url       string // relative to base: "", "a/b", "a/"
	title     string
	html      []byte // with xref marks
	toc       []heading
	xrefs     []string
	links     []string // the site's pages and files it links to
	backlinks []*page
	broken    []string
	sections  []section
}

type brokenLink struct {
	Page   *page
	Target string
}

// navItem is an entry of a site's navigation: a page, an outside link, or
// a section of further items.
type navItem struct {
	Title    string
	URL      string // relative to base for a page; absolute for an outside link; "" for a section without a page
	External bool
	Page     *page
	Children []*navItem
}

// isPage reports whether p is a Markdown file.
func isPage(p string) bool {
	ext := strings.ToLower(path.Ext(p))
	return ext == ".md" || ext == ".markdown"
}

// indexNames are a folder's own page, in order of preference: mkdocs takes
// index.md, GitHub README.md.
var indexNames = []string{"index.md", "README.md", "readme.md"}

// pageURLs gives each page its URL: a folder's index page the folder ("a/"),
// any other page its path without the extension ("a/b").
func pageURLs(files []string) map[string]string {
	out := map[string]string{}
	taken := map[string]bool{} // folders whose index is chosen
	for _, name := range indexNames {
		for _, f := range files {
			dir, base := path.Split(f)
			if base == name && !taken[dir] {
				taken[dir] = true
				out[f] = dir
			}
		}
	}
	for _, f := range files {
		if _, ok := out[f]; !ok {
			out[f] = strings.TrimSuffix(f, path.Ext(f))
		}
	}
	return out
}

// escapeURL escapes each segment of a relative URL.
func escapeURL(u string) string {
	segs := strings.Split(u, "/")
	for i, s := range segs {
		segs[i] = url.PathEscape(s)
	}
	return strings.Join(segs, "/")
}

// href is the site's absolute URL of u, a URL relative to base.
func (s *site) href(u string) string { return s.base + escapeURL(u) }

// resolve implements linker: target is a file or folder relative to the
// site's root.
func (s *site) resolve(target string) (string, bool) {
	if p := s.pages[target]; p != nil {
		return s.href(p.url), true
	}
	if s.files[target] {
		return s.href(target), true
	}
	dir := strings.TrimSuffix(target, "/")
	if dir != "" {
		dir += "/"
	}
	if s.folders[dir] {
		return s.href(dir), true
	}
	return "", false
}

// siteLinker is the site's linker while it is built: it also reads the
// size of SVGs pages show, which their img elements then carry.
type siteLinker struct {
	*site
	*diagramSet // implements diagrammer
	ctx         context.Context
	fetch       fetchFunc
	sizes       map[string]int64  // file sizes, relative to root
	svgs        map[string][2]int // read, {0, 0} for none
}

// imageSize implements imageSizer.
func (l *siteLinker) imageSize(target string) (w, h int, ok bool) {
	if !strings.HasSuffix(strings.ToLower(target), ".svg") {
		return 0, 0, false
	}
	if wh, seen := l.svgs[target]; seen {
		return wh[0], wh[1], wh[0] > 0
	}
	if len(l.svgs) >= maxSVGs || l.sizes[target] > maxSVGBytes {
		return 0, 0, false
	}
	l.svgs[target] = [2]int{}
	b, err := l.fetch(l.ctx, l.root+target)
	if err != nil || len(b) > maxSVGBytes {
		return 0, 0, false
	}
	if w, h, ok = svgSize(b); ok {
		l.svgs[target] = [2]int{w, h}
	}
	return w, h, ok
}

// mkdocs is the part of mkdocs.yml the site reads.
type mkdocs struct {
	DocsDir string    `yaml:"docs_dir"`
	Nav     yaml.Node `yaml:"nav"`
}

// fetchFunc reads a file of the source by its path in the source.
type fetchFunc func(ctx context.Context, p string) ([]byte, error)

// buildSite reads and renders the pages of a source's tree.
// dg draws diagrams on the server; nil, none are (a site for search).
func buildSite(ctx context.Context, base, revision string, tree []treeFile, siblings []sibling, dg *diagramSet, fetch fetchFunc) (*site, error) {
	s := &site{revision: revision, base: base, siblings: siblings, pages: map[string]*page{}, byURL: map[string]*page{}, files: map[string]bool{}, folders: map[string]bool{"": true}}
	var conf *mkdocs
	for _, f := range tree {
		if f.Path == "mkdocs.yml" || f.Path == "mkdocs.yaml" {
			b, err := fetch(ctx, f.Path)
			if err != nil {
				return nil, err
			}
			conf = &mkdocs{}
			if err := yaml.Unmarshal(b, conf); err != nil {
				s.notes = append(s.notes, f.Path+" cannot be read: "+err.Error())
				conf = &mkdocs{}
			}
			dir := path.Clean(conf.DocsDir)
			if conf.DocsDir == "" {
				dir = "docs"
			}
			if dir == "." {
				dir = ""
			}
			if dir == ".." || strings.HasPrefix(dir, "../") || strings.HasPrefix(dir, "/") {
				s.notes = append(s.notes, f.Path+": docs_dir must be a folder of the source")
				dir = "docs"
			}
			if dir != "" {
				s.root = dir + "/"
			}
			break
		}
	}

	var pageFiles []string
	var total int64
	for _, f := range tree {
		rel, ok := strings.CutPrefix(f.Path, s.root)
		if !ok || f.Path == "mkdocs.yml" || f.Path == "mkdocs.yaml" {
			continue
		}
		if isPage(rel) {
			if len(pageFiles) >= maxPages || total+f.Size > maxSiteBytes {
				s.notes = append(s.notes, rel+" is left out: a site has at most 2000 pages and 64 MiB of Markdown")
				continue
			}
			total += f.Size
			pageFiles = append(pageFiles, rel)
		}
		s.files[rel] = true
		for d := path.Dir(rel); d != "."; d = path.Dir(d) {
			s.folders[d+"/"] = true
		}
	}
	urls := pageURLs(pageFiles)
	for _, f := range pageFiles {
		p := &page{file: f, url: urls[f]}
		s.pages[f] = p
		s.byURL[p.url] = p
	}

	// Read the pages, a few at a time.
	srcs := make([][]byte, len(pageFiles))
	errs := make([]error, len(pageFiles))
	var wg sync.WaitGroup
	next := make(chan int)
	for range min(fetchWorkers, len(pageFiles)) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range next {
				srcs[i], errs[i] = fetch(ctx, s.root+pageFiles[i])
			}
		}()
	}
	for i := range pageFiles {
		next <- i
	}
	close(next)
	wg.Wait()
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}

	lk := &siteLinker{site: s, diagramSet: dg, ctx: ctx, fetch: fetch, sizes: map[string]int64{}, svgs: map[string][2]int{}}
	for _, f := range tree {
		if rel, ok := strings.CutPrefix(f.Path, s.root); ok {
			lk.sizes[rel] = f.Size
		}
	}
	for i, f := range pageFiles {
		p := s.pages[f]
		r := render(srcs[i], f, lk)
		p.title, p.html, p.toc, p.xrefs, p.links, p.broken, p.sections = r.title, r.html, r.toc, r.xrefs, r.links, r.broken, r.sections
		if p.title == "" {
			p.title = titleOf(f)
		}
		for _, b := range p.broken {
			s.problems = append(s.problems, brokenLink{p, b})
		}
	}
	for _, f := range pageFiles {
		p := s.pages[f]
		seen := map[*page]bool{p: true}
		for _, l := range p.links {
			if t := s.pages[l]; t != nil && !seen[t] {
				seen[t] = true
				t.backlinks = append(t.backlinks, p)
			}
		}
	}
	for _, p := range s.pages {
		slices.SortFunc(p.backlinks, func(a, b *page) int { return strings.Compare(a.title, b.title) })
	}

	if conf != nil && conf.Nav.Kind == yaml.SequenceNode {
		s.nav = s.mkdocsNav(&conf.Nav)
	} else {
		s.nav = s.folderNav("")
	}
	return s, nil
}

// titleOf makes a title of a file or folder name: "getting-started.md" is
// "Getting started".
func titleOf(p string) string {
	name := path.Base(strings.TrimSuffix(p, "/"))
	if slices.Contains(indexNames, name) {
		name = path.Base(path.Dir(p))
		if name == "." || name == "/" {
			return "Home"
		}
	}
	name = strings.TrimSuffix(name, path.Ext(name))
	name = strings.NewReplacer("-", " ", "_", " ").Replace(name)
	if name == "" {
		return p
	}
	return strings.ToUpper(name[:1]) + name[1:]
}

// folderNav is the navigation of folder dir ("" or "a/"): its pages, then
// its folders, each with its own.
func (s *site) folderNav(dir string) []*navItem {
	var pages, folders []*navItem
	seen := map[string]bool{}
	for f, p := range s.pages {
		rest, ok := strings.CutPrefix(f, dir)
		if !ok {
			continue
		}
		if sub, _, nested := strings.Cut(rest, "/"); nested {
			if !seen[sub] {
				seen[sub] = true
				folder := dir + sub + "/"
				item := &navItem{Title: titleOf(folder), Children: s.folderNav(folder)}
				if idx := s.byURL[folder]; idx != nil {
					item.Title, item.URL, item.Page = idx.title, idx.url, idx
				}
				folders = append(folders, item)
			}
			continue
		}
		if p.url == dir {
			continue // the folder's own page
		}
		pages = append(pages, &navItem{Title: p.title, URL: p.url, Page: p})
	}
	byTitle := func(a, b *navItem) int { return strings.Compare(strings.ToLower(a.Title), strings.ToLower(b.Title)) }
	slices.SortFunc(pages, byTitle)
	slices.SortFunc(folders, byTitle)
	if dir == "" {
		if home := s.byURL[""]; home != nil {
			pages = append([]*navItem{{Title: home.title, URL: "", Page: home}}, pages...)
		}
	}
	return append(pages, folders...)
}

// mkdocsNav reads mkdocs.yml's nav: "page.md", {Title: page.md},
// {Title: https://...} and {Section: [...]}.
func (s *site) mkdocsNav(n *yaml.Node) []*navItem {
	var out []*navItem
	for _, c := range n.Content {
		switch c.Kind {
		case yaml.ScalarNode:
			if item := s.navPage("", c.Value); item != nil {
				out = append(out, item)
			}
		case yaml.MappingNode:
			if len(c.Content) != 2 {
				continue
			}
			title, v := c.Content[0].Value, c.Content[1]
			switch v.Kind {
			case yaml.ScalarNode:
				if item := s.navPage(title, v.Value); item != nil {
					out = append(out, item)
				}
			case yaml.SequenceNode:
				out = append(out, &navItem{Title: title, Children: s.mkdocsNav(v)})
			}
		}
	}
	return out
}

func (s *site) navPage(title, target string) *navItem {
	if u, err := url.Parse(target); err == nil && (u.Scheme == "http" || u.Scheme == "https") {
		if title == "" {
			title = target
		}
		return &navItem{Title: title, URL: target, External: true}
	}
	p := s.pages[path.Clean(target)]
	if p == nil {
		return nil
	}
	if title == "" {
		title = p.title
	}
	return &navItem{Title: title, URL: p.url, Page: p}
}

// folderListing is what is right inside dir, for a folder without a page of
// its own: its pages, then its folders, then its other files.
func (s *site) folderListing(dir string) []*navItem {
	var pages, folders, files []*navItem
	seenDir := map[string]bool{}
	for f := range s.files {
		rest, ok := strings.CutPrefix(f, dir)
		if !ok {
			continue
		}
		if sub, _, nested := strings.Cut(rest, "/"); nested {
			if !seenDir[sub] {
				seenDir[sub] = true
				u := dir + sub + "/"
				item := &navItem{Title: titleOf(u), URL: u}
				if idx := s.byURL[u]; idx != nil {
					item.Title, item.Page = idx.title, idx
				}
				folders = append(folders, item)
			}
			continue
		}
		if p := s.pages[f]; p != nil {
			pages = append(pages, &navItem{Title: p.title, URL: p.url, Page: p})
			continue
		}
		files = append(files, &navItem{Title: rest, URL: f})
	}
	byTitle := func(a, b *navItem) int { return strings.Compare(strings.ToLower(a.Title), strings.ToLower(b.Title)) }
	for _, l := range [][]*navItem{pages, folders, files} {
		slices.SortFunc(l, byTitle)
	}
	return slices.Concat(pages, folders, files)
}

// isImage reports whether p is an image, served as itself.
func isImage(p string) bool {
	switch strings.ToLower(path.Ext(p)) {
	case ".png", ".jpg", ".jpeg", ".gif", ".svg", ".webp", ".avif", ".ico":
		return true
	}
	return false
}
