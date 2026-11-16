package main

import (
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"io/fs"
	"mime"
	"net/http"
	"path"
	"strings"
)

// The plugin's page, at its mount, and the scripts and styles under
// /assets/ it shares with the catalog's Calendar tab, which sandboxed
// frames load without a user (manifest public).

//go:embed web
var webFS embed.FS

// pageCSP allows only this origin. shell.js adds inline speculation rules for
// prefetching.
const pageCSP = "default-src 'none'; script-src 'self' 'inline-speculation-rules'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; " +
	"font-src 'self' data:; connect-src 'self'; form-action 'self'; frame-ancestors 'none'; base-uri 'none'"

// asset is a file the plugin serves, with its ETag.
type asset struct {
	body  []byte
	ctype string
	etag  string
}

var (
	page   = loadAsset("calendar.html")
	assets = loadAssets()
)

func loadAsset(name string) asset {
	b, _ := webFS.ReadFile("web/" + name)
	sum := sha256.Sum256(b)
	ctype := mime.TypeByExtension(path.Ext(name))
	if ctype == "" {
		ctype = "text/plain; charset=utf-8"
	}
	return asset{b, ctype, `"` + hex.EncodeToString(sum[:8]) + `"`}
}

// loadAssets loads web/assets, by name.
func loadAssets() map[string]asset {
	out := map[string]asset{}
	_ = fs.WalkDir(webFS, "web/assets", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		name := strings.TrimPrefix(p, "web/")
		out[strings.TrimPrefix(name, "assets/")] = loadAsset(name)
		return nil
	})
	return out
}

// serveUI answers the page and its assets.
func (s *server) serveUI(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	prefix := mountPrefix(r)
	rest, ok := strings.CutPrefix(r.URL.Path, prefix)
	h := w.Header()
	switch name, isAsset := strings.CutPrefix(rest, "/assets/"); {
	case !ok:
		http.NotFound(w, r)
	case rest == "":
		http.Redirect(w, r, prefix+"/", http.StatusMovedPermanently)
	case rest == "/":
		h.Set("Content-Type", page.ctype)
		h.Set("Content-Security-Policy", pageCSP)
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "same-origin")
		h.Set("Cache-Control", "no-store")
		w.Write(page.body)
	case isAsset && assets[name].body != nil:
		a := assets[name]
		h.Set("Content-Type", a.ctype)
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Cache-Control", "no-cache")
		h.Set("ETag", a.etag)
		if r.Header.Get("If-None-Match") == a.etag {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Write(a.body)
	default:
		http.NotFound(w, r)
	}
}
