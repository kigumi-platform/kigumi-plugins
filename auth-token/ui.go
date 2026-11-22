package main

import (
	"bytes"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"html/template"
	"log/slog"
	"net/http"
	"regexp"
	"strings"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/identity"
)

//go:embed web
var webFS embed.FS

// openapiDoc documents the plugin's own API; the manifest points core at it
// (api.openapi).
//
//go:embed openapi.yml
var openapiDoc []byte

// pageCSP allows only this origin. shell.js adds inline speculation rules for
// prefetching.
const pageCSP = "default-src 'none'; script-src 'self' 'inline-speculation-rules'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; " +
	"font-src 'self' data:; connect-src 'self'; form-action 'self'; frame-ancestors 'none'; base-uri 'none'"

var page = template.Must(template.ParseFS(webFS, "web/tokens.html"))

// cliPage approves a command-line sign-in (cli-login.v1).
var cliPage = template.Must(template.ParseFS(webFS, "web/cli.html"))

// asset is a script the plugin serves, with its ETag.
type asset struct {
	body []byte
	etag string
}

func loadAsset(name string) asset {
	b, _ := webFS.ReadFile("web/" + name)
	sum := sha256.Sum256(b)
	return asset{b, `"` + hex.EncodeToString(sum[:8]) + `"`}
}

// assets are the pages' script and the catalog card's module, by path.
var assets = map[string]asset{
	"/assets/tokens.js":       loadAsset("tokens.js"),
	"/assets/account-card.js": loadAsset(accountCardModule[len("/assets/"):]),
	"/assets/cli.js":          loadAsset("cli.js"),
}

var prefixRE = regexp.MustCompile(`^(/[A-Za-z0-9._~-]+)+$`)

// mountPrefix reads X-Forwarded-Prefix. Only plain absolute paths are accepted
// (never "//host" or a scheme), so links built from it cannot leave the site.
func mountPrefix(r *http.Request) string {
	p := strings.TrimRight(r.Header.Get("X-Forwarded-Prefix"), "/")
	if prefixRE.MatchString(p) {
		return p
	}
	return defaultMount
}

// mayNotCreate reports whether the page's user is known not to be allowed
// to make tokens, so the page leaves out New token. Unknown is false: the
// API checks again when a token is made.
func (s *server) mayNotCreate(r *http.Request) bool { return s.mayNot(r, s.canCreate) }

// mayNotSignIn reports whether the page's user is known not to be allowed
// to approve command-line sign-ins, so the page says so up front. Unknown
// is false: approving checks again.
func (s *server) mayNotSignIn(r *http.Request) bool { return s.mayNot(r, s.canSignIn) }

// mayNot reports whether can says no for the page's user, false when not
// known.
func (s *server) mayNot(r *http.Request, can func(*http.Request, caller) (bool, error)) bool {
	raw := r.Header.Get(identity.Header)
	if raw == "" {
		return false
	}
	id, err := s.verifier.Verify(r.Context(), raw)
	if err != nil || id.Guest || id.IdP == s.name {
		return false
	}
	ok, err := can(r, caller{id, raw})
	return err == nil && !ok
}

// serveUI answers the plugin's pages, /api<mount>/tokens, /api<mount>/cli
// and the API document.
func (s *server) serveUI(w http.ResponseWriter, r *http.Request) {
	prefix := mountPrefix(r)
	if r.URL.Path == "/api"+prefix+"/openapi.yml" && (r.Method == http.MethodGet || r.Method == http.MethodHead) {
		w.Header().Set("Content-Type", "application/yaml")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Write(openapiDoc)
		return
	}
	if rest, ok := strings.CutPrefix(r.URL.Path, "/api"+prefix+"/tokens"); ok && (rest == "" || strings.HasPrefix(rest, "/")) {
		s.serveAPI(w, r, rest)
		return
	}
	if rest, ok := strings.CutPrefix(r.URL.Path, "/api"+prefix+"/cli"); ok && (rest == "" || strings.HasPrefix(rest, "/")) {
		s.serveCLIAPI(w, r, rest)
		return
	}
	if r.URL.Path == "/api"+prefix+"/revoke" {
		s.revokeLeaked(w, r)
		return
	}
	if strings.HasPrefix(r.URL.Path, "/api/") {
		writeError(w, http.StatusNotFound, "not_found", "not found")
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
	case assets[rest].body != nil:
		a := assets[rest]
		h := w.Header()
		h.Set("Content-Type", "text/javascript; charset=utf-8")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Cache-Control", "no-cache")
		h.Set("ETag", a.etag)
		if r.Header.Get("If-None-Match") == a.etag {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Write(a.body)
	case rest == "/" || rest == "/all" || rest == "/accounts":
		data := map[string]any{"Prefix": prefix, "All": rest == "/all", "Accounts": rest == "/accounts", "NoCreate": rest == "/" && s.mayNotCreate(r)}
		writePage(w, r, page, data)
	case rest == "/cli" || rest == "/device":
		// The login or code comes from the URL; the page asks the API what
		// it is, so nothing about the login is in the page itself.
		q := r.URL.Query()
		cfg := s.config()
		data := map[string]any{"Prefix": prefix, "Device": rest == "/device", "Login": q.Get("login"), "Code": q.Get("code"),
			"NoDevice": rest == "/device" && cfg != nil && !cfg.CLILogin.Device, "NoSignIn": s.mayNotSignIn(r), "Result": cliResult(q.Get("result"))}
		writePage(w, r, cliPage, data)
	default:
		http.NotFound(w, r)
	}
}

// writePage renders one of the plugin's pages.
func writePage(w http.ResponseWriter, r *http.Request, t *template.Template, data map[string]any) {
	var buf bytes.Buffer
	if err := t.Execute(&buf, data); err != nil {
		slog.ErrorContext(r.Context(), "render", "err", err)
		http.Error(w, "render error", http.StatusInternalServerError)
		return
	}
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Content-Security-Policy", pageCSP)
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("X-Frame-Options", "DENY")
	h.Set("Referrer-Policy", "same-origin")
	h.Set("Cache-Control", "no-store")
	w.Write(buf.Bytes())
}
