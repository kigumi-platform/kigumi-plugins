package main

import (
	"bytes"
	_ "embed"
	"html/template"
	"log/slog"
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

// page serves browser GET and HEAD requests. Core forwards the full request
// path, so the home page is at the mount itself (prefix or prefix + "/");
// <prefix>/login is the login chooser, <prefix>/sessions the signed-in
// devices page, <prefix>/user-sessions the admin page of anyone's,
// <prefix>/settings the General section of a person's Settings, <prefix>/events the event hub's admin page and
// <prefix>/status the plugins' status page; any other path is an HTML
// "Not found" page in the shell.
func (s *server) page(w http.ResponseWriter, r *http.Request) {
	prefix := mountPrefix(r)
	if r.URL.Path == prefix+"/login" {
		s.renderLogin(w, r)
		return
	}
	if r.URL.Path == prefix+"/sessions" {
		s.renderSessions(w, r)
		return
	}
	if r.URL.Path == prefix+"/user-sessions" {
		s.renderUserSessions(w, r)
		return
	}
	if r.URL.Path == prefix+"/settings" {
		s.renderSettings(w, r)
		return
	}
	if r.URL.Path == prefix+"/events" {
		s.renderEvents(w, r)
		return
	}
	if r.URL.Path == prefix+"/status" {
		s.renderStatus(w, r)
		return
	}
	if r.URL.Path == prefix || r.URL.Path == prefix+"/" {
		s.renderHome(w, r, http.StatusOK, false)
		return
	}
	s.renderHome(w, r, http.StatusNotFound, true)
}

func (s *server) renderHome(w http.ResponseWriter, r *http.Request, code int, notFound bool) {
	var buf bytes.Buffer
	data := homeData{Prefix: mountPrefix(r), Title: s.title(), NotFound: notFound}
	if err := homeTmpl.Execute(&buf, data); err != nil {
		slog.ErrorContext(r.Context(), "render", "page", "home", "err", err)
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
