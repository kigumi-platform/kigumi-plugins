package main

import (
	"bytes"
	_ "embed"
	"html/template"
	"log/slog"
	"net/http"
)

//go:embed web/sessions.html
var sessionsHTML string

//go:embed web/user-sessions.html
var userSessionsHTML string

// sessionsTableHTML is the script both pages of sessions share.
//
//go:embed web/sessions-table.html
var sessionsTableHTML string

var (
	sessionsTmpl     = sessionsPage("sessions", sessionsHTML)
	userSessionsTmpl = sessionsPage("user-sessions", userSessionsHTML)
)

func sessionsPage(name, html string) *template.Template {
	t := template.Must(template.New(name).Parse(html))
	template.Must(t.New("sessions-table").Parse(sessionsTableHTML))
	return t
}

//go:embed web/settings.html
var settingsHTML string

var settingsTmpl = template.Must(template.New("settings").Parse(settingsHTML))

//go:embed web/events.html
var eventsHTML string

var eventsTmpl = template.Must(template.New("events").Parse(eventsHTML))

//go:embed web/status.html
var statusHTML string

var statusTmpl = template.Must(template.New("status").Parse(statusHTML))

// renderSessions serves the signed-in devices page at <mount>/sessions: the
// user's own sessions from core's /_kigumi/sessions, each with a sign-out.
// /_kigumi/me links it from the user menu when core keeps sessions.
func (s *server) renderSessions(w http.ResponseWriter, r *http.Request) {
	s.renderAdmin(w, r, sessionsTmpl, "sessions")
}

// renderUserSessions serves another user's sessions at
// <mount>/user-sessions, for users with core.sessions.manage, whom the user
// menu links it for. Core checks the permission again.
func (s *server) renderUserSessions(w http.ResponseWriter, r *http.Request) {
	s.renderAdmin(w, r, userSessionsTmpl, "user-sessions")
}

// renderSettings serves the General section of a person's Settings at
// <mount>/settings: who they are, their theme and time zone, saved with
// core's /_kigumi/me/preferences. /_kigumi/me links it as settings; the
// shell draws the other sections, plugins' account links, beside it.
func (s *server) renderSettings(w http.ResponseWriter, r *http.Request) {
	s.renderAdmin(w, r, settingsTmpl, "settings")
}

// renderEvents serves the events page at <mount>/events, for users with
// core.events.watch, whom the user menu links it for: core's event hub's
// live events, watchers and their lag, and event types, all from core's
// /_kigumi/events endpoints, which check the permission again.
func (s *server) renderEvents(w http.ResponseWriter, r *http.Request) {
	s.renderAdmin(w, r, eventsTmpl, "events")
}

// renderStatus serves the status page at <mount>/status, for users with
// core.status.read, an admin's or anyone's it is granted to, whom the user
// menu links it for (under help): every plugin's
// status, conditions, restarts and circuit breaker from core's
// /_kigumi/status, which checks the permission again.
func (s *server) renderStatus(w http.ResponseWriter, r *http.Request) {
	s.renderAdmin(w, r, statusTmpl, "status")
}

// renderAdmin serves a page of core's data the browser fetches itself.
func (s *server) renderAdmin(w http.ResponseWriter, r *http.Request, tmpl *template.Template, page string) {
	var buf bytes.Buffer
	if err := tmpl.Execute(&buf, homeData{Prefix: mountPrefix(r), Title: s.title()}); err != nil {
		slog.ErrorContext(r.Context(), "render", "page", page, "err", err)
		writeError(w, http.StatusInternalServerError, "internal", "cannot render the page")
		return
	}
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Frame-Options", "DENY")
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		w.Write(buf.Bytes())
	}
}
