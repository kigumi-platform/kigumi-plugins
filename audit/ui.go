package main

import (
	"bytes"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"html/template"
	"io/fs"
	specaudit "kigumi.sadman.xyz/kigumi/spec/audit"
	"log/slog"
	"mime"
	"net/http"
	"path"
	"regexp"
	"strings"
)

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

// serveUI serves the page, its assets and the API.
func (s *server) serveUI(w http.ResponseWriter, r *http.Request) {
	prefix := mountPrefix(r)
	if api, ok := strings.CutPrefix(r.URL.Path, "/api"+prefix+"/"); ok {
		s.serveAPI(w, r, api)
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
	case rest == "/":
		var buf bytes.Buffer
		if err := page.Execute(&buf, map[string]string{"Prefix": prefix, "Version": pluginVersion, "Name": s.name}); err != nil {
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

// serveAPI routes /api<mount>/<api>.
func (s *server) serveAPI(w http.ResponseWriter, r *http.Request, api string) {
	if s.store == nil && api != "openapi.yml" {
		writeError(w, http.StatusServiceUnavailable, "not_ready", "the store is not open")
		return
	}
	// Nothing is answered before the restrictions are known: a read must
	// not show what one hides.
	if api != "openapi.yml" && s.masks.Load() == nil {
		if err := s.reloadMasks(r.Context()); err != nil {
			slog.ErrorContext(r.Context(), "restrictions not read", "err", err)
			writeError(w, http.StatusServiceUnavailable, "store_error", "the restrictions can't be read right now; try again")
			return
		}
	}
	switch api {
	case "openapi.yml":
		w.Header().Set("Content-Type", "application/yaml")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Write(openapiDoc)
	case "events":
		s.handleEvents(w, r)
	case "access":
		s.handleAccess(w, r)
	case "types":
		s.handleTypes(w, r)
	case "schema":
		// The event's shape as the spec this plugin was built with says,
		// for the page to show the fields an event leaves out.
		w.Header().Set("Content-Type", "application/schema+json")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Write(specaudit.Schema)
	case "status":
		s.handleStatus(w, r)
	case "export":
		s.handleExport(w, r)
	case "bundle":
		s.handleBundle(w, r)
	case "restrictions":
		s.handleRestrictions(w, r)
	case "restrictions/preview":
		s.handleRestrictionPreview(w, r)
	default:
		if id, ok := strings.CutSuffix(strings.TrimPrefix(api, "restrictions/"), "/lift"); ok && strings.HasPrefix(api, "restrictions/") && !strings.Contains(id, "/") {
			s.handleLift(w, r, id)
			return
		}
		if rest, ok := strings.CutPrefix(api, "events/"); ok {
			if instance, seq, ok := strings.Cut(rest, "/"); ok && !strings.Contains(seq, "/") {
				s.handleEvent(w, r, instance, seq)
				return
			}
		}
		writeError(w, http.StatusNotFound, "not_found", "no such endpoint")
	}
}
