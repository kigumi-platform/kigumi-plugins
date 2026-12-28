package main

import (
	"bytes"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/buildinfo"
	"kigumi.sadman.xyz/kigumi/spec"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/health"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/metrics"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/route"
	records "kigumi.sadman.xyz/kigumi-plugins/sdk/go/store"
)

// defaultPluginName is the plugin's name unless core configures another
// (KIGUMI_PLUGIN_NAME), which lets one binary run as several plugins.
const defaultPluginName = "auth-guest"

const (
	defaultTTL    = 12 * time.Hour
	defaultLabel  = "Continue as guest"
	defaultIcon   = "user"
	defaultPrefix = "/guest"
	maxBodyBytes  = 1 << 20

	modeOptional = "optional"
	modeAuto     = "auto"
)

type config struct {
	Mode         string
	Label        string
	Icon         string
	SessionTTL   time.Duration
	SecureCookie bool
}

type server struct {
	health health.Conditions // its answer to GET /_kigumi/health
	name   string            // the configured plugin name
	token  [sha256.Size]byte // sha256 of the bearer token, compared in constant time
	db     *records.DB       // nil: nothing outlasts the process
	signer *signer
	mux    *http.ServeMux

	mu  sync.RWMutex
	cfg *config // nil until configured
}

// newServer keeps the session key in db, which may be nil.
func newServer(token string, db *records.DB) *server {
	s := &server{name: defaultPluginName, token: sha256.Sum256([]byte(token)), db: db, signer: newSigner(db)}
	s.mux = http.NewServeMux()
	s.mux.HandleFunc("GET /_kigumi/manifest", s.handleManifest)
	s.mux.HandleFunc("GET /_kigumi/health", s.handleHealth)
	s.mux.Handle("GET /_kigumi/metrics", metrics.Handler())
	s.mux.HandleFunc("PUT /_kigumi/config", health.TakeConfig(s.handleConfig))
	s.mux.HandleFunc("POST /_kigumi/cap/auth.v1/authenticate", s.handleAuthenticate)
	s.mux.HandleFunc("/", s.serveUI)
	return s
}

// ServeHTTP checks the bearer token on every request before routing.
func (s *server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !s.tokenOK(r) {
		w.Header().Set("WWW-Authenticate", "Bearer")
		writeJSON(w, http.StatusUnauthorized, map[string]any{"error": map[string]string{"code": "unauthorized", "message": "missing or invalid plugin token"}})
		return
	}
	route.Hand(s.mux, nil, mountPrefix).ServeHTTP(w, r)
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

// ---- config ----

func parseConfig(raw []byte) (*config, error) {
	var in struct {
		Mode         *string `json:"mode"`
		Label        *string `json:"label"`
		Icon         *string `json:"icon"`
		SessionTTL   *string `json:"sessionTTL"`
		SecureCookie *bool   `json:"secureCookie"`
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
	c := &config{Mode: modeOptional, Label: defaultLabel, Icon: defaultIcon, SessionTTL: defaultTTL}
	if in.Mode != nil {
		if *in.Mode != modeOptional && *in.Mode != modeAuto {
			return nil, fmt.Errorf("invalid mode %q: want optional or auto", *in.Mode)
		}
		c.Mode = *in.Mode
	}
	if in.Label != nil {
		if n := utf8.RuneCountInString(*in.Label); n < 1 || n > 64 {
			return nil, errors.New("invalid label: want 1 to 64 characters")
		}
		c.Label = *in.Label
	}
	if in.Icon != nil {
		if !slices.Contains(spec.Icons, *in.Icon) {
			return nil, errors.New("invalid icon: want a name from the shell's sprite")
		}
		c.Icon = *in.Icon
	}
	if in.SessionTTL != nil {
		d, err := time.ParseDuration(*in.SessionTTL)
		if err != nil || d < time.Second {
			return nil, fmt.Errorf("invalid sessionTTL %q: want a positive Go duration such as 12h", *in.SessionTTL)
		}
		c.SessionTTL = d
	}
	if in.SecureCookie != nil {
		c.SecureCookie = *in.SecureCookie
	}
	return c, nil
}

// applyConfig validates raw and, if valid, makes the server ready.
func (s *server) applyConfig(raw []byte) error {
	c, err := parseConfig(raw)
	if err != nil {
		return err
	}
	s.mu.Lock()
	s.cfg = c
	s.mu.Unlock()
	return nil
}

// config returns the applied config, or nil before configuration.
func (s *server) config() *config {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.cfg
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

func (s *server) handleHealth(w http.ResponseWriter, r *http.Request) {
	s.health.SetConfigured(s.config() != nil)
	if s.db != nil {
		s.db.SetCondition(&s.health)
	}
	s.health.Write(w)
}

// handleManifest serves the manifest. auth.label follows the applied config,
// which in managed mode is KIGUMI_CONFIG, applied before the server listens.
func (s *server) handleManifest(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.manifest())
}

// manifest is the plugin manifest core fetches from /_kigumi/manifest.
func (s *server) manifest() map[string]any {
	label, icon := defaultLabel, defaultIcon
	if cfg := s.config(); cfg != nil {
		label, icon = cfg.Label, cfg.Icon
	}
	return map[string]any{
		"apiVersion":  "kigumi/v1",
		"database":    true,
		"telemetry":   map[string]any{"metrics": map[string]any{}}, // the SDK's shared metrics only
		"name":        s.name,
		"version":     buildinfo.Version(),
		"description": "Guest access: the guest identity for visitors who choose it, or for everyone not signed in",
		"title":       "Guest access",
		"provides":    []string{"auth.v1"},
		"mount":       defaultPrefix,
		"ui":          map[string]any{"entry": "/login", "logout": "/logout"},
		// anonymous: core asks this plugin about requests no other provider
		// recognised; in mode optional it answers guest only with its cookie.
		"auth": map[string]any{"label": label, "icon": icon, "cookies": []string{cookieName}, "anonymous": true, "bearerPrefixes": []string{}},
		"configSchema": map[string]any{
			"type":                 "object",
			"additionalProperties": false,
			"properties": map[string]any{
				"mode":         map[string]any{"type": "string", "enum": []string{modeOptional, modeAuto}, "default": modeOptional, "description": "optional: guest only after choosing it; auto: everyone not signed in is a guest"},
				"label":        map[string]any{"type": "string", "minLength": 1, "maxLength": 64, "default": defaultLabel, "description": "Text of the guest button on the sign-in chooser"},
				"icon":         map[string]any{"type": "string", "enum": spec.Icons, "default": defaultIcon, "description": "Icon of this login on the sign-in chooser"},
				"sessionTTL":   map[string]any{"type": "string", "default": "12h", "description": "How long the guest cookie lasts (mode optional), as a Go duration"},
				"secureCookie": map[string]any{"type": "boolean", "default": false, "description": "Mark the guest cookie Secure; set true behind HTTPS"},
			},
		},
	}
}

// ---- auth.v1 ----

// handleAuthenticate answers {"guest": true} for a valid guest cookie and, in
// mode auto, for any request without credentials; otherwise {"identity": null}.
// A request with an Authorization header that no other provider accepted is
// not turned into a guest, so a client with wrong credentials gets core's 401
// instead of quietly seeing what guests see.
func (s *server) handleAuthenticate(w http.ResponseWriter, r *http.Request) {
	cfg := s.config()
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
	var authz bool
	for k, v := range req.Headers {
		switch strings.ToLower(k) {
		case "cookie":
			cookies = append(cookies, v...)
		case "authorization":
			authz = authz || len(v) > 0
		}
	}
	guest := cfg.Mode == modeAuto && !authz
	if !guest {
		if guest, err = s.signer.fromCookies(r.Context(), cookies, cfg.SessionTTL); err != nil {
			slog.WarnContext(r.Context(), "the guest session key can't be read", "err", err)
			w.Header().Set("Retry-After", "5")
			writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": map[string]string{"code": "store_unavailable", "message": "guest sessions can't be checked now; try again shortly"}})
			return
		}
	}
	if guest {
		writeJSON(w, http.StatusOK, map[string]bool{"guest": true})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"identity": nil})
}

func isJSONObject(b []byte) bool {
	b = bytes.TrimSpace(b)
	return len(b) > 0 && b[0] == '{'
}

// ---- UI ----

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

// mountPrefix returns the plugin mount from X-Forwarded-Prefix, falling back to /guest.
func mountPrefix(r *http.Request) string {
	p := strings.TrimRight(r.Header.Get("X-Forwarded-Prefix"), "/")
	if p == "" || safeNext(p) != p || strings.ContainsAny(p, `\?#"'<>`) {
		return defaultPrefix
	}
	return p
}

// serveUI routes requests by their path relative to the mount, so the plugin
// works under any mount; core forwards paths unchanged.
func (s *server) serveUI(w http.ResponseWriter, r *http.Request) {
	rest, ok := strings.CutPrefix(r.URL.Path, mountPrefix(r))
	switch {
	case ok && rest == "/login" && (r.Method == http.MethodGet || r.Method == http.MethodHead):
		s.handleLogin(w, r)
	case ok && rest == "/logout" && r.Method == http.MethodPost:
		s.handleLogout(w, r)
	case ok && rest == "/login":
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	case ok && rest == "/logout":
		w.Header().Set("Allow", http.MethodPost)
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	default:
		http.NotFound(w, r)
	}
}

// handleLogin is the chooser's "Continue as guest": it sets the guest cookie
// (mode optional) and sends the browser on to next. It is a GET so the
// chooser can link to it; the only state it creates is the least privileged
// one there is, and a guest cookie never outranks another provider's
// session, since core asks providers whose cookies are present in
// kigumi.yml order (list auth-guest last). In mode auto no cookie is needed.
func (s *server) handleLogin(w http.ResponseWriter, r *http.Request) {
	cfg := s.config()
	if cfg == nil {
		http.Error(w, "not configured", http.StatusServiceUnavailable)
		return
	}
	if cfg.Mode == modeOptional {
		v, err := s.signer.sign(r.Context(), cfg.SessionTTL)
		if err != nil {
			slog.WarnContext(r.Context(), "the guest session key can't be read", "err", err)
			w.Header().Set("Retry-After", "5")
			http.Error(w, "Guest access is unavailable right now. Try again shortly.", http.StatusServiceUnavailable)
			return
		}
		http.SetCookie(w, guestCookie(v, cfg.SessionTTL, cfg.SecureCookie))
		slog.InfoContext(r.Context(), "guest signed in")
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Location", safeNext(r.URL.Query().Get("next")))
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
