package main

import (
	"context"
	"errors"
	"fmt"
	"html/template"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/core"
)

const defaultPrefix = "/auth"

var loginTmpl = template.Must(template.New("login").Parse(`<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>Sign in</title>
<link rel="stylesheet" href="/_kigumi/ui/kit.css">
<script type="module" blocking="render" src="/_kigumi/ui/shell.js"></script>
</head>
<body>
<kigumi-shell bare>
<form class="k-form k-signin" method="post" action="{{.Action}}">
{{if .Reauth}}<div><h1>Confirm it's you</h1>
<p class="k-muted">Enter your password again to go on</p></div>
{{else}}<div><h1>Sign in to <span data-k-title>kigumi</span></h1>
<p class="k-muted">Enter your username and password</p></div>{{end}}
{{if .Error}}<p class="k-error" role="alert">invalid username or password</p>{{end}}
{{if .Unavailable}}<p class="k-error" role="alert">Sign-in is unavailable right now. Try again shortly.</p>{{end}}
<label>Username
<input id="username" name="username" value="{{.Username}}" autocomplete="username"{{if not .Username}} autofocus{{end}} required></label>
<label>Password
<input id="password" name="password" type="password" autocomplete="current-password"{{if .Username}} autofocus{{end}} required></label>
<input type="hidden" name="login" value="{{.Login}}">
{{if .Reauth}}<input type="hidden" name="reauth" value="1">{{end}}
<button type="submit">{{if .Reauth}}Confirm{{else}}Sign in{{end}}</button>
<a data-k-logins hidden>Other ways to sign in</a>
</form>
</kigumi-shell>
</body>
</html>
`))

type loginView struct {
	Action      string
	Login       string // core's id for the sign-in
	Reauth      bool   // core asks the user to prove again who they are
	Username    string
	Error       bool
	Unavailable bool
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
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Frame-Options", "DENY")
	h.Set("Content-Security-Policy", "default-src 'none'; style-src 'self' 'unsafe-inline'; script-src 'self'; img-src 'self' data:; font-src 'self'; connect-src 'self'; form-action 'self'; frame-ancestors 'none'")
	w.WriteHeader(code)
	loginTmpl.Execute(w, v)
}

// serveUI routes UI requests by their path relative to the mount, so the
// plugin works under any mount; core forwards paths unchanged. Signing out
// is core's (/_kigumi/logout), which keeps the sessions.
func (s *server) serveUI(w http.ResponseWriter, r *http.Request) {
	rest, ok := strings.CutPrefix(r.URL.Path, mountPrefix(r))
	switch {
	case !ok || rest != "/login":
		http.NotFound(w, r)
	case r.Method == http.MethodGet:
		s.handleLoginForm(w, r)
	case r.Method == http.MethodPost:
		s.handleLoginSubmit(w, r)
	default:
		w.Header().Set("Allow", "GET, POST")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

// startLogin sends the browser to core to start a sign-in, which comes back
// to the form with core's login id; next is where to go once signed in.
func (s *server) startLogin(w http.ResponseWriter, r *http.Request, next string) {
	w.Header().Set("Cache-Control", "no-store")
	http.Redirect(w, r, "/_kigumi/login?provider="+url.QueryEscape(s.name)+"&next="+url.QueryEscape(safeNext(next)), http.StatusSeeOther)
}

func (s *server) handleLoginForm(w http.ResponseWriter, r *http.Request) {
	if s.config() == nil {
		http.Error(w, "not configured", http.StatusServiceUnavailable)
		return
	}
	login := r.URL.Query().Get("login")
	if login == "" {
		s.startLogin(w, r, r.URL.Query().Get("next"))
		return
	}
	v := loginView{Login: login, Reauth: r.URL.Query().Get("reauth") == "1"}
	if v.Reauth {
		// Core's hint of who is proving again who they are: filled in, so
		// they only type their password. Only a hint; the form checks
		// whatever is sent.
		v.Username = r.URL.Query().Get("loginHint")
	}
	s.renderLogin(w, r, http.StatusOK, v)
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
	username, password, login := r.PostForm.Get("username"), r.PostForm.Get("password"), r.PostForm.Get("login")
	reauth := r.PostForm.Get("reauth") == "1"
	if login == "" {
		s.startLogin(w, r, "/")
		return
	}
	// Core sets X-Forwarded-For to the client it found, whatever the
	// browser sent; only core reaches this plugin (its bearer token).
	u, err := s.checkPassword(r.Context(), username, password, r.Header.Get("X-Forwarded-For"))
	if err != nil {
		slog.WarnContext(r.Context(), "the users can't be read", "err", err)
		s.renderLogin(w, r, http.StatusServiceUnavailable, loginView{Login: login, Reauth: reauth, Username: username, Unavailable: true})
		return
	}
	if u == nil {
		slog.WarnContext(r.Context(), "sign-in failed", "user", logName(username))
		s.renderLogin(w, r, http.StatusUnauthorized, loginView{Login: login, Reauth: reauth, Username: username, Error: true})
		return
	}
	redirect, err := s.handOver(r.Context(), login, u, cfg)
	switch {
	case errors.Is(err, errLoginGone):
		// The sign-in expired while the form was open: start again.
		s.startLogin(w, r, "/")
		return
	case errors.Is(err, errCoreBusy):
		// Core cannot take the sign-in yet, such as while it cannot tell
		// which groups the user is in; the sign-in stays open for a retry.
		slog.WarnContext(r.Context(), "core cannot take the sign-in yet", "user", u.Username, "err", err)
		s.renderLogin(w, r, http.StatusServiceUnavailable, loginView{Login: login, Reauth: reauth, Username: username, Unavailable: true})
		return
	case err != nil:
		slog.ErrorContext(r.Context(), "cannot hand the sign-in to core", "user", u.Username, "err", err)
		s.renderLogin(w, r, http.StatusServiceUnavailable, loginView{Login: login, Reauth: reauth, Username: username, Unavailable: true})
		return
	}
	slog.InfoContext(r.Context(), "signed in", "user", u.Username)
	w.Header().Set("Location", redirect)
	w.WriteHeader(http.StatusSeeOther)
}

// errLoginGone is core's answer for a sign-in it no longer has.
var errLoginGone = errors.New("the sign-in expired")

// errCoreBusy is core's 503: it cannot take the sign-in now, such as
// catalog_unavailable, and started no session.
var errCoreBusy = errors.New("core cannot take sign-ins now")

// handOver tells core that u signed in for its sign-in login, and returns
// where to send the browser, where core starts the session, signed in now:
// the form always asks for the password, so a sign-in to confirm it's the
// user (reauth) needs nothing more. The password's
// fingerprint goes along, so that core's session checks end the session
// when the password changes.
func (s *server) handOver(ctx context.Context, login string, u *User, cfg *config) (string, error) {
	if s.core == "" {
		return "", errors.New("KIGUMI_CORE is not set")
	}
	fp, err := s.store.fingerprintOf(ctx, u)
	if err != nil {
		return "", err
	}
	ans, err := (&core.Client{URL: s.core, Token: s.coreToken, HTTP: s.client}).Do(ctx, core.Request{Method: http.MethodPost, Path: "/_kigumi/login/tickets", MaxAnswer: maxBodyBytes, Body: map[string]any{
		"login":      login,
		"identity":   identity{Sub: u.Username, Groups: u.Groups},
		"externalId": fp,
		"notAfter":   time.Now().Add(cfg.SessionTTL).UTC().Format(time.RFC3339),
	}})
	if err != nil {
		return "", err
	}
	var out struct {
		Redirect string `json:"redirect"`
	}
	switch {
	case ans.Status == http.StatusNotFound:
		return "", errLoginGone
	case ans.Status == http.StatusServiceUnavailable:
		return "", fmt.Errorf("%w: core answered %d", errCoreBusy, ans.Status)
	case ans.Status != http.StatusCreated:
		return "", fmt.Errorf("core answered %d", ans.Status)
	case ans.Decode(&out) != nil || safeNext(out.Redirect) != out.Redirect:
		return "", errors.New("core answered no redirect")
	}
	return out.Redirect, nil
}
