package main

import (
	"context"
	"crypto/sha256"
	_ "embed"
	"errors"
	"fmt"
	"html/template"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/core"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/shortlived"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/timezone"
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

// signInUnavailable is for what is no fault of the person signing in.
const signInUnavailable = "Sign-in is unavailable right now. Try again in a moment."

// renderError shows a friendly error page in the bare shell. Only fixed
// messages and well-formed error codes reach the page; details go to the log.
func renderError(w http.ResponseWriter, r *http.Request, code int, message, errCode string) {
	retry := mountPrefix(r) + "/login"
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
// openapiDoc documents the plugin's own API; the manifest points core at it
// (api.openapi).
//
//go:embed openapi.yml
var openapiDoc []byte

func (s *server) serveUI(w http.ResponseWriter, r *http.Request) {
	prefix := mountPrefix(r)
	if api, ok := strings.CutPrefix(r.URL.Path, "/api"+prefix); ok {
		switch user, isSubject := strings.CutPrefix(api, "/subjects/"); {
		case api == "/openapi.yml" && (r.Method == http.MethodGet || r.Method == http.MethodHead):
			w.Header().Set("Content-Type", "application/yaml")
			w.Write(openapiDoc)
		case isSubject:
			s.handleRelease(w, r, user)
		default:
			writeAPIError(w, http.StatusNotFound, "not_found", "no such API")
		}
		return
	}
	rest, ok := strings.CutPrefix(r.URL.Path, prefix)
	// GET only, not HEAD: each request starts or finishes a sign-in.
	get := r.Method == http.MethodGet
	switch {
	case ok && rest == "/login" && get:
		s.handleLogin(w, r)
	case ok && rest == "/callback" && get:
		s.handleCallback(w, r)
	case ok && rest == "/backchannel-logout" && r.Method == http.MethodPost:
		s.handleBackchannelLogout(w, r)
	case ok && (rest == "/login" || rest == "/callback"):
		w.Header().Set("Allow", http.MethodGet)
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	case ok && rest == "/backchannel-logout":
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

// startLogin sends the browser to core to start a sign-in, which comes back
// to <mount>/login with core's login id; next is where to go once signed in.
func (s *server) startLogin(w http.ResponseWriter, next string) {
	w.Header().Set("Cache-Control", "no-store")
	redirect(w, "/_kigumi/login?provider="+url.QueryEscape(s.name)+"&next="+url.QueryEscape(safeNext(next)), http.StatusSeeOther)
}

// handleLogin starts the authorization code flow for core's login id: it
// remembers a fresh state, nonce and PKCE verifier with it, and sends the
// browser to the provider. Reached without one, it sends the browser to
// core to start a sign-in.
func (s *server) handleLogin(w http.ResponseWriter, r *http.Request) {
	cfg, idp := s.current()
	if cfg == nil {
		http.Error(w, "not configured", http.StatusServiceUnavailable)
		return
	}
	login := r.URL.Query().Get("login")
	if login == "" || len(login) > 256 {
		s.startLogin(w, r.URL.Query().Get("next"))
		return
	}
	if err := s.keyErr(cfg); err != nil {
		slog.WarnContext(r.Context(), "oidc login refused", "err", err)
		renderError(w, r, http.StatusServiceUnavailable, signInUnavailable, "")
		return
	}
	m, err := idp.metadata(r.Context())
	if err != nil {
		slog.ErrorContext(r.Context(), "oidc login: discovery failed", "err", err)
		renderError(w, r, http.StatusServiceUnavailable, "The sign-in provider is unreachable. Try again in a moment.", "")
		return
	}
	f := flow{Login: login, Verifier: randomToken(32), Nonce: randomToken(32), RedirectURI: s.redirectURI(r, cfg), Created: s.now(), Reauth: r.URL.Query().Get("reauth") == "1"}
	state, err := s.flows.put(r.Context(), f)
	if err != nil {
		slog.WarnContext(r.Context(), "oidc login refused", "err", err)
		msg := signInUnavailable
		if errors.Is(err, shortlived.ErrFull) {
			msg = "Too many sign-ins are in progress. Try again in a moment."
		}
		renderError(w, r, http.StatusServiceUnavailable, msg, "")
		return
	}
	challenge := sha256.Sum256([]byte(f.Verifier))
	authURL, err := url.Parse(m.AuthorizationEndpoint)
	if err != nil {
		renderError(w, r, http.StatusServiceUnavailable, "The sign-in provider is misconfigured.", "")
		return
	}
	q := authURL.Query()
	for k, v := range map[string]string{
		"response_type":         "code",
		"client_id":             cfg.ClientID,
		"redirect_uri":          f.RedirectURI,
		"scope":                 strings.Join(cfg.Scopes, " "),
		"state":                 state,
		"nonce":                 f.Nonce,
		"code_challenge":        b64.EncodeToString(challenge[:]),
		"code_challenge_method": "S256",
	} {
		q.Set(k, v)
	}
	if f.Reauth {
		// Ask the user to prove again who they are, even with a sign-in at
		// the provider in force; auth_time then says when they did.
		q.Set("prompt", "login")
		q.Set("max_age", "0")
		// Core's hint of who it is, so the provider can fill their
		// account in; the ID token still says who signed in.
		if hint := r.URL.Query().Get("loginHint"); hint != "" {
			q.Set("login_hint", hint)
		}
	}
	authURL.RawQuery = q.Encode()
	w.Header().Set("Cache-Control", "no-store")
	redirect(w, authURL.String(), http.StatusFound)
}

// handleCallback finishes the flow: it takes the sign-in of state, redeems
// the code with the PKCE verifier, verifies the ID token and hands the user
// to core, which starts the session in the browser that started the
// sign-in only.
func (s *server) handleCallback(w http.ResponseWriter, r *http.Request) {
	cfg, idp := s.current()
	if cfg == nil {
		http.Error(w, "not configured", http.StatusServiceUnavailable)
		return
	}
	// Each way out says its result; what says none could not save the
	// sign-in.
	result := "internal"
	defer func() { s.callbacks.WithLabelValues(result).Inc() }()
	q := r.URL.Query()
	// Before the state is taken, so that loading the page again can finish
	// the sign-in at a replica that has the key.
	err := s.keyErr(cfg)
	var f flow
	var ok bool
	if err == nil {
		f, ok, err = s.flows.take(r.Context(), q.Get("state"))
	}
	if err != nil {
		slog.ErrorContext(r.Context(), "cannot finish a sign-in", "err", err)
		result = "store_unavailable"
		renderError(w, r, http.StatusServiceUnavailable, signInUnavailable, "")
		return
	}
	if !ok {
		if e := q.Get("error"); e != "" {
			slog.WarnContext(r.Context(), "oidc callback: provider error without a matching sign-in", "error", safeCode(e))
		} else {
			slog.WarnContext(r.Context(), "oidc callback: unknown or expired state")
		}
		result = "state_invalid"
		renderError(w, r, http.StatusBadRequest, "This sign-in has expired or was started elsewhere. Please start again.", "")
		return
	}
	if e := q.Get("error"); e != "" {
		desc := q.Get("error_description")
		if utf8.RuneCountInString(desc) > 200 {
			desc = string([]rune(desc)[:200])
		}
		slog.WarnContext(r.Context(), "oidc callback: provider returned an error", "error", safeCode(e), "description", desc)
		msg := "The sign-in provider could not sign you in."
		result = "idp_error"
		if e == "access_denied" {
			msg, result = "Sign-in was cancelled or refused at the sign-in provider.", "denied"
		}
		renderError(w, r, http.StatusUnauthorized, msg, e)
		return
	}
	code := q.Get("code")
	if code == "" {
		result = "idp_error"
		renderError(w, r, http.StatusBadRequest, "The sign-in provider sent no authorization code.", "")
		return
	}
	m, err := idp.metadata(r.Context())
	if err != nil {
		slog.ErrorContext(r.Context(), "oidc callback: discovery failed", "err", err)
		result = "idp_unreachable"
		renderError(w, r, http.StatusServiceUnavailable, "The sign-in provider is unreachable. Try again in a moment.", "")
		return
	}
	tr, err := idp.exchange(r.Context(), m, cfg, code, f.RedirectURI, f.Verifier)
	raw := tr.IDToken
	if err != nil {
		slog.WarnContext(r.Context(), "oidc callback: code exchange failed", "err", err)
		result = "exchange_failed"
		renderError(w, r, http.StatusServiceUnavailable, "The sign-in provider did not accept the sign-in.", "")
		return
	}
	claims, err := idp.verifyIDToken(r.Context(), m, cfg.ClientID, raw, f.Nonce)
	if err != nil {
		slog.WarnContext(r.Context(), "oidc callback: ID token rejected", "err", err)
		result = "token_invalid"
		renderError(w, r, http.StatusUnauthorized, "The sign-in provider's answer could not be verified.", "")
		return
	}
	if ok, rule := cfg.admit(claims); !ok {
		slog.WarnContext(r.Context(), "oidc callback: account not allowed to sign in", "rule", rule)
		result = "not_admitted"
		renderError(w, r, http.StatusForbidden, "Your account isn't allowed to sign in here. Ask an administrator for access.", "")
		return
	}
	authTime, hasAuthTime := claims.time("auth_time")
	switch {
	case f.Reauth && hasAuthTime && authTime.Before(f.Created.Add(-clockSkew)):
		slog.WarnContext(r.Context(), "oidc callback: asked to sign in again, the provider answered with an earlier sign-in", "authTime", authTime)
		result = "reauth_refused"
		renderError(w, r, http.StatusForbidden, "The sign-in provider did not ask you to sign in again, so kigumi cannot confirm it's you. Sign out, then sign in again.", "")
		return
	case f.Reauth && !hasAuthTime:
		// Without auth_time, the provider is trusted to have honoured
		// prompt=login, as the standard asks.
		authTime, hasAuthTime = s.now(), true
	}
	user := cfg.username(claims)
	if user == "" {
		slog.WarnContext(r.Context(), "oidc callback: unusable username claim", "claim", cfg.UsernameClaim, "present", claims.str(cfg.UsernameClaim) != "")
		result = "no_username"
		renderError(w, r, http.StatusForbidden, "Your account has no user name that kigumi can use ("+cfg.UsernameClaim+"). Ask an administrator.", "")
		return
	}
	switch ok, err := s.subjects.bind(r.Context(), user, claims.str("sub")); {
	case err != nil:
		slog.ErrorContext(r.Context(), "cannot save user names", "err", err)
		result = "store_unavailable"
		renderError(w, r, http.StatusServiceUnavailable, signInUnavailable, "")
		return
	case !ok:
		slog.WarnContext(r.Context(), "oidc callback: another account at the provider has this user name; release it if it should have it", "user", user)
		result = "subject_conflict"
		renderError(w, r, http.StatusForbidden, "Your user name ("+user+") belongs to another account at the sign-in provider. Ask an administrator.", "")
		return
	}
	si := signin{
		User:     user,
		Name:     clean(claims.str("name")),
		Email:    clean(claims.str("email")),
		Timezone: zoneinfo(claims),
		Subject:  claims.str("sub"),
		SID:      claims.str("sid"),
		IDToken:  raw,
		Expires:  s.now().Add(cfg.SessionTTL),
	}
	si.Groups, si.IdPGroups = cfg.groupsOf(r.Context(), claims)
	handle, err := s.signins.create(r.Context(), si)
	if err != nil {
		slog.ErrorContext(r.Context(), "cannot save sign-in", "err", err)
		result = "store_unavailable"
		renderError(w, r, http.StatusServiceUnavailable, signInUnavailable, "")
		return
	}
	if !hasAuthTime {
		authTime = time.Time{}
	}
	to, err := s.handOver(r.Context(), f.Login, handle, si, authTime)
	if err != nil {
		if _, _, err := s.signins.remove(context.WithoutCancel(r.Context()), handle); err != nil {
			slog.WarnContext(r.Context(), "cannot drop a sign-in core did not take; it ends by itself", "err", err)
		}
	}
	switch {
	case errors.Is(err, errLoginGone):
		// The sign-in expired at core while the user was at the provider.
		result = "login_expired"
		s.startLogin(w, "/")
		return
	case errors.Is(err, errCoreBusy):
		// Core cannot take sign-ins yet, such as while it cannot tell
		// which groups the user is in; it started no session.
		slog.WarnContext(r.Context(), "core cannot take the sign-in yet", "user", user, "err", err)
		result = "core_unavailable"
		renderError(w, r, http.StatusServiceUnavailable, "Sign-in is briefly unavailable. Try again shortly.", "")
		return
	case err != nil:
		slog.ErrorContext(r.Context(), "cannot hand the sign-in to core", "user", user, "err", err)
		result = "core_unavailable"
		renderError(w, r, http.StatusServiceUnavailable, signInUnavailable, "")
		return
	}
	if cfg.Lookup {
		s.keepGrant(r.Context(), user, si, tr.RefreshToken)
	}
	slog.InfoContext(r.Context(), "signed in", "user", user)
	w.Header().Set("Cache-Control", "no-store")
	result = "success"
	redirect(w, to, http.StatusSeeOther)
}

// errLoginGone is core no longer having the sign-in: it expired, or was
// started by an older core.
var errLoginGone = errors.New("core has no such sign-in")

// errCoreBusy is core's 503: it cannot take the sign-in now, such as
// catalog_unavailable, and started no session.
var errCoreBusy = errors.New("core cannot take sign-ins now")

// handOver gives core the user signed in for login and returns where to
// send the browser. The session lasts sessionTTL at most, and handle names
// the sign-in when core asks about it. authTime, when not zero, is when
// the user proved who they are at the provider (auth_time); core takes the
// sign-in itself otherwise.
func (s *server) handOver(ctx context.Context, login, handle string, si signin, authTime time.Time) (string, error) {
	var out struct {
		Redirect string `json:"redirect"`
	}
	ticket := map[string]any{
		"login":      login,
		"identity":   identity{Sub: si.User, Name: si.Name, Email: si.Email, Timezone: si.Timezone, Groups: si.Groups, IdPGroups: si.IdPGroups, IdPSubject: idpSubject(si.Subject)},
		"externalId": handle,
		"notAfter":   si.Expires.UTC().Format(time.RFC3339),
	}
	if !authTime.IsZero() {
		ticket["authTime"] = authTime.UTC().Format(time.RFC3339)
	}
	code, err := s.callCore(ctx, "/_kigumi/login/tickets", ticket, &out)
	switch {
	case err != nil:
		return "", err
	case code == http.StatusNotFound:
		return "", errLoginGone
	case code == http.StatusServiceUnavailable:
		return "", fmt.Errorf("%w: core answered HTTP %d", errCoreBusy, code)
	case code != http.StatusCreated:
		return "", fmt.Errorf("core answered HTTP %d", code)
	case out.Redirect == "" || safeNext(out.Redirect) != out.Redirect:
		return "", errors.New("core answered no redirect")
	}
	return out.Redirect, nil
}

// callCore posts body to core at path with the plugin token and decodes a
// JSON answer into out, returning the status.
func (s *server) callCore(ctx context.Context, path string, body, out any) (int, error) {
	if s.core == "" {
		return 0, errors.New("KIGUMI_CORE is not set")
	}
	ans, err := (&core.Client{URL: s.core, Token: s.coreToken, HTTP: s.coreClient}).Do(ctx, core.Request{Method: http.MethodPost, Path: path, Body: body, MaxAnswer: maxBodyBytes})
	if err != nil {
		return 0, err
	}
	if ans.OK() && out != nil && ans.Decode(out) != nil {
		return ans.Status, errors.New("core answered no JSON")
	}
	return ans.Status, nil
}

// clean drops control characters and caps a profile claim at 256 characters.
// zoneinfo is the provider's zoneinfo claim when it is an IANA zone, such
// as Europe/Berlin; "" otherwise, so kigumi.yml's zone applies.
func zoneinfo(c *idClaims) string {
	z := c.str("zoneinfo")
	if timezone.Load(z, nil) == nil {
		return ""
	}
	return z
}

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

// handleBackchannelLogout serves OpenID Connect Back-Channel Logout 1.0:
// the provider posts a logout token when a user signs out there, and the
// sign-ins it names end here and in core. Each token is accepted once.
func (s *server) handleBackchannelLogout(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	cfg, idp := s.current()
	if cfg == nil {
		http.Error(w, "not configured", http.StatusServiceUnavailable)
		return
	}
	fail := func(msg string, err error) {
		slog.WarnContext(r.Context(), "back-channel logout refused", "err", err)
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_request", "error_description": msg})
	}
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	if err := r.ParseForm(); err != nil {
		fail("want a form with logout_token", err)
		return
	}
	token := r.PostForm.Get("logout_token")
	if token == "" {
		fail("want a form with logout_token", errors.New("no logout_token"))
		return
	}
	m, err := idp.metadata(r.Context())
	if err != nil {
		slog.ErrorContext(r.Context(), "back-channel logout: discovery failed", "err", err)
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "temporarily_unavailable"})
		return
	}
	c, err := idp.verifyLogoutToken(r.Context(), m, cfg.ClientID, token)
	if err != nil {
		fail("the logout token is not valid", err)
		return
	}
	later := func(err error) { // the provider may send it again
		slog.ErrorContext(r.Context(), "back-channel logout: cannot end the sign-ins", "err", err)
		w.Header().Set("Retry-After", "5")
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "temporarily_unavailable"})
	}
	switch err := s.seen.start(r.Context(), c.Jti); {
	case errors.Is(err, errLogoutUsed):
		fail("the logout token was used already", err)
		return
	case err != nil:
		later(err)
		return
	}
	handles, err := s.signins.removeMatching(r.Context(), c.Sub, c.Sid)
	if err != nil {
		s.seen.forget(r.Context(), c.Jti)
		later(err)
		return
	}
	// Some longer than this replica takes the token: another's clock may
	// be behind.
	if err := s.seen.done(r.Context(), c.Jti, c.until.Sub(s.now())+clockSkew); err != nil {
		slog.WarnContext(r.Context(), "back-channel logout: cannot note that a logout token was used", "err", err)
	}
	ended := 0
	for _, h := range handles {
		var out struct {
			Ended int `json:"ended"`
		}
		ctx, cancel := context.WithTimeout(r.Context(), coreTimeout)
		code, err := s.callCore(ctx, "/_kigumi/sessions/end", map[string]string{"externalId": h}, &out)
		cancel()
		if err == nil && code != http.StatusOK {
			err = fmt.Errorf("core answered HTTP %d", code)
		}
		if err != nil {
			// The sign-in is gone here, so core's next session check ends it.
			slog.WarnContext(r.Context(), "back-channel logout: cannot tell core; the session ends at its next check", "err", err)
			continue
		}
		ended += out.Ended
	}
	slog.InfoContext(r.Context(), "signed out by the provider", "signins", len(handles), "sessions", ended)
	w.WriteHeader(http.StatusOK)
}
