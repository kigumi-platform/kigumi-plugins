package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/entitymatch"
)

// Entity extensions: tabs and Overview cards that catalog-entity-ui.v1
// providers add to entity pages. The providers the user may access are
// listed through core on each page; each provider's extension list is cached
// and asked again with If-None-Match once it is extensionTTL old.

const (
	extensionCapability = "catalog-entity-ui.v1"
	extensionTTL        = 10 * time.Second
	extensionTimeout    = 2 * time.Second
	maxExtensions       = 16
	maxExtensionAnswer  = 1 << 20
)

var (
	extensionIDRE = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)
	elementRE     = regexp.MustCompile(`^[a-z][a-z0-9]*(-[a-z0-9]+)+$`)
)

// extensionMatch is an extension's match of catalog-entity-ui.v1, not
// included: the catalog lists not in Kigumi-Match.
type extensionMatch = entitymatch.Match

// extension is one tab or card, with the plugin and mount it comes from and
// the isolation mode it runs in on this page: "native", "kit" or "frame".
type extension struct {
	Plugin, Mount, Isolation string
	ID                       string         `json:"id"`
	Title                    string         `json:"title"`
	Placement                string         `json:"placement"`
	Module                   string         `json:"module"`
	Tag                      string         `json:"element"`
	Match                    extensionMatch `json:"match"`
	// Kit says the element is made of the page's UI kit, so the page can
	// draw it (the kit mode).
	Kit bool `json:"kit"`
	// Width is a card's width unless a layout sets one (see pagelayout.go).
	Width string `json:"width"`
	// Presence says the plugin answers whether the extension has anything
	// for an entity (see presence.go).
	Presence bool `json:"presence"`
	// Badge is, for a tab, the id of one of the plugin's entity badges
	// (badge.v1) to show beside its title unless a layout says otherwise.
	Badge string `json:"badge"`
	// Unavailable is an extension of a plugin that is down, from the last
	// list it gave: its place says so rather than vanishing, so a tab a
	// user knows, or a link to it, does not quietly go.
	Unavailable bool `json:"-"`
}

// matches reports whether the extension applies to e.
func (x *extension) matches(sel selection) bool {
	return sel.selects(&x.Match)
}

// ModuleURL is where the browser imports the extension's module from.
func (x *extension) ModuleURL() string { return strings.TrimRight(x.Mount, "/") + x.Module }

// BasePath is the plugin's mount without a trailing slash.
func (x *extension) BasePath() string { return strings.TrimRight(x.Mount, "/") }

// APIBase is the plugin's API prefix.
func (x *extension) APIBase() string { return "/api" + strings.TrimRight(x.Mount, "/") }

// extensionCache holds each provider's last good extension list.
type extensionCache struct {
	mu   sync.Mutex
	byPl map[string]*extensionEntry
}

type extensionEntry struct {
	mu      sync.Mutex // one refresh at a time per provider
	etag    string
	items   []extension
	fetched time.Time
}

func (c *extensionCache) entry(plugin string) *extensionEntry {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.byPl == nil {
		c.byPl = map[string]*extensionEntry{}
	}
	e := c.byPl[plugin]
	if e == nil {
		e = &extensionEntry{}
		c.byPl[plugin] = e
	}
	return e
}

type extensionProvider struct {
	Name      string `json:"name"`
	Status    string `json:"status"`
	Mount     string `json:"mount"`
	Isolation string `json:"isolation"`
}

// extensionsFor returns the extensions that apply to e for the user whose
// X-Kigumi-Identity is identity, tabs and cards in provider order. Failures
// only leave extensions out; the entity page always renders.
func (s *server) extensionsFor(ctx context.Context, identity string, e *Entity) []*extension {
	if s.core == "" {
		return nil
	}
	providers, err := s.extensionProviders(ctx, identity)
	if err != nil {
		slog.WarnContext(ctx, "cannot list entity extensions", "err", err)
		return nil
	}
	sel := s.selection(ctx, identity, e)
	lists := make([][]extension, len(providers))
	var wg sync.WaitGroup
	for i, p := range providers {
		if p.Mount == "" {
			continue
		}
		if p.Status != "ready" && p.Status != "degraded" {
			lists[i] = s.lastExtensions(p)
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			lists[i] = s.providerExtensions(ctx, p)
		}()
	}
	wg.Wait()
	var out []*extension
	for _, l := range lists {
		for i := range l {
			if l[i].matches(sel) {
				out = append(out, &l[i])
			}
		}
	}
	return out
}

// extensionGet calls core with the catalog's token and, when identity is
// set, the user's identity.
func (s *server) extensionGet(ctx context.Context, path, identity string, hdr http.Header) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.core+path, nil)
	if err != nil {
		return nil, err
	}
	for k, v := range hdr {
		req.Header[k] = v
	}
	req.Header.Set("Authorization", "Bearer "+s.coreToken)
	if identity != "" {
		req.Header.Set("X-Kigumi-Identity", identity)
	}
	resp, err := s.client.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return nil, err
	}
	return resp, nil
}

// extensionProviders lists the providers the user may access.
func (s *server) extensionProviders(ctx context.Context, identity string) ([]extensionProvider, error) {
	ctx, cancel := context.WithTimeout(ctx, extensionTimeout)
	defer cancel()
	resp, err := s.extensionGet(ctx, "/_kigumi/providers/"+extensionCapability, identity, nil)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxListResponse))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, answerError(resp.StatusCode, raw)
	}
	var out struct {
		Items []extensionProvider `json:"items"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("malformed provider list: %v", err)
	}
	return out.Items, nil
}

// providerExtensions returns p's extensions, from the cache while fresh.
// When asking fails the last good list is kept.
func (s *server) providerExtensions(ctx context.Context, p extensionProvider) []extension {
	c := s.extensions.entry(p.Name)
	c.mu.Lock()
	defer c.mu.Unlock()
	now := s.now()
	if c.fetched.IsZero() || now.Sub(c.fetched) >= extensionTTL {
		items, etag, err := s.fetchExtensions(ctx, p, c.etag)
		switch {
		case err != nil:
			slog.WarnContext(ctx, "entity extensions unavailable", "plugin", p.Name, "err", err)
		case items == nil: // 304
			c.fetched = now
		default:
			c.items, c.etag, c.fetched = items, etag, now
		}
	}
	// A copy, with the mount core reported and the isolation mode each runs
	// in on this page.
	out := slices.Clone(c.items)
	for i := range out {
		out[i].Mount, out[i].Isolation = p.Mount, isolationOf(p.Isolation, out[i].Kit)
	}
	return out
}

// lastExtensions returns the extensions p last listed, marked unavailable,
// without asking it, as p is down; none when it never listed any since the
// catalog started, as no tab is made up.
func (s *server) lastExtensions(p extensionProvider) []extension {
	c := s.extensions.entry(p.Name)
	c.mu.Lock()
	defer c.mu.Unlock()
	out := slices.Clone(c.items)
	for i := range out {
		out[i].Mount, out[i].Isolation, out[i].Unavailable = p.Mount, isolationOf(p.Isolation, out[i].Kit), true
	}
	return out
}

// isolationOf is the mode an extension runs in, given the plugin's isolation
// in kigumi.yml and whether the extension is made of the kit. Only an
// explicit "native" runs in the page; kit falls back to frame for an
// extension that is not made of the kit, which keeps it as isolated.
func isolationOf(configured string, kit bool) string {
	switch {
	case configured == "native":
		return "native"
	case configured == "frame" || !kit:
		return "frame"
	default:
		return "kit"
	}
}

// fetchExtensions asks p for its extensions. With etag set and the answer
// unchanged it returns nil items and no error. Invalid entries are left out.
func (s *server) fetchExtensions(ctx context.Context, p extensionProvider, etag string) ([]extension, string, error) {
	ctx, cancel := context.WithTimeout(ctx, extensionTimeout)
	defer cancel()
	hdr := http.Header{entitymatch.Header: {"not"}}
	if etag != "" {
		hdr.Set("If-None-Match", etag)
	}
	resp, err := s.extensionGet(ctx, "/_kigumi/cap/"+extensionCapability+"@"+url.PathEscape(p.Name)+"/extensions", "", hdr)
	if err != nil {
		return nil, "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotModified && etag != "" {
		return nil, "", nil
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxExtensionAnswer+1))
	if err != nil {
		return nil, "", err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, "", answerError(resp.StatusCode, raw)
	}
	if len(raw) > maxExtensionAnswer {
		return nil, "", errors.New("answer too large")
	}
	var out struct {
		Items []extension `json:"items"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, "", fmt.Errorf("malformed extension list: %v", err)
	}
	items := []extension{}
	for i, x := range out.Items {
		if len(items) == maxExtensions {
			slog.WarnContext(ctx, "entity extensions beyond the limit ignored", "plugin", p.Name, "limit", maxExtensions)
			break
		}
		x.Plugin = p.Name
		if msg := x.problem(); msg != "" {
			slog.WarnContext(ctx, "entity extension ignored", "plugin", p.Name, "index", i, "problem", msg)
			continue
		}
		if slices.ContainsFunc(items, func(y extension) bool { return y.ID == x.ID }) {
			slog.WarnContext(ctx, "entity extension ignored", "plugin", p.Name, "index", i, "problem", "duplicate id "+x.ID)
			continue
		}
		items = append(items, x)
	}
	return items, resp.Header.Get("ETag"), nil
}

// problem says what is wrong with an extension the provider sent, or "".
func (x *extension) problem() string {
	n := utf8.RuneCountInString(x.Title)
	switch {
	case !extensionIDRE.MatchString(x.ID):
		return "malformed id"
	case n < 1 || n > 40:
		return "title must be 1 to 40 characters"
	case x.Placement != "tab" && x.Placement != "card":
		return "placement must be tab or card"
	case x.Width != "" && !slices.Contains(cardWidths, x.Width):
		return "width must be small, medium, large, full or fill"
	case !elementRE.MatchString(x.Tag) || !strings.HasPrefix(x.Tag, x.Plugin+"-"):
		return "element must be a custom element name starting with " + x.Plugin + "-"
	case !strings.HasPrefix(x.Module, "/") || strings.ContainsAny(x.Module, "?#\\") ||
		slices.ContainsFunc(strings.Split(x.Module[1:], "/"), func(seg string) bool { return seg == "" || seg == "." || seg == ".." }):
		return "module must be a path under the mount"
	}
	if err := cmp.Or(x.Match.CheckWithFilter(), x.Match.CheckKindRefs()); err != nil {
		return "match." + err.Error()
	}
	return ""
}

// forMatch is e as an entity selector looks at it, with the problems the
// catalog has found (ps, those of every entity) counted for it.
func (e *Entity) forMatch(ps []Problem) entitymatch.Entity {
	b, err := json.Marshal(e)
	if err != nil {
		return entitymatch.Entity{}
	}
	m, _ := entitymatch.FromJSON(b)
	m.Tier, m.TierKnown = e.tier, true
	m.Ancestors, m.AncestorsKnown = e.ancestors, true
	ref := e.Ref()
	for _, p := range ps {
		if p.Entity == ref {
			m.Problems++
			if p.Severity == "error" {
				m.ErrorProblems++
			}
		}
	}
	m.ProblemsKnown = true
	return m
}

// selection is an entity as selectors see it, with who answers the user
// looking at it, what me and my-groups are, for a selector that asks.
// who is nil, or answers nil, when there is no user to know.
type selection struct {
	entity entitymatch.Entity
	who    func(m *entitymatch.Match) *entitymatch.Identity
	// view answers the entity as the user may see it, for a filter, which
	// reads that and never the whole entity; false when it cannot be told.
	// Nil is that.
	view func() (entitymatch.Entity, bool)
}

// selection is e for the user whose X-Kigumi-Identity is identity. Who
// they are is found once, when a selector first asks, from the verified
// token as the query finds it; when that cannot be told, me and my-groups
// select nothing.
func (s *server) selection(ctx context.Context, identity string, e *Entity) selection {
	x := s.index()
	var ps []Problem
	if x != nil {
		ps = s.problems(x)
	}
	var once sync.Once
	var who *entitymatch.Identity
	var viewOnce sync.Once
	var view entitymatch.Entity
	var viewOK bool
	return selection{entity: e.forMatch(ps), view: func() (entitymatch.Entity, bool) {
		viewOnce.Do(func() {
			if x == nil {
				return
			}
			rs, err := s.readable(ctx, identity, x, []*Entity{e}, "")
			if err != nil {
				slog.WarnContext(ctx, "cannot tell what an entity looks like to its viewer", "err", err)
				return
			}
			if !rs.can(e) {
				return
			}
			view, viewOK = rs.redact(x, e).forMatch(ps), true
			view.EnvTier, view.AncestorsOf = envTierFor(x, rs), ancestorsFor(x, rs)
		})
		return view, viewOK
	}, who: func(m *entitymatch.Match) *entitymatch.Identity {
		once.Do(func() {
			if x == nil {
				return
			}
			var err error
			if who, err = s.who(ctx, identity, x, m); err != nil {
				slog.WarnContext(ctx, "cannot tell who is looking at an entity", "err", err)
				who = nil
			}
		})
		return who
	}}
}

func (sel selection) selects(m *entitymatch.Match) bool {
	var who *entitymatch.Identity
	if sel.who != nil && m.UsesIdentity() {
		who = sel.who(m)
	}
	e := sel.entity
	if m.HasFilter() {
		// Never the whole entity: the user's view, or nothing.
		var ok bool
		if sel.view == nil {
			return false
		}
		if e, ok = sel.view(); !ok {
			return false
		}
	}
	return m.MatchesFor(e, who)
}
