package main

import (
	"bytes"
	"container/list"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/yuin/goldmark/ast"
)

// Diagrams in languages a diagram.v1 provider lists, such as D2, are drawn
// on the server: a page shows each as an image of this plugin's,
// /-/diagrams/<key>.svg, drawn by the provider and kept here. Mermaid is
// drawn in the reader's browser (web/diagrams.js) unless a provider lists
// it.

const (
	diagramCapability = "diagram.v1"
	maxDiagramSources = 4096     // sources remembered, the least recently drawn forgotten
	maxDiagramBytes   = 64 << 20 // SVG kept in all
	diagramRetry      = 15 * time.Second
)

var diagramKeyRE = regexp.MustCompile(`^[0-9a-f]{32}$`)

// diagramSource is what a page's diagram is drawn from.
type diagramSource struct {
	lang, source string
}

// diagramKey names a diagram by what it is drawn from, so a page's image
// URL changes when its source does, and only then.
func diagramKey(lang, source string) string {
	sum := sha256.Sum256([]byte(lang + "\x00" + source))
	return hex.EncodeToString(sum[:16])
}

// diagramStore remembers the sources of the diagrams pages show, by key, and
// keeps what their providers drew.
type diagramStore struct {
	mu      sync.Mutex
	sources map[string]*list.Element // key → element of order, a *diagramEntry
	order   *list.List               // most recently used first
	bytes   int
}

type diagramEntry struct {
	key string
	src diagramSource
	svg map[string]*drawn // by theme
}

// drawn is a provider's answer for one theme: the SVG, or why there is
// none. A failure that may pass (the provider busy or gone) is tried again
// after diagramRetry.
type drawn struct {
	svg     []byte
	problem string
	at      time.Time
	retry   bool
}

func newDiagramStore() *diagramStore {
	return &diagramStore{sources: map[string]*list.Element{}, order: list.New()}
}

// remember notes a page's diagram and answers its key.
func (d *diagramStore) remember(lang, source string) string {
	key := diagramKey(lang, source)
	d.mu.Lock()
	defer d.mu.Unlock()
	if el, ok := d.sources[key]; ok {
		d.order.MoveToFront(el)
		return key
	}
	d.sources[key] = d.order.PushFront(&diagramEntry{key: key, src: diagramSource{lang, source}, svg: map[string]*drawn{}})
	for d.order.Len() > maxDiagramSources {
		d.drop(d.order.Back())
	}
	return key
}

func (d *diagramStore) drop(el *list.Element) {
	e := d.order.Remove(el).(*diagramEntry)
	for _, dr := range e.svg {
		d.bytes -= len(dr.svg)
	}
	delete(d.sources, e.key)
}

// lookup answers a key's source and what was drawn for theme, if anything.
func (d *diagramStore) lookup(key, theme string) (diagramSource, *drawn, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	el, ok := d.sources[key]
	if !ok {
		return diagramSource{}, nil, false
	}
	d.order.MoveToFront(el)
	e := el.Value.(*diagramEntry)
	dr := e.svg[theme]
	if dr != nil && dr.retry && time.Since(dr.at) > diagramRetry {
		dr = nil
	}
	return e.src, dr, true
}

// keep stores what was drawn for key and theme, forgetting the least
// recently used diagrams beyond maxDiagramBytes.
func (d *diagramStore) keep(key, theme string, dr *drawn) {
	d.mu.Lock()
	defer d.mu.Unlock()
	el, ok := d.sources[key]
	if !ok {
		return
	}
	e := el.Value.(*diagramEntry)
	if old := e.svg[theme]; old != nil {
		d.bytes -= len(old.svg)
	}
	e.svg[theme] = dr
	d.bytes += len(dr.svg)
	for d.bytes > maxDiagramBytes && d.order.Len() > 1 {
		d.drop(d.order.Back())
	}
}

// diagramLanguages answers, for each language a ready diagram.v1 provider
// lists, the provider, the first in kigumi.yml winning. One that lists
// mermaid draws it too, so the Docs tab shows it; else the browser does.
func (s *server) diagramLanguages(ctx context.Context) map[string]string {
	out := map[string]string{}
	var provs providerList
	c, err := s.coreCall(ctx, "", "/_kigumi/providers/"+diagramCapability)
	if err != nil || c.code != http.StatusOK || json.Unmarshal(c.body, &provs) != nil {
		return out // none installed (404), or none to ask now
	}
	for _, it := range provs.Items {
		if it.Status != "ready" {
			continue
		}
		c, err := s.coreCall(ctx, "", "/_kigumi/cap/"+diagramCapability+"@"+url.PathEscape(it.Name)+"/languages")
		if err != nil || c.code != http.StatusOK {
			continue
		}
		var langs struct {
			Items []struct {
				Name string `json:"name"`
			} `json:"items"`
		}
		if json.Unmarshal(c.body, &langs) != nil {
			continue
		}
		for _, l := range langs.Items {
			if _, taken := out[l.Name]; !taken && diagramLangRE.MatchString(l.Name) {
				out[l.Name] = it.Name
			}
		}
	}
	return out
}

var diagramLangRE = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`)

// langsKey is a set of languages as one string, to notice it changing.
func langsKey(langs map[string]string) string {
	keys := slices.Sorted(maps.Keys(langs))
	for i, k := range keys {
		keys[i] = k + "=" + langs[k]
	}
	return strings.Join(keys, ",")
}

// serveDiagram answers /-/diagrams/<key>.svg[?theme=dark]: the diagram
// drawn by its provider, or an image saying why it is not. The key is a
// hash of the diagram's source, so only someone who has seen the page it is
// on can name it.
func (s *server) serveDiagram(w http.ResponseWriter, r *http.Request, name string) {
	key, ok := strings.CutSuffix(name, ".svg")
	theme := r.URL.Query().Get("theme")
	if theme != "dark" {
		theme = "light"
	}
	if !ok || !diagramKeyRE.MatchString(key) {
		http.NotFound(w, r)
		return
	}
	src, dr, ok := s.diagrams.lookup(key, theme)
	if !ok {
		// Forgotten, or this plugin restarted: the page draws it again.
		writeDiagram(w, problemSVG("This diagram is not ready. Reload the page."), false)
		return
	}
	if dr == nil {
		// Drawn to the end even when the reader leaves (a page switching to
		// dark drops the light image it asked for), so the next view has it.
		ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), callTimeout) // the provider's own limit is shorter
		dr = s.drawDiagram(ctx, src, theme)
		cancel()
		s.diagrams.keep(key, theme, dr)
	}
	if dr.problem != "" {
		writeDiagram(w, problemSVG(dr.problem), false)
		return
	}
	writeDiagram(w, dr.svg, true)
}

func writeDiagram(w http.ResponseWriter, svg []byte, keep bool) {
	h := w.Header()
	h.Set("Content-Type", "image/svg+xml")
	h.Set("Content-Security-Policy", fileCSP)
	h.Set("X-Content-Type-Options", "nosniff")
	if keep {
		h.Set("Cache-Control", "private, max-age=86400") // the URL changes with the source
	} else {
		h.Set("Cache-Control", "no-store")
	}
	w.Write(svg)
}

// drawDiagram asks the language's provider to draw src.
func (s *server) drawDiagram(ctx context.Context, src diagramSource, theme string) *drawn {
	now := time.Now()
	p, err := s.providers(ctx, false)
	provider := ""
	if err == nil {
		provider = p.diagrams[src.lang]
	}
	if provider == "" {
		return &drawn{problem: fmt.Sprintf("Nothing draws %s diagrams now.", src.lang), at: now, retry: true}
	}
	body, _ := json.Marshal(map[string]string{"language": src.lang, "source": src.source, "theme": theme})
	c, err := s.corePost(ctx, "/_kigumi/cap/"+diagramCapability+"@"+url.PathEscape(provider)+"/render", body)
	switch {
	case err != nil:
		slog.WarnContext(ctx, "drawing a diagram failed", "provider", provider, "err", err)
		return &drawn{problem: "Couldn't draw this diagram right now. Try again later.", at: now, retry: true}
	case c.code == http.StatusOK:
		return &drawn{svg: c.body, at: now}
	case c.code == http.StatusBadRequest && c.errorCode() == "bad_source",
		c.code == http.StatusRequestEntityTooLarge, c.code == http.StatusUnprocessableEntity:
		return &drawn{problem: "Couldn't draw this diagram: " + c.errorMessage(), at: now}
	}
	slog.WarnContext(ctx, "drawing a diagram failed", "provider", provider, "status", c.code, "error", c.errorMessage())
	return &drawn{problem: "Couldn't draw this diagram right now. Try again later.", at: now, retry: true}
}

// problemSVG is an image of msg, in the kit's danger colour, which reads on
// light and dark pages alike.
func problemSVG(msg string) []byte {
	lines := strings.Split(msg, "\n")
	if len(lines) > 6 {
		lines = append(lines[:6], "…")
	}
	width := 0
	for _, l := range lines {
		width = max(width, len([]rune(l)))
	}
	w, h := min(max(width*7+32, 240), 960), len(lines)*18+28
	var b bytes.Buffer
	fmt.Fprintf(&b, `<svg xmlns="http://www.w3.org/2000/svg" width="%d" height="%d" viewBox="0 0 %d %d" font-family="Inter, sans-serif" font-size="13">`, w, h, w, h)
	for i, l := range lines {
		fmt.Fprintf(&b, `<text x="16" y="%d" fill="#c62828">%s</text>`, 26+i*18, html.EscapeString(l))
	}
	b.WriteString(`</svg>`)
	return b.Bytes()
}

// corePost calls a capability as the plugin with a JSON body.
func (s *server) corePost(ctx context.Context, path string, body []byte) (*call, error) {
	if s.core == "" {
		return nil, fmt.Errorf("core's address is not known")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.core+path, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+s.coreToken)
	req.Header.Set("Content-Type", "application/json")
	resp, err := s.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxAnswer))
	if err != nil {
		return nil, err
	}
	return &call{resp.StatusCode, resp.Header, b}, nil
}

// ---- in pages ----

// diagramBlock is a fenced block a provider draws, in place of its code.
type diagramBlock struct {
	ast.BaseBlock
	lang, source, href string
}

var kindDiagram = ast.NewNodeKind("Diagram")

func (n *diagramBlock) Kind() ast.NodeKind { return kindDiagram }

func (n *diagramBlock) Dump(src []byte, level int) {
	ast.DumpHelper(n, src, level, map[string]string{"lang": n.lang}, nil)
}

// diagrammer is a linker that knows the languages drawn on the server.
type diagrammer interface {
	// diagramHref answers the image of a block in lang, or false when lang
	// is not drawn on the server.
	diagramHref(lang, source string) (string, bool)
}

// diagramSet is what a site's pages need to show server-drawn diagrams.
type diagramSet struct {
	langs  map[string]string // language → provider
	store  *diagramStore
	prefix string // the plugin's mount
}

func (d *diagramSet) diagramHref(lang, source string) (string, bool) {
	if d == nil || d.langs[lang] == "" {
		return "", false
	}
	return d.prefix + "/-/diagrams/" + d.store.remember(lang, source) + ".svg", true
}
