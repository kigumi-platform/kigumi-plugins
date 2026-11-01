package main

import (
	"html/template"
	"net/http"
	"strings"
)

const defaultPrefix = "/auth"

var loginTmpl = template.Must(template.New("login").Parse(`<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>Sign in</title>
<style>
body{font:16px/1.4 system-ui,sans-serif;background:#f4f4f5;margin:0;display:grid;place-items:center;min-height:100vh}
form{background:#fff;padding:2rem;border-radius:8px;box-shadow:0 1px 4px #0003;width:min(20rem,90vw)}
h1{font-size:1.25rem;margin:0 0 1rem}
label{display:block;margin:.75rem 0 .25rem}
input:not([type=hidden]){width:100%;box-sizing:border-box;padding:.5rem;font:inherit}
button{margin-top:1.25rem;width:100%;padding:.6rem;font:inherit;cursor:pointer}
.error{color:#b00020;margin:0 0 .5rem}
</style>
</head>
<body>
<form method="post" action="{{.Action}}">
<h1>Sign in</h1>
{{if .Error}}<p class="error" role="alert">invalid username or password</p>{{end}}
<label for="username">Username</label>
<input id="username" name="username" value="{{.Username}}" autocomplete="username" autofocus required>
<label for="password">Password</label>
<input id="password" name="password" type="password" autocomplete="current-password" required>
<input type="hidden" name="next" value="{{.Next}}">
<button type="submit">Sign in</button>
</form>
</body>
</html>
`))

type loginView struct {
	Action   string
	Next     string
	Username string
	Error    bool
}

// safeNext returns next if it is a local absolute path, else "/".
// It must start with "/" and not with "//" or "/\"; control characters are
// rejected too, since browsers strip tabs and newlines from URLs.
func safeNext(next string) string {
	if !strings.HasPrefix(next, "/") || strings.HasPrefix(next, "//") || strings.HasPrefix(next, `/\`) {
		return "/"
	}
	for _, r := range next {
		if r < 0x20 || r == 0x7f {
			return "/"
		}
	}
	return next
}

// mountPrefix returns the plugin mount from X-Forwarded-Prefix, falling back to /auth.
func mountPrefix(r *http.Request) string {
	p := strings.TrimRight(r.Header.Get("X-Forwarded-Prefix"), "/")
	if p == "" || safeNext(p) != p || strings.ContainsAny(p, `\?#"'<>`) {
		return defaultPrefix
	}
	return p
}

func (s *server) renderLogin(w http.ResponseWriter, r *http.Request, code int, v loginView) {
	v.Action = mountPrefix(r) + "/login"
	v.Next = safeNext(v.Next)
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Frame-Options", "DENY")
	h.Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; form-action 'self'; frame-ancestors 'none'")
	w.WriteHeader(code)
	loginTmpl.Execute(w, v)
}

// serveUI routes UI requests by their path relative to the mount, so the
// plugin works under any mount; core forwards paths unchanged.
func (s *server) serveUI(w http.ResponseWriter, r *http.Request) {
	rest, ok := strings.CutPrefix(r.URL.Path, mountPrefix(r))
	var allowed string
	var h http.HandlerFunc
	switch {
	case !ok:
	case rest == "/login" && r.Method == http.MethodGet:
		h = s.handleLoginForm
	case rest == "/login" && r.Method == http.MethodPost:
		h = s.handleLoginSubmit
	case rest == "/logout" && r.Method == http.MethodPost:
		h = s.handleLogout
	case rest == "/login":
		allowed = "GET, POST"
	case rest == "/logout":
		allowed = http.MethodPost
	}
	switch {
	case h != nil:
		h(w, r)
	case allowed != "":
		w.Header().Set("Allow", allowed)
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	default:
		http.NotFound(w, r)
	}
}

func (s *server) handleLoginForm(w http.ResponseWriter, r *http.Request) {
	if s.config() == nil {
		http.Error(w, "not configured", http.StatusServiceUnavailable)
		return
	}
	s.renderLogin(w, r, http.StatusOK, loginView{Next: r.URL.Query().Get("next")})
}

func (s *server) handleLoginSubmit(w http.ResponseWriter, r *http.Request) {
	cfg := s.config()
	if cfg == nil {
		http.Error(w, "not configured", http.StatusServiceUnavailable)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	username, password, next := r.PostForm.Get("username"), r.PostForm.Get("password"), safeNext(r.PostForm.Get("next"))
	u, ok := s.checkPassword(username, password)
	if !ok {
		s.renderLogin(w, r, http.StatusUnauthorized, loginView{Next: next, Username: username, Error: true})
		return
	}
	http.SetCookie(w, sessionCookie(s.signer.sign(u.Username, u.PasswordHash, cfg.SessionTTL), cfg.SessionTTL, cfg.SecureCookie))
	w.Header().Set("Location", next)
	w.WriteHeader(http.StatusSeeOther)
}

func (s *server) handleLogout(w http.ResponseWriter, r *http.Request) {
	secure := false
	if cfg := s.config(); cfg != nil {
		secure = cfg.SecureCookie
	}
	http.SetCookie(w, clearCookie(secure))
	w.Header().Set("Location", "/")
	w.WriteHeader(http.StatusSeeOther)
}
