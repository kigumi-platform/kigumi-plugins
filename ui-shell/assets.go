package main

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io/fs"
	"net/http"
	"strings"
)

//go:embed web
var webFS embed.FS

const (
	// The replacement also sets --k-primary-src: the dark themes derive their
	// lighter primary from it, since --k-primary cannot refer to itself.
	primaryLine = "--k-primary: " + defaultPrimary + ";"
	configLine  = "const CONFIG = {};"

	// uiURL is where core serves the files to browsers.
	uiURL = "/_kigumi/ui/"
	// svgCSP goes on configured SVG images in case one is opened as a page:
	// no scripts, nothing loaded but its own inline styles and data: images.
	svgCSP = "default-src 'none'; style-src 'unsafe-inline'; img-src data:; sandbox"
)

// asset is one rendered file ready to serve.
type asset struct {
	body        []byte
	etag        string
	contentType string
	// cache is the Cache-Control value: pages revalidate kit.css and the like
	// on every load, fonts are kept for a week since they rarely change.
	cache string
	csp   string // Content-Security-Policy, if any
}

// assetSet maps a served file name to its rendered content.
type assetSet map[string]*asset

// render builds the served files for cfg from the embedded web directory.
func render(cfg config) (*assetSet, error) {
	return renderFrom(webFS, cfg)
}

// renderFrom is render over any file system holding kit.css, shell.js,
// picker.js, pager.js, chart.js, bar.js, redraw.js, time.js, highlight.js, popups.js, badges.js, tabs.js, telemetry.js, dev.js, icons.svg, logo.svg and the fonts, either at its root or
// under web/.
func renderFrom(files fs.FS, cfg config) (*assetSet, error) {
	if st, err := fs.Stat(files, "web"); err == nil && st.IsDir() {
		sub, err := fs.Sub(files, "web")
		if err != nil {
			return nil, err
		}
		files = sub
	}
	read := func(name string) ([]byte, error) {
		b, err := fs.ReadFile(files, name)
		if err != nil {
			return nil, fmt.Errorf("render: %w", err)
		}
		return b, nil
	}
	css, err := read("kit.css")
	if err != nil {
		return nil, err
	}
	if n := bytes.Count(css, []byte(primaryLine)); n != 1 {
		return nil, fmt.Errorf("render: kit.css must contain %q exactly once, found %d", primaryLine, n)
	}
	primary := cmp.Or(cfg.Colors.Primary, defaultPrimary)
	css = bytes.Replace(css, []byte(primaryLine), []byte("--k-primary: "+primary+"; --k-primary-src: "+primary+";"), 1)
	// Branding goes last so it wins over the defaults above, each part over
	// the one before: tokens derived from colors, the styles overrides, then
	// the operator's own stylesheet.
	css = append(css, tokenCSS("tokens derived from the ui-shell config (colors)", colorTokens(cfg.Colors))...)
	css = append(css, tokenCSS("token overrides from the ui-shell config (styles)", cfg.Styles)...)
	if len(cfg.css) > 0 {
		css = append(css, "\n/* ---- branding: stylesheet from the ui-shell config (css) ---- */\n\n"...)
		css = append(css, cfg.css...)
	}

	js, err := read("shell.js")
	if err != nil {
		return nil, err
	}
	if n := bytes.Count(js, []byte(configLine)); n != 1 {
		return nil, fmt.Errorf("render: shell.js must contain %q exactly once, found %d", configLine, n)
	}
	// kigumi's own logo shows until one is configured.
	logo := cfg.logo
	if logo == nil {
		b, err := read("logo.svg")
		if err != nil {
			return nil, err
		}
		logo = &brandImage{body: b, contentType: "image/svg+xml"}
	}
	// The shell learns the branding images' URLs; the favicon defaults to the
	// logo. An absent logoDark means none.
	shellConf := map[string]any{"title": cfg.Title}
	images := map[string]*brandImage{"logo": logo, "logo-dark": cfg.logoDark, "favicon": cfg.favicon}
	for key, name := range map[string]string{"logo": "logo", "logoDark": "logo-dark", "favicon": "favicon"} {
		if images[name] != nil {
			shellConf[key] = uiURL + name
		}
	}
	if cfg.favicon == nil {
		shellConf["favicon"] = uiURL + "logo"
	}
	if cfg.Header != nil {
		shellConf["header"] = cfg.Header
	}
	if cfg.Guide != "" {
		shellConf["guide"] = cfg.Guide
	}
	// json.Marshal escapes <, > and &, so the title cannot end a script block.
	conf, err := json.Marshal(shellConf)
	if err != nil {
		return nil, err
	}
	js = bytes.Replace(js, []byte(configLine), []byte("const CONFIG = "+string(conf)+";"), 1)

	picker, err := read("picker.js")
	if err != nil {
		return nil, err
	}
	highlight, err := read("highlight.js")
	if err != nil {
		return nil, err
	}
	pager, err := read("pager.js")
	if err != nil {
		return nil, err
	}
	chart, err := read("chart.js")
	if err != nil {
		return nil, err
	}
	bar, err := read("bar.js")
	if err != nil {
		return nil, err
	}
	redraw, err := read("redraw.js")
	if err != nil {
		return nil, err
	}
	timejs, err := read("time.js")
	if err != nil {
		return nil, err
	}
	popups, err := read("popups.js")
	if err != nil {
		return nil, err
	}
	badges, err := read("badges.js")
	if err != nil {
		return nil, err
	}
	tabs, err := read("tabs.js")
	if err != nil {
		return nil, err
	}
	icons, err := read("icons.svg")
	if err != nil {
		return nil, err
	}
	telemetry, err := read("telemetry.js")
	if err != nil {
		return nil, err
	}
	dev, err := read("dev.js")
	if err != nil {
		return nil, err
	}
	set := assetSet{
		"kit.css":   newAsset(css, "text/css; charset=utf-8"),
		"shell.js":  newAsset(js, "text/javascript; charset=utf-8"),
		"picker.js": newAsset(picker, "text/javascript; charset=utf-8"),
		"popups.js": newAsset(popups, "text/javascript; charset=utf-8"),
		// The kit's pager, imported by plugin pages and extensions.
		"pager.js": newAsset(pager, "text/javascript; charset=utf-8"),
		// The kit's line chart, imported by plugin pages.
		"chart.js": newAsset(chart, "text/javascript; charset=utf-8"),
		// The kit's bar of what makes up a whole, imported by plugin pages.
		"bar.js": newAsset(bar, "text/javascript; charset=utf-8"),
		// Draws a page again in place, for plugin pages.
		"redraw.js": newAsset(redraw, "text/javascript; charset=utf-8"),
		// The zone pages show times in, and formatters in it.
		"time.js": newAsset(timejs, "text/javascript; charset=utf-8"),
		// JSON and YAML highlighting, for shell.js and plugin pages.
		"highlight.js": newAsset(highlight, "text/javascript; charset=utf-8"),
		// badge.v1 badges, for the sidebar and other plugins' pages.
		"badges.js": newAsset(badges, "text/javascript; charset=utf-8"),
		// .k-tabs rows that fit: the rest in a More menu, for shell.js.
		"tabs.js": newAsset(tabs, "text/javascript; charset=utf-8"),
		// Loaded by shell.js only when core's telemetry.browser is on.
		"telemetry.js": newAsset(telemetry, "text/javascript; charset=utf-8"),
		// Loaded by shell.js only while kigumi dev runs core.
		"dev.js":    newAsset(dev, "text/javascript; charset=utf-8"),
		"icons.svg": newAsset(icons, "image/svg+xml"),
	}
	for name, img := range images {
		if img == nil {
			continue
		}
		a := newAsset(img.body, img.contentType)
		if img.contentType == "image/svg+xml" {
			a.csp = svgCSP
		}
		set[name] = a
	}
	for _, name := range fontFiles {
		b, err := read(name)
		if err != nil {
			return nil, err
		}
		a := newAsset(b, "font/woff2")
		a.cache = "public, max-age=604800"
		set[name] = a
	}
	return &set, nil
}

// fontFiles are served as is; kit.css declares them with @font-face.
var fontFiles = []string{"inter.woff2", "jetbrains-mono.woff2"}

func newAsset(body []byte, contentType string) *asset {
	sum := sha256.Sum256(body)
	return &asset{body: body, etag: `"` + hex.EncodeToString(sum[:])[:16] + `"`, contentType: contentType, cache: "no-cache"}
}

// matchesETag reports whether an If-None-Match header value matches etag.
func matchesETag(header, etag string) bool {
	for _, part := range strings.Split(header, ",") {
		part = strings.TrimSpace(part)
		if part == "*" || strings.TrimPrefix(part, "W/") == etag {
			return true
		}
	}
	return false
}

// handleAsset serves GET and HEAD /_kigumi/cap/ui.v1/{file}.
func (s *server) handleAsset(w http.ResponseWriter, r *http.Request) {
	set := s.assets()
	if set == nil {
		writeError(w, http.StatusServiceUnavailable, "not_configured", "the plugin has not received its configuration yet")
		return
	}
	a := (*set)[r.PathValue("file")]
	if a == nil {
		writeError(w, http.StatusNotFound, "not_found", "no such file")
		return
	}
	h := w.Header()
	h.Set("Content-Type", a.contentType)
	h.Set("Cache-Control", a.cache)
	h.Set("ETag", a.etag)
	if a.csp != "" {
		h.Set("Content-Security-Policy", a.csp)
	}
	if inm := r.Header.Get("If-None-Match"); inm != "" && matchesETag(inm, a.etag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	h.Set("Content-Length", fmt.Sprint(len(a.body)))
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		w.Write(a.body)
	}
}
