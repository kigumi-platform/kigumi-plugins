package main

import (
	"context"
	"html"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	maxSites        = 1000      // sites kept rendered, however small
	defaultPagesMax = 256 << 20 // what they take in all (config pages.maxSize)
)

// treeFresh is how long a site is shown without asking its source whether
// it changed. A page and its images come in a burst; each asked, they wait
// on one another while the source looks over its files again.
const treeFresh = 2 * time.Second

// siteCache keeps rendered sites by Documentation entity, source and
// mount, until their source's revision changes or room is needed: those not
// opened for longest go first, and are rendered again when opened.
type siteCache struct {
	mu      sync.Mutex
	entries map[string]*siteEntry
	size    int64         // of the entries' sites
	fresh   time.Duration // treeFresh, or less in tests
	metrics *docsMetrics
}

type siteEntry struct {
	mu    sync.Mutex // held while the site is checked or built
	site  *site
	etag  string    // of the tree the site was built from
	asked time.Time // when the source last said the tree was etag
	langs string    // the languages drawn on the server when it was built
	sibs  string    // the entity's siblings when it was built (siblingsKey)
	used  time.Time // these two under siteCache.mu
	size  int64
}

func (c *siteCache) entry(key string) *siteEntry {
	c.mu.Lock()
	defer c.mu.Unlock()
	e := c.entries[key]
	if e == nil {
		if len(c.entries) >= maxSites {
			c.dropOldest(nil)
		}
		e = &siteEntry{}
		c.entries[key] = e
	}
	e.used = time.Now()
	return e
}

// dropOldest drops the site not opened for longest, but keep; c.mu is held.
func (c *siteCache) dropOldest(keep *siteEntry) bool {
	var oldest string
	for k, v := range c.entries {
		if v != keep && (oldest == "" || v.used.Before(c.entries[oldest].used)) {
			oldest = k
		}
	}
	if oldest == "" {
		return false
	}
	c.size -= c.entries[oldest].size
	delete(c.entries, oldest)
	return true
}

// built notes the size of the site at key, just rendered, and makes room
// for it: it stays even when it takes more than limit alone, as someone is
// reading it.
func (c *siteCache) built(key string, e *siteEntry, size, limit int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries[key] == e { // else it was dropped while it was rendered
		c.size += size - e.size
		e.size = size
	}
	c.fit(e, limit)
}

// setMax makes room at once when limit is lower than what the sites take.
func (c *siteCache) setMax(limit int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.fit(nil, limit)
}

// fit drops sites until they take limit at most; c.mu is held.
func (c *siteCache) fit(keep *siteEntry, limit int64) {
	for c.size > limit && c.dropOldest(keep) {
	}
	if c.metrics != nil {
		c.metrics.pages.WithLabelValues("docs").Set(float64(len(c.entries)))
		c.metrics.pages.WithLabelValues("bytes").Set(float64(c.size))
	}
}

// size is about what the rendered site takes in memory, once it is indexed.
func (st *site) size() int64 {
	n := int64(len(st.files)+len(st.folders)) * 64
	for f := range st.files {
		n += int64(len(f))
	}
	for _, p := range st.pages {
		n += 512 + int64(cap(p.html)+len(p.file)+len(p.url)+len(p.title)) + int64(len(p.toc))*64
		for _, l := range [][]string{p.xrefs, p.links, p.broken} {
			for _, s := range l {
				n += 16 + int64(len(s))
			}
		}
	}
	return n
}

// doc is a Documentation entity the user may read, with its site.
type doc struct {
	entity   *entity
	provider string
	site     *site
}

// loadDoc reads the Documentation entity ns/name as the user and its site at
// its source's current revision. The source is called as the plugin: the
// user's right to the pages is their right to the entity.
func (s *server) loadDoc(ctx context.Context, identity, prefix, ns, name string) (*doc, error) {
	e, err := s.getEntity(ctx, identity, "documentation", ns, name)
	if err != nil {
		return nil, err
	}
	source := e.spec("source")
	provider, err := s.sourceFor(ctx, source)
	if err != nil {
		return &doc{entity: e}, err
	}
	base := prefix + "/" + url.PathEscape(ns) + "/" + url.PathEscape(name) + "/"
	cached := base + "\x00" + provider + "\x00" + source
	ent := s.sites.entry(cached)
	ent.mu.Lock()
	defer ent.mu.Unlock()
	var t *tree
	etag, changed := ent.etag, false
	if ent.site == nil || time.Since(ent.asked) >= s.sites.fresh {
		if t, etag, changed, err = s.fetchTree(ctx, provider, source, ent.etag); err != nil {
			return &doc{entity: e, provider: provider}, err
		}
		ent.asked = time.Now()
	}
	dg := &diagramSet{store: s.diagrams, prefix: prefix}
	if p, err := s.providers(ctx, false); err == nil {
		dg.langs = p.diagrams
	}
	sibs := siblingsOf(e)
	if changed || ent.site == nil || ent.langs != langsKey(dg.langs) || ent.sibs != siblingsKey(sibs) {
		if t == nil { // not modified, but nothing is cached: ask again in full
			if t, etag, _, err = s.fetchTree(ctx, provider, source, ""); err != nil {
				return &doc{entity: e, provider: provider}, err
			}
		}
		st, err := buildSite(ctx, base, t.Revision, t.Files, sibs, dg, func(ctx context.Context, p string) ([]byte, error) {
			c, err := s.fetchFile(ctx, provider, source, p)
			if err != nil {
				return nil, err
			}
			return c.Body, nil
		})
		if err != nil {
			return &doc{entity: e, provider: provider}, err
		}
		st.edit = editPattern(ctx, source, t.EditURL)
		ent.site, ent.etag, ent.langs, ent.sibs = st, etag, langsKey(dg.langs), siblingsKey(sibs)
		s.index.put(ns+"/"+name, indexSite(st, source, etag))
		for _, p := range st.pages {
			p.sections = nil // the index has what it keeps of them
		}
		s.sites.built(cached, ent, st.size(), s.settings.Load().pagesMax)
	}
	return &doc{entity: e, provider: provider, site: ent.site}, nil
}

// xrefRE finds the marks render leaves for doc: and entity: links.
var xrefRE = regexp.MustCompile(`<a href="` + xrefScheme + `(\d+)"([^>]*)>((?s:.*?))</a>`)

// linkPage fills in the page's doc: and entity: links for the user: a link
// to what they may read, the text alone otherwise, so a page does not tell
// readers what exists beyond their reach.
func (s *server) linkPage(ctx context.Context, identity, prefix string, p *page) []byte {
	if len(p.xrefs) == 0 {
		return p.html
	}
	hrefs := make([]string, len(p.xrefs))
	for i, x := range p.xrefs {
		hrefs[i] = s.xrefHref(ctx, identity, prefix, x)
	}
	return xrefRE.ReplaceAllFunc(p.html, func(m []byte) []byte {
		sub := xrefRE.FindSubmatch(m)
		i, _ := strconv.Atoi(string(sub[1]))
		if i >= len(hrefs) || hrefs[i] == "" {
			return sub[3]
		}
		return []byte(`<a href="` + html.EscapeString(hrefs[i]) + `"` + string(sub[2]) + `>` + string(sub[3]) + `</a>`)
	})
}

// xrefHref is where a doc: or entity: link goes, or "" when it goes nowhere
// the user may read.
//
//	doc:name, doc:namespace/name, doc:namespace/name/path#anchor
//	entity:kind:name, entity:kind:namespace/name
//
// The namespace defaults to default, as in the catalog's refs.
func (s *server) xrefHref(ctx context.Context, identity, prefix string, x string) string {
	ref, frag, _ := strings.Cut(x, "#")
	scheme, rest, _ := strings.Cut(ref, ":")
	ns := "default"
	switch scheme {
	case "doc":
		segs := strings.SplitN(rest, "/", 3)
		var name, p string
		switch len(segs) {
		case 1:
			name = segs[0]
		case 2:
			ns, name = segs[0], segs[1]
		default:
			ns, name, p = segs[0], segs[1], segs[2]
		}
		if !nameRE.MatchString(ns) || !nameRE.MatchString(name) {
			return ""
		}
		if _, err := s.getEntity(ctx, identity, "documentation", ns, name); err != nil {
			return ""
		}
		if isPage(p) {
			p = pageURLs([]string{p})[p]
		}
		href := prefix + "/" + url.PathEscape(ns) + "/" + url.PathEscape(name) + "/" + escapeURL(p)
		if frag != "" {
			href += "#" + url.PathEscape(frag)
		}
		return href
	case "entity":
		kind, target, ok := strings.Cut(rest, ":")
		if !ok {
			return ""
		}
		name := target
		if n, m, ok := strings.Cut(target, "/"); ok {
			ns, name = n, m
		}
		kind = strings.ToLower(kind)
		if !nameRE.MatchString(kind) || !nameRE.MatchString(ns) || !nameRE.MatchString(name) {
			return ""
		}
		if _, err := s.getEntity(ctx, identity, kind, ns, name); err != nil {
			return ""
		}
		p, err := s.providers(ctx, false)
		if err != nil || p.catalog == "" {
			return ""
		}
		return p.catalog + "/" + kind + "/" + url.PathEscape(ns) + "/" + url.PathEscape(name)
	}
	return ""
}
