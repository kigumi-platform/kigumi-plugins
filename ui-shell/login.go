package main

import (
	"bytes"
	"crypto/sha256"
	_ "embed"
	"encoding/base64"
	"html/template"
	"log/slog"
	"net/http"
)

//go:embed web/login.html
var loginHTML string

// loginJS is the chooser's script, inlined in the page and allowed by its
// hash in the CSP. It is static: everything it needs comes from location and
// /_kigumi/me.
//
//go:embed web/login.js
var loginJS string

var loginTmpl = template.Must(template.New("login").Parse(loginHTML))

// loginCSP is the chooser's Content-Security-Policy, as on auth-basic's login
// page, with the inline script allowed by its hash only.
var loginCSP = func() string {
	sum := sha256.Sum256([]byte(loginJS))
	return "default-src 'none'; style-src 'self' 'unsafe-inline'; script-src 'self' 'sha256-" +
		base64.StdEncoding.EncodeToString(sum[:]) + "'; img-src 'self' data:; font-src 'self'; connect-src 'self'; form-action 'self'; frame-ancestors 'none'"
}()

type loginData struct {
	Title  string
	Script template.JS
}

// renderLogin serves the login chooser at <mount>/login: a bare shell page
// listing the sign-in methods from /_kigumi/me. Core sends users there when
// more than one auth provider has a login page.
func (s *server) renderLogin(w http.ResponseWriter, r *http.Request) {
	var buf bytes.Buffer
	if err := loginTmpl.Execute(&buf, loginData{Title: s.title(), Script: template.JS(loginJS)}); err != nil {
		slog.ErrorContext(r.Context(), "render", "page", "login", "err", err)
		writeError(w, http.StatusInternalServerError, "internal", "cannot render the page")
		return
	}
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Frame-Options", "DENY")
	h.Set("Content-Security-Policy", loginCSP)
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		w.Write(buf.Bytes())
	}
}
