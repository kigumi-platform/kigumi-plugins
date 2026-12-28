package main

import (
	"bytes"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"html/template"
	"io/fs"
	"log/slog"
	"mime"
	"net/http"
	"path"
	"regexp"
	"strings"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/buildinfo"
)

//go:embed web
var webFS embed.FS

// pageCSP allows only this origin: Scalar is served from the plugin and its
// fonts, telemetry and assistant features are off. Scalar injects its styles inline,
// and shell.js adds inline speculation rules for prefetching. Scalar probes for
// eval once (and works without it), which the browser reports as a violation.
const pageCSP = "default-src 'none'; script-src 'self' 'inline-speculation-rules'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; " +
	"font-src 'self' data:; connect-src 'self'; form-action 'self'; frame-ancestors 'none'; base-uri 'none'"

var page = template.Must(template.ParseFS(webFS, "web/index.html"))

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

// mountPrefix reads X-Forwarded-Prefix. Only plain absolute paths are accepted
// (never "//host" or a scheme), so links built from it cannot leave the site.
func mountPrefix(r *http.Request) string {
	p := strings.TrimRight(r.Header.Get("X-Forwarded-Prefix"), "/")
	if prefixRE.MatchString(p) {
		return p
	}
	return defaultPrefix
}

func (s *server) serveUI(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	prefix := mountPrefix(r)
	rest, ok := strings.CutPrefix(r.URL.Path, prefix)
	switch {
	case !ok:
		http.NotFound(w, r)
	case rest == "":
		http.Redirect(w, r, prefix+"/", http.StatusMovedPermanently)
	case rest == "/":
		var buf bytes.Buffer
		if err := page.Execute(&buf, map[string]string{"Prefix": prefix, "Version": buildinfo.Version()}); err != nil {
			slog.ErrorContext(r.Context(), "render", "err", err)
			http.Error(w, "render error", http.StatusInternalServerError)
			return
		}
		h := w.Header()
		h.Set("Content-Type", "text/html; charset=utf-8")
		h.Set("Content-Security-Policy", pageCSP)
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "same-origin")
		h.Set("Cache-Control", "no-cache")
		w.Write(buf.Bytes())
	case strings.HasPrefix(rest, "/assets/"):
		a, ok := assets[strings.TrimPrefix(rest, "/assets/")]
		if !ok {
			http.NotFound(w, r)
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
	default:
		http.NotFound(w, r)
	}
}
