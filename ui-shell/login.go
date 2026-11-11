package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
)

//go:embed web/login.html
var loginHTML string

// loginJS is the chooser's script, inlined in the page and allowed by its
// hash in the CSP. It only sends a user who is signed in already on: the
// choices are in the page.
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

const (
	coreTimeout = 2 * time.Second
	maxMeBytes  = 1 << 20
)

// loginIcon is a sprite icon's name; a provider naming another gets key.
var loginIcon = regexp.MustCompile(`^[a-z-]{1,32}$`)

type loginData struct {
	Title   string
	Script  template.JS
	Logins  []loginOption
	Problem string // why there is nothing to choose
	Retry   string // with Problem: the page again, when trying again may help
}

// loginOption is one entry of the list: a way to sign in, or the "or" that
// sets guest access apart.
type loginOption struct {
	Label, Href, Icon, Class string
	Or                       bool
}

// coreLogin is a way to sign in, as /_kigumi/me lists it.
type coreLogin struct {
	Label     string `json:"label"`
	Icon      string `json:"icon"`
	Anonymous bool   `json:"anonymous"`
	Href      string `json:"href"`
}

// renderLogin serves the login chooser at <mount>/login: a bare shell page
// with a link per way to sign in, from core's /_kigumi/me, drawn here so the
// page shows whole at once. With a single way, it redirects there. Core
// sends users here when more than one auth provider has a login page.
func (s *server) renderLogin(w http.ResponseWriter, r *http.Request) {
	next := safeNext(r.URL.Query().Get("next"))
	data := loginData{Title: s.title(), Script: template.JS(loginJS)}
	code := http.StatusOK
	logins, err := s.logins(r.Context())
	switch {
	case err != nil:
		slog.WarnContext(r.Context(), "cannot list the ways to sign in", "err", err)
		code = http.StatusServiceUnavailable
		data.Problem = "Sign-in is unavailable right now."
		data.Retry = mountPrefix(r) + "/login?next=" + url.QueryEscape(next)
	case len(logins) == 0:
		data.Problem = "No sign-in methods are configured."
	case len(logins) == 1:
		http.Redirect(w, r, withNext(logins[0].Href, next), http.StatusFound)
		return
	default:
		data.Logins = loginOptions(logins, next)
	}

	var buf bytes.Buffer
	if err := loginTmpl.Execute(&buf, data); err != nil {
		slog.ErrorContext(r.Context(), "render", "page", "login", "err", err)
		writeError(w, http.StatusInternalServerError, "internal", "cannot render the page")
		return
	}
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Frame-Options", "DENY")
	h.Set("Content-Security-Policy", loginCSP)
	w.WriteHeader(code)
	if r.Method != http.MethodHead {
		w.Write(buf.Bytes())
	}
}

// loginOptions lists the ways in: the first stands out, and guest access
// comes last, set apart.
func loginOptions(logins []coreLogin, next string) []loginOption {
	var members, guests []coreLogin
	for _, l := range logins {
		if l.Anonymous {
			guests = append(guests, l)
		} else {
			members = append(members, l)
		}
	}
	option := func(l coreLogin, class string) loginOption {
		icon := l.Icon
		if !loginIcon.MatchString(icon) {
			icon = "key"
		}
		return loginOption{Label: l.Label, Href: withNext(l.Href, next), Icon: icon, Class: class}
	}
	var out []loginOption
	for i, l := range members {
		class := ""
		if i == 0 {
			class = "first"
		}
		out = append(out, option(l, class))
	}
	if len(members) > 0 && len(guests) > 0 {
		out = append(out, loginOption{Or: true})
	}
	for _, l := range guests {
		class := ""
		if len(members) > 0 {
			class = "guest"
		}
		out = append(out, option(l, class))
	}
	return out
}

// logins asks core for the ways to sign in: /_kigumi/me, as nobody, so no
// one's cookies or tokens are sent. Entries without a same-site href or a
// label are left out.
func (s *server) logins(ctx context.Context) ([]coreLogin, error) {
	if s.core == "" {
		return nil, errors.New("KIGUMI_CORE is not set")
	}
	ctx, cancel := context.WithTimeout(ctx, coreTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.core+"/_kigumi/me", nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	resp, err := s.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("/_kigumi/me: status %d", resp.StatusCode)
	}
	var me struct {
		Logins []coreLogin `json:"logins"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxMeBytes)).Decode(&me); err != nil {
		return nil, fmt.Errorf("/_kigumi/me: %w", err)
	}
	out := []coreLogin{}
	for _, l := range me.Logins {
		if isLocalPath(l.Href) && strings.TrimSpace(l.Label) != "" {
			out = append(out, l)
		}
	}
	return out, nil
}

// isLocalPath reports whether p is a same-site absolute path: no scheme, no
// "//host" or "/\host", and no ASCII control characters or spaces after the
// first slash. The same rule as isPath in login.js and shell.js.
func isLocalPath(p string) bool {
	if len(p) < 1 || p[0] != '/' {
		return false
	}
	if len(p) > 1 && (p[1] == '/' || p[1] == '\\' || p[1] <= 0x20) {
		return false
	}
	return !strings.ContainsFunc(p, func(r rune) bool { return r < 0x20 || r == 0x7f })
}

// safeNext is where to go after signing in: next when it is a same-site
// path, else /.
func safeNext(next string) string {
	if isLocalPath(next) {
		return next
	}
	return "/"
}

// withNext adds next to a login href.
func withNext(href, next string) string {
	sep := "?"
	if strings.Contains(href, "?") {
		sep = "&"
	}
	return href + sep + "next=" + url.QueryEscape(next)
}
