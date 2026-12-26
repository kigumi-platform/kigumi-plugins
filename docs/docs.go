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

const maxSites = 32 // sites kept rendered

// treeFresh is how long a site is shown without asking its source whether
// it changed. A page and its images come in a burst; each asked, they wait
// on one another while the source looks over its files again.
const treeFresh = 2 * time.Second

// siteCache keeps rendered sites by Documentation entity, source and
// mount, until their source's revision changes.
type siteCache struct {
	mu      sync.Mutex
	entries map[string]*siteEntry
	fresh   time.Duration // treeFresh, or less in tests
}

type siteEntry struct {
	mu    sync.Mutex // held while the site is checked or built
	site  *site
	etag  string    // of the tree the site was built from
	asked time.Time // when the source last said the tree was etag
	langs string    // the languages drawn on the server when it was built
	sibs  string    // the entity's siblings when it was built (siblingsKey)
	used  time.Time
}

func (c *siteCache) entry(key string) *siteEntry {
	c.mu.Lock()
	defer c.mu.Unlock()
	e := c.entries[key]
	if e == nil {
		if len(c.entries) >= maxSites {
			var oldest string
			for k, v := range c.entries {
				if oldest == "" || v.used.Before(c.entries[oldest].used) {
					oldest = k
				}
			}
			delete(c.entries, oldest)
		}
		e = &siteEntry{}
		c.entries[key] = e
	}
	e.used = time.Now()
	return e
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
	ent := s.sites.entry(base + "\x00" + provider + "\x00" + source)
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
