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

var sessionsTmpl = template.Must(template.New("sessions").Parse(sessionsHTML))

// renderSessions serves the signed-in devices page at <mount>/sessions: the
// user's sessions from core's /_kigumi/sessions, each with a sign-out, and
// for users who may manage sessions, another user's. /_kigumi/me links it
// from the user menu when core keeps sessions.
func (s *server) renderSessions(w http.ResponseWriter, r *http.Request) {
	var buf bytes.Buffer
	if err := sessionsTmpl.Execute(&buf, homeData{Prefix: mountPrefix(r), Title: s.title()}); err != nil {
		slog.ErrorContext(r.Context(), "render", "page", "sessions", "err", err)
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
