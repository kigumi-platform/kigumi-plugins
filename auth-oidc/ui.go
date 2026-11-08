package main

import (
	"crypto/sha256"
	"crypto/subtle"
	"html/template"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"unicode/utf8"
)

var errorTmpl = template.Must(template.New("error").Parse(`<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>Sign-in failed</title>
<link rel="stylesheet" href="/_kigumi/ui/kit.css">
<script type="module" blocking="render" src="/_kigumi/ui/shell.js"></script>
</head>
<body>
<kigumi-shell bare>
<h1>Sign-in failed</h1>
<p class="k-error" role="alert">{{.Message}}</p>
{{if .Code}}<p class="k-muted">Error code: <code>{{.Code}}</code></p>{{end}}
<p><a href="{{.Retry}}">Try again</a> · <a href="/">Home</a></p>
</kigumi-shell>
</body>
</html>
`))

type errorView struct {
	Message string
	Code    string
	Retry   string
}

// pageCSP is the CSP of this plugin's pages, as on auth-basic's login page.
const pageCSP = "default-src 'none'; style-src 'self' 'unsafe-inline'; script-src 'self'; img-src 'self' data:; font-src 'self'; connect-src 'self'; form-action 'self'; frame-ancestors 'none'"

// safeNext returns next if it is a local absolute path, else "/".
// It must start with "/" and not with "//" or "/\"; control characters are
// rejected too, since browsers strip tabs and newlines from URLs. Copied from
// auth-basic; plugins share no code.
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

// mountPrefix returns the plugin mount from X-Forwarded-Prefix, falling back to /oidc.
func mountPrefix(r *http.Request) string {
	p := strings.TrimRight(r.Header.Get("X-Forwarded-Prefix"), "/")
	if p == "" || safeNext(p) != p || strings.ContainsAny(p, `\?#"'<>`) {
		return defaultPrefix
	}
	return p
}

var codeRE = regexp.MustCompile(`^[a-z0-9_.-]{1,64}$`)

// safeCode returns an OAuth error code fit to show or log, or "".
func safeCode(c string) string {
	if codeRE.MatchString(c) {
		return c
	}
	return ""
}

// renderError shows a friendly error page in the bare shell. Only fixed
// messages and well-formed error codes reach the page; details go to the log.
func renderError(w http.ResponseWriter, r *http.Request, code int, message, errCode, next string) {
	retry := mountPrefix(r) + "/login?next=" + url.QueryEscape(safeNext(next))
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Frame-Options", "DENY")
	h.Set("Content-Security-Policy", pageCSP)
	w.WriteHeader(code)
	errorTmpl.Execute(w, errorView{Message: message, Code: safeCode(errCode), Retry: retry})
}

// redirect sends the browser to loc as given (http.Redirect would clean
// the path).
func redirect(w http.ResponseWriter, loc string, code int) {
	w.Header().Set("Location", loc)
	w.WriteHeader(code)
}

// serveUI routes requests by their path relative to the mount, so the plugin
// works under any mount; core forwards paths unchanged.
func (s *server) serveUI(w http.ResponseWriter, r *http.Request) {
	rest, ok := strings.CutPrefix(r.URL.Path, mountPrefix(r))
	// GET only, not HEAD: each request starts or finishes a sign-in.
	get := r.Method == http.MethodGet
	switch {
	case ok && rest == "/login" && get:
		s.handleLogin(w, r)
	case ok && rest == "/callback" && get:
		s.handleCallback(w, r)
	case ok && rest == "/logout" && r.Method == http.MethodPost:
		s.handleLogout(w, r)
	case ok && (rest == "/login" || rest == "/callback"):
		w.Header().Set("Allow", http.MethodGet)
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	case ok && rest == "/logout":
		w.Header().Set("Allow", http.MethodPost)
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	default:
		http.NotFound(w, r)
	}
}

// redirectURI is where the provider sends the browser back: redirectURL, or
// KIGUMI_BASE_URL + mount + /callback.
func (s *server) redirectURI(r *http.Request, cfg *config) string {
	if cfg.RedirectURL != "" {
		return cfg.RedirectURL
	}
	return s.baseURL + mountPrefix(r) + "/callback"
}

// handleLogin starts the authorization code flow: it remembers a fresh
// state, nonce and PKCE verifier, ties them to this browser with the flow
// cookie, and sends the browser to the provider.
func (s *server) handleLogin(w http.ResponseWriter, r *http.Request) {
	cfg, idp := s.current()
	if cfg == nil {
		http.Error(w, "not configured", http.StatusServiceUnavailable)
		return
	}
	next := safeNext(r.URL.Query().Get("next"))
	if c, err := r.Cookie(sessionCookieName); err == nil {
		if _, ok := s.sessions.get(c.Value, cfg.SessionTTL); ok {
			w.Header().Set("Cache-Control", "no-store")
			redirect(w, next, http.StatusSeeOther)
			return
		}
	}
	m, err := idp.metadata(r.Context())
	if err != nil {
		slog.ErrorContext(r.Context(), "oidc login: discovery failed", "err", err)
		renderError(w, r, http.StatusBadGateway, "The sign-in provider cannot be reached. Try again in a moment.", "", next)
		return
	}
	f := flow{bind: randomToken(32), verifier: randomToken(32), nonce: randomToken(32), next: next, redirectURI: s.redirectURI(r, cfg)}
	state, err := s.flows.put(f)
	if err != nil {
		slog.WarnContext(r.Context(), "oidc login refused", "err", err)
		renderError(w, r, http.StatusServiceUnavailable, "Too many sign-ins are in progress. Try again in a moment.", "", next)
		return
	}
	challenge := sha256.Sum256([]byte(f.verifier))
	authURL, err := url.Parse(m.AuthorizationEndpoint)
	if err != nil {
		renderError(w, r, http.StatusBadGateway, "The sign-in provider is misconfigured.", "", next)
		return
	}
	q := authURL.Query()
	for k, v := range map[string]string{
		"response_type":         "code",
		"client_id":             cfg.ClientID,
		"redirect_uri":          f.redirectURI,
		"scope":                 strings.Join(cfg.Scopes, " "),
		"state":                 state,
		"nonce":                 f.nonce,
		"code_challenge":        b64.EncodeToString(challenge[:]),
		"code_challenge_method": "S256",
	} {
		q.Set(k, v)
	}
	authURL.RawQuery = q.Encode()
	http.SetCookie(w, cookie(flowCookieName, f.bind, mountPrefix(r), int(flowTTL.Seconds()), cfg.SecureCookie))
	w.Header().Set("Cache-Control", "no-store")
	redirect(w, authURL.String(), http.StatusFound)
}

// usernameRE is what a user name must look like after lowercasing. It never
// contains ":" or "/", so a name from the provider cannot pose as a full
// entity ref such as user:other/alice.
var usernameRE = regexp.MustCompile(`^[a-z0-9._@-]{1,128}$`)

// handleCallback finishes the flow: it checks state against the flow cookie,
// redeems the code with the PKCE verifier, verifies the ID token and starts
// a session.
func (s *server) handleCallback(w http.ResponseWriter, r *http.Request) {
	cfg, idp := s.current()
	if cfg == nil {
		http.Error(w, "not configured", http.StatusServiceUnavailable)
		return
	}
	// The flow cookie is single use, whatever happens next.
	http.SetCookie(w, expired(flowCookieName, mountPrefix(r), cfg.SecureCookie))
	q := r.URL.Query()
	f, ok := s.flows.take(q.Get("state"))
	bind, err := r.Cookie(flowCookieName)
	if !ok || err != nil || subtle.ConstantTimeCompare([]byte(bind.Value), []byte(f.bind)) != 1 {
		if e := q.Get("error"); e != "" {
			slog.WarnContext(r.Context(), "oidc callback: provider error without a matching sign-in", "error", safeCode(e))
		} else {
			slog.WarnContext(r.Context(), "oidc callback: unknown or expired state, or another browser's")
		}
		renderError(w, r, http.StatusBadRequest, "This sign-in has expired or was started elsewhere. Please start again.", "", f.next)
		return
	}
	if e := q.Get("error"); e != "" {
		desc := q.Get("error_description")
		if utf8.RuneCountInString(desc) > 200 {
			desc = string([]rune(desc)[:200])
		}
		slog.WarnContext(r.Context(), "oidc callback: provider returned an error", "error", safeCode(e), "description", desc)
		msg := "The sign-in provider could not sign you in."
		if e == "access_denied" {
			msg = "Sign-in was cancelled or refused at the sign-in provider."
		}
		renderError(w, r, http.StatusUnauthorized, msg, e, f.next)
		return
	}
	code := q.Get("code")
	if code == "" {
		renderError(w, r, http.StatusBadRequest, "The sign-in provider sent no authorization code.", "", f.next)
		return
	}
	m, err := idp.metadata(r.Context())
	if err != nil {
		slog.ErrorContext(r.Context(), "oidc callback: discovery failed", "err", err)
		renderError(w, r, http.StatusBadGateway, "The sign-in provider cannot be reached. Try again in a moment.", "", f.next)
		return
	}
	raw, err := idp.exchange(r.Context(), m, cfg, code, f.redirectURI, f.verifier)
	if err != nil {
		slog.WarnContext(r.Context(), "oidc callback: code exchange failed", "err", err)
		renderError(w, r, http.StatusBadGateway, "The sign-in provider did not accept the sign-in.", "", f.next)
		return
	}
	claims, err := idp.verifyIDToken(r.Context(), m, cfg.ClientID, raw, f.nonce)
	if err != nil {
		slog.WarnContext(r.Context(), "oidc callback: ID token rejected", "err", err)
		renderError(w, r, http.StatusUnauthorized, "The sign-in provider's answer could not be verified.", "", f.next)
		return
	}
	user := strings.ToLower(claims.str(cfg.UsernameClaim))
	if !usernameRE.MatchString(user) {
		slog.WarnContext(r.Context(), "oidc callback: unusable username claim", "claim", cfg.UsernameClaim, "present", claims.str(cfg.UsernameClaim) != "")
		renderError(w, r, http.StatusForbidden, "Your account has no user name that kigumi can use ("+cfg.UsernameClaim+"). Ask an administrator.", "", f.next)
		return
	}
	now := s.now()
	token, err := s.sessions.create(session{
		User:    user,
		Name:    clean(claims.str("name")),
		Email:   clean(claims.str("email")),
		IDToken: raw,
		Created: now,
		Expires: now.Add(cfg.SessionTTL),
	})
	if err != nil {
		slog.ErrorContext(r.Context(), "cannot save session", "err", err)
		renderError(w, r, http.StatusInternalServerError, "The session could not be saved.", "", f.next)
		return
	}
	slog.InfoContext(r.Context(), "signed in", "user", user)
	http.SetCookie(w, cookie(sessionCookieName, token, "/", int(cfg.SessionTTL.Seconds()), cfg.SecureCookie))
	w.Header().Set("Cache-Control", "no-store")
	redirect(w, f.next, http.StatusSeeOther)
}

// clean drops control characters and caps a profile claim at 256 characters.
func clean(s string) string {
	s = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, s)
	if utf8.RuneCountInString(s) > 256 {
		s = string([]rune(s)[:256])
	}
	return s
}

// handleLogout ends the session here and, when the provider announces an
// end_session_endpoint, at the provider too (RP-initiated logout), which
// then returns the browser to postLogoutRedirectURL.
func (s *server) handleLogout(w http.ResponseWriter, r *http.Request) {
	cfg, idp := s.current()
	secure := cfg != nil && cfg.SecureCookie
	var sess session
	var had bool
	if c, err := r.Cookie(sessionCookieName); err == nil && c.Value != "" {
		sess, had = s.sessions.remove(c.Value)
	}
	http.SetCookie(w, expired(sessionCookieName, "/", secure))
	target := "/"
	if had && cfg != nil {
		m := idp.cachedMetadata()
		if m == nil {
			m, _ = idp.metadata(r.Context())
		}
		if m != nil && m.EndSessionEndpoint != "" {
			if u, err := url.Parse(m.EndSessionEndpoint); err == nil {
				q := u.Query()
				q.Set("id_token_hint", sess.IDToken)
				q.Set("client_id", cfg.ClientID)
				post := cfg.PostLogoutRedirectURL
				if post == "" && s.baseURL != "" {
					post = s.baseURL + "/"
				}
				if post != "" {
					q.Set("post_logout_redirect_uri", post)
				}
				u.RawQuery = q.Encode()
				target = u.String()
			}
		}
	}
	if had {
		slog.InfoContext(r.Context(), "signed out", "user", sess.User)
	}
	w.Header().Set("Cache-Control", "no-store")
	redirect(w, target, http.StatusSeeOther)
}
