package main

import (
	"bytes"
	_ "embed"
	"html/template"
	"net/http"
	"regexp"
	"strings"
)

//go:embed web/home.html
var homeHTML string

var homeTmpl = template.Must(template.New("home").Parse(homeHTML))

const fallbackPrefix = "/home"

// prefixRE accepts plain absolute paths of unreserved characters. Dot segments
// are rejected separately.
var prefixRE = regexp.MustCompile(`^(/[A-Za-z0-9._~-]+)+$`)

// mountPrefix reads X-Forwarded-Prefix. Only plain absolute paths are accepted
// (never "//host", a scheme or dot segments), so links built from it cannot
// leave the site. Copied from permission-rbac; plugins share no code.
func mountPrefix(r *http.Request) string {
	p := strings.TrimRight(r.Header.Get("X-Forwarded-Prefix"), "/")
	if !prefixRE.MatchString(p) {
		return fallbackPrefix
	}
	for _, seg := range strings.Split(p[1:], "/") {
		if seg == "." || seg == ".." {
			return fallbackPrefix
		}
	}
	return p
}

type homeData struct {
	Prefix   string
	Title    string
	NotFound bool
}

// home serves the plugin's page at its mount.
func (s *server) home(w http.ResponseWriter, r *http.Request) {
	s.renderHome(w, r, http.StatusOK, false)
}

// notFound answers unknown browser paths with an HTML page in the shell.
func (s *server) notFound(w http.ResponseWriter, r *http.Request) {
	s.renderHome(w, r, http.StatusNotFound, true)
}

func (s *server) renderHome(w http.ResponseWriter, r *http.Request, code int, notFound bool) {
	var buf bytes.Buffer
	data := homeData{Prefix: mountPrefix(r), Title: s.title(), NotFound: notFound}
	if err := homeTmpl.Execute(&buf, data); err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "cannot render the page")
		return
	}
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	if r.Method != http.MethodHead {
		w.Write(buf.Bytes())
	}
}
