package main

import (
	"bytes"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

const (
	pluginVersion        = "0.1.0"
	defaultTTL           = 12 * time.Hour
	defaultLabel         = "Sign in with SSO"
	defaultIcon          = "key"
	defaultUsernameClaim = "preferred_username"
	defaultPrefix        = "/oidc"
	maxBodyBytes         = 1 << 20
	maxSecretBytes       = 4 << 10
)

var defaultScopes = []string{"openid", "profile", "email"}

// icons are the names an icon may have: those in the shell's sprite.
var icons = []string{"home", "list", "shield", "users", "user", "settings", "box", "book", "code",
	"database", "git-branch", "rocket", "chart", "key", "lock", "search", "server", "cloud", "file", "layers"}

type config struct {
	Issuer                string
	ClientID              string
	Scopes                []string
	Label                 string
	Icon                  string
	UsernameClaim         string
	RedirectURL           string // "" derives it from KIGUMI_BASE_URL and the mount
	PostLogoutRedirectURL string // "" means KIGUMI_BASE_URL + "/"
	SecureCookie          bool
	SessionTTL            time.Duration

	// clientSecret is read from clientSecretFile. It is never logged and
	// never leaves the plugin except to the token endpoint.
	clientSecret string
}

var scopeRE = regexp.MustCompile(`^[\x21\x23-\x5b\x5d-\x7e]+$`) // RFC 6749 scope-token

// parseConfig validates a config document and reads the client secret file.
// baseURL is KIGUMI_BASE_URL, needed when redirectURL is not set.
func parseConfig(raw []byte, baseURL string) (*config, error) {
	var in struct {
		Issuer                *string  `json:"issuer"`
		ClientID              *string  `json:"clientId"`
		ClientSecretFile      *string  `json:"clientSecretFile"`
		Scopes                []string `json:"scopes"`
		Label                 *string  `json:"label"`
		Icon                  *string  `json:"icon"`
		UsernameClaim         *string  `json:"usernameClaim"`
		RedirectURL           *string  `json:"redirectURL"`
		PostLogoutRedirectURL *string  `json:"postLogoutRedirectURL"`
		SecureCookie          *bool    `json:"secureCookie"`
		SessionTTL            *string  `json:"sessionTTL"`
	}
	if !isJSONObject(raw) {
		return nil, errors.New("invalid config: a JSON object is required")
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		return nil, fmt.Errorf("invalid config: %w", err)
	}
	if dec.More() {
		return nil, errors.New("invalid config: trailing data")
	}
	c := &config{Scopes: defaultScopes, Label: defaultLabel, Icon: defaultIcon, UsernameClaim: defaultUsernameClaim, SessionTTL: defaultTTL}

	if in.Issuer == nil || *in.Issuer == "" {
		return nil, errors.New("invalid config: issuer is required")
	}
	if err := checkEndpoint(*in.Issuer); err != nil {
		return nil, fmt.Errorf("invalid issuer: %w", err)
	}
	if u, _ := url.Parse(*in.Issuer); u.RawQuery != "" {
		return nil, errors.New("invalid issuer: no query allowed")
	}
	c.Issuer = *in.Issuer
	if in.ClientID == nil || *in.ClientID == "" {
		return nil, errors.New("invalid config: clientId is required")
	}
	c.ClientID = *in.ClientID
	if in.Scopes != nil {
		if !slices.Contains(in.Scopes, "openid") {
			return nil, errors.New("invalid scopes: openid is required")
		}
		for _, s := range in.Scopes {
			if !scopeRE.MatchString(s) {
				return nil, fmt.Errorf("invalid scope %q", s)
			}
		}
		c.Scopes = in.Scopes
	}
	if in.Label != nil {
		if n := utf8.RuneCountInString(*in.Label); n < 1 || n > 64 {
			return nil, errors.New("invalid label: want 1 to 64 characters")
		}
		c.Label = *in.Label
	}
	if in.Icon != nil {
		if !slices.Contains(icons, *in.Icon) {
			return nil, errors.New("invalid icon: want a name from the shell's sprite")
		}
		c.Icon = *in.Icon
	}
	if in.UsernameClaim != nil {
		if *in.UsernameClaim == "" {
			return nil, errors.New("invalid usernameClaim: must not be empty")
		}
		c.UsernameClaim = *in.UsernameClaim
	}
	for _, u := range []struct {
		key string
		in  *string
		dst *string
	}{{"redirectURL", in.RedirectURL, &c.RedirectURL}, {"postLogoutRedirectURL", in.PostLogoutRedirectURL, &c.PostLogoutRedirectURL}} {
		if u.in == nil {
			continue
		}
		if p, err := url.Parse(*u.in); err != nil || (p.Scheme != "http" && p.Scheme != "https") || p.Host == "" || p.Fragment != "" {
			return nil, fmt.Errorf("invalid %s %q: want an absolute http or https URL", u.key, *u.in)
		}
		*u.dst = *u.in
	}
	if c.RedirectURL == "" && !validBaseURL(baseURL) {
		return nil, errors.New("invalid config: set redirectURL, or run under core, which sets KIGUMI_BASE_URL")
	}
	if in.SecureCookie != nil {
		c.SecureCookie = *in.SecureCookie
	}
	if in.SessionTTL != nil {
		d, err := time.ParseDuration(*in.SessionTTL)
		if err != nil || d < time.Minute {
			return nil, fmt.Errorf("invalid sessionTTL %q: want a Go duration of at least 1m, such as 12h", *in.SessionTTL)
		}
		c.SessionTTL = d
	}
	// The file last, so a config with a bad value does not touch the disk.
	if in.ClientSecretFile != nil && *in.ClientSecretFile != "" {
		secret, err := readSecret(*in.ClientSecretFile)
		if err != nil {
			return nil, err
		}
		c.clientSecret = secret
	}
	return c, nil
}

// readSecret reads a client secret file, dropping one trailing newline. Errors
// name the file, never its content.
func readSecret(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", fmt.Errorf("invalid clientSecretFile: %w", err)
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, maxSecretBytes+1))
	if err != nil {
		return "", fmt.Errorf("invalid clientSecretFile: %w", err)
	}
	if len(b) > maxSecretBytes {
		return "", fmt.Errorf("invalid clientSecretFile %s: larger than %d bytes", path, maxSecretBytes)
	}
	s := strings.TrimSuffix(strings.TrimSuffix(string(b), "\n"), "\r")
	if s == "" {
		return "", fmt.Errorf("invalid clientSecretFile %s: empty", path)
	}
	return s, nil
}

func validBaseURL(s string) bool {
	u, err := url.Parse(s)
	return err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != ""
}

type server struct {
	token   [sha256.Size]byte // sha256 of the bearer token, compared in constant time
	baseURL string            // KIGUMI_BASE_URL, without a trailing slash
	now     func() time.Time
	// client is used for every call to the provider; tests replace it.
	client   *http.Client
	sessions *sessionStore
	flows    *flowStore
	mux      *http.ServeMux

	mu  sync.RWMutex
	cfg *config   // nil until configured
	idp *provider // for cfg.Issuer
}

func newServer(token, dataDir, baseURL string) (*server, error) {
	s := &server{
		token:   sha256.Sum256([]byte(token)),
		baseURL: strings.TrimRight(baseURL, "/"),
		now:     time.Now,
		client:  &http.Client{Timeout: 10 * time.Second},
	}
	now := func() time.Time { return s.now() }
	var err error
	if s.sessions, err = openSessions(dataDir, now); err != nil {
		return nil, err
	}
	s.flows = newFlowStore(now)
	s.mux = http.NewServeMux()
	s.mux.HandleFunc("GET /_kigumi/manifest", s.handleManifest)
	s.mux.HandleFunc("GET /_kigumi/health", s.handleHealth)
	s.mux.HandleFunc("PUT /_kigumi/config", s.handleConfig)
	s.mux.HandleFunc("POST /_kigumi/cap/auth.v1/authenticate", s.handleAuthenticate)
	s.mux.HandleFunc("/", s.serveUI)
	return s, nil
}

// ServeHTTP checks the bearer token on every request before routing.
func (s *server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !s.tokenOK(r) {
		w.Header().Set("WWW-Authenticate", "Bearer")
		writeJSON(w, http.StatusUnauthorized, map[string]any{"error": map[string]string{"code": "unauthorized", "message": "missing or invalid plugin token"}})
		return
	}
	s.mux.ServeHTTP(w, r)
}

func (s *server) tokenOK(r *http.Request) bool {
	h := r.Header.Get("Authorization")
	const prefix = "Bearer "
	if len(h) <= len(prefix) || !strings.EqualFold(h[:len(prefix)], prefix) {
		return false
	}
	got := sha256.Sum256([]byte(h[len(prefix):]))
	return subtle.ConstantTimeCompare(got[:], s.token[:]) == 1
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(v)
}

func isJSONObject(b []byte) bool {
	b = bytes.TrimSpace(b)
	return len(b) > 0 && b[0] == '{'
}

// applyConfig validates raw and, if valid, makes the server ready. A new
// issuer gets a fresh provider (and so fresh discovery and keys).
func (s *server) applyConfig(raw []byte) error {
	c, err := parseConfig(raw, s.baseURL)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.idp == nil || s.idp.issuer != c.Issuer {
		s.idp = newProvider(c.Issuer, func() time.Time { return s.now() })
		s.idp.client = s.client
	}
	s.cfg = c
	return nil
}

// current returns the applied config and its provider, or nil before configuration.
func (s *server) current() (*config, *provider) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.cfg, s.idp
}

func (s *server) handleConfig(w http.ResponseWriter, r *http.Request) {
	raw, err := io.ReadAll(io.LimitReader(r.Body, maxBodyBytes))
	if err == nil {
		err = s.applyConfig(raw)
	}
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": map[string]string{"code": "invalid_config", "message": err.Error()}})
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// handleHealth is ready once configured; it does not call the provider, so
// sessions keep working while the provider is down.
func (s *server) handleHealth(w http.ResponseWriter, r *http.Request) {
	if cfg, _ := s.current(); cfg == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"status": "not configured"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

// handleManifest serves the manifest. auth.label follows the applied config,
// which in managed mode is KIGUMI_CONFIG, applied before the server listens.
func (s *server) handleManifest(w http.ResponseWriter, r *http.Request) {
	label, icon := defaultLabel, defaultIcon
	if cfg, _ := s.current(); cfg != nil {
		label, icon = cfg.Label, cfg.Icon
	}
	str := func(desc string) map[string]any { return map[string]any{"type": "string", "description": desc} }
	writeJSON(w, http.StatusOK, map[string]any{
		"apiVersion":  "kigumi/v1",
		"name":        "auth-oidc",
		"version":     pluginVersion,
		"description": "Single sign-on with an OpenID Connect provider (authorization code flow with PKCE)",
		"provides":    []string{"auth.v1"},
		"mount":       defaultPrefix,
		// The client secret file and the sessions file are on the host.
		"runtime": map[string]any{"localFs": true},
		"ui":      map[string]any{"entry": "/login", "logout": "/logout"},
		// Both cookies are this plugin's alone: core strips them from
		// requests to other plugins.
		"auth": map[string]any{"label": label, "icon": icon, "cookies": []string{sessionCookieName, flowCookieName}, "anonymous": false},
		"configSchema": map[string]any{
			"type":                 "object",
			"additionalProperties": false,
			"required":             []string{"issuer", "clientId"},
			"properties": map[string]any{
				"issuer":                str("OpenID provider issuer URL; discovery is <issuer>/.well-known/openid-configuration"),
				"clientId":              str("OAuth client id registered at the provider"),
				"clientSecretFile":      str("Path of a file holding the client secret; omit for a public client"),
				"scopes":                map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "default": defaultScopes, "description": "Scopes to request; must include openid"},
				"label":                 map[string]any{"type": "string", "minLength": 1, "maxLength": 64, "default": defaultLabel, "description": "Text of this login's button on the sign-in chooser"},
				"icon":                  map[string]any{"type": "string", "enum": icons, "default": defaultIcon, "description": "Icon of this login on the sign-in chooser"},
				"usernameClaim":         map[string]any{"type": "string", "minLength": 1, "default": defaultUsernameClaim, "description": "ID token claim used as the kigumi user name"},
				"redirectURL":           str("Callback URL registered at the provider; default <KIGUMI_BASE_URL><mount>/callback"),
				"postLogoutRedirectURL": str("Where the provider sends the browser after logout; default <KIGUMI_BASE_URL>/"),
				"secureCookie":          map[string]any{"type": "boolean", "default": false, "description": "Mark the cookies Secure; set true behind HTTPS"},
				"sessionTTL":            map[string]any{"type": "string", "default": "12h", "description": "Session lifetime as a Go duration, e.g. 12h"},
			},
		},
	})
}

// ---- auth.v1 ----

type identity struct {
	Sub   string `json:"sub"`
	Name  string `json:"name,omitempty"`
	Email string `json:"email,omitempty"`
}

// handleAuthenticate answers from the session cookie only. Bearer tokens
// from the provider are not accepted: API clients use another provider.
func (s *server) handleAuthenticate(w http.ResponseWriter, r *http.Request) {
	cfg, _ := s.current()
	if cfg == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": map[string]string{"code": "not_configured", "message": "the plugin has not received its configuration yet"}})
		return
	}
	var req struct {
		Headers map[string][]string `json:"headers"`
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, maxBodyBytes))
	if err != nil || !isJSONObject(raw) || json.Unmarshal(raw, &req) != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": map[string]string{"code": "bad_request", "message": "body must be a JSON object"}})
		return
	}
	var cookies []string
	for k, v := range req.Headers {
		if strings.EqualFold(k, "Cookie") {
			cookies = append(cookies, v...)
		}
	}
	var id *identity
	if sess, ok := s.sessionFrom(cookies, cfg); ok {
		id = &identity{Sub: sess.User, Name: sess.Name, Email: sess.Email}
	}
	writeJSON(w, http.StatusOK, map[string]any{"identity": id})
}

// sessionFrom finds a live session in the values of Cookie headers.
func (s *server) sessionFrom(headers []string, cfg *config) (session, bool) {
	r := http.Request{Header: http.Header{"Cookie": headers}}
	for _, c := range r.Cookies() {
		if c.Name != sessionCookieName || c.Value == "" {
			continue
		}
		if sess, ok := s.sessions.get(c.Value, cfg.SessionTTL); ok {
			return sess, true
		}
	}
	return session{}, false
}
