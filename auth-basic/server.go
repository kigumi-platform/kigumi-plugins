package main

import (
	"bytes"
	"crypto/rand"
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

	"golang.org/x/crypto/bcrypt"
)

const (
	pluginVersion = "0.1.0"
	defaultTTL    = 12 * time.Hour
	defaultLabel  = "Username and password"
	defaultIcon   = "lock"
	maxBodyBytes  = 1 << 20
)

// icons are the names an icon may have: those in the shell's sprite.
var icons = []string{"home", "list", "shield", "users", "user", "settings", "box", "book", "code",
	"database", "git-branch", "rocket", "chart", "key", "lock", "search", "server", "cloud", "file", "layers"}

type config struct {
	SessionTTL   time.Duration
	SecureCookie bool
	Label        string
	Icon         string
}

type server struct {
	token     [sha256.Size]byte // sha256 of the bearer token, compared in constant time
	store     *store
	signer    *signer
	limiter   *limiter
	dummyHash []byte
	mux       *http.ServeMux

	mu  sync.RWMutex
	cfg *config // nil until configured
}

// newServer prepares the data directory, session key and password-timing dummy hash.
func newServer(token, dataDir string) (*server, error) {
	if err := ensureDataDir(dataDir); err != nil {
		return nil, err
	}
	key, err := loadOrCreateKey(dataDir)
	if err != nil {
		return nil, err
	}
	junk := make([]byte, 32)
	if _, err := rand.Read(junk); err != nil {
		return nil, err
	}
	// Computed once, at the same cost as real hashes, so unknown users take as long as known ones.
	dummy, err := bcrypt.GenerateFromPassword(junk, bcryptCost)
	if err != nil {
		return nil, err
	}
	s := &server{
		token:     sha256.Sum256([]byte(token)),
		store:     newStore(dataDir),
		signer:    &signer{key: key, now: time.Now},
		limiter:   newLimiter(),
		dummyHash: dummy,
	}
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

// ---- config ----

func parseConfig(raw []byte) (*config, error) {
	var in struct {
		SessionTTL   *string `json:"sessionTTL"`
		SecureCookie *bool   `json:"secureCookie"`
		Label        *string `json:"label"`
		Icon         *string `json:"icon"`
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		return nil, fmt.Errorf("invalid config: %w", err)
	}
	if dec.More() {
		return nil, errors.New("invalid config: trailing data")
	}
	c := &config{SessionTTL: defaultTTL, Label: defaultLabel, Icon: defaultIcon}
	if in.SessionTTL != nil {
		d, err := time.ParseDuration(*in.SessionTTL)
		if err != nil || d <= 0 {
			return nil, fmt.Errorf("invalid sessionTTL %q: want a positive Go duration such as 12h", *in.SessionTTL)
		}
		c.SessionTTL = d
	}
	if in.SecureCookie != nil {
		c.SecureCookie = *in.SecureCookie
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
	if s.config() == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"status": "not configured"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

// handleManifest serves the manifest. auth.label follows the applied config,
// which in managed mode is KIGUMI_CONFIG, applied before the server listens,
// so core sees the configured label when it first reads the manifest.
func (s *server) handleManifest(w http.ResponseWriter, r *http.Request) {
	label, icon := defaultLabel, defaultIcon
	if cfg := s.config(); cfg != nil {
		label, icon = cfg.Label, cfg.Icon
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"apiVersion":  "kigumi/v1",
		"name":        "auth-basic",
		"version":     pluginVersion,
		"description": "Username and password login with signed session cookies and HTTP Basic for API clients",
		"provides":    []string{"auth.v1"},
		"mount":       "/auth",
		"runtime":     map[string]any{"localFs": true},
		"ui":          map[string]any{"entry": "/login", "logout": "/logout"},
		// Core asks this plugin about requests that carry its cookie, or an
		// Authorization header (HTTP Basic), and strips the cookie from
		// requests to other plugins.
		"auth": map[string]any{"label": label, "icon": icon, "cookies": []string{cookieName}, "anonymous": false},
		"configSchema": map[string]any{
			"type":                 "object",
			"additionalProperties": false,
			"properties": map[string]any{
				"sessionTTL":   map[string]any{"type": "string", "default": "12h", "description": "Session lifetime as a Go duration, e.g. 12h"},
				"secureCookie": map[string]any{"type": "boolean", "default": false, "description": "Mark the session cookie Secure; set true behind HTTPS"},
				"label":        map[string]any{"type": "string", "minLength": 1, "maxLength": 64, "default": defaultLabel, "description": "Text of this login's button on the sign-in chooser"},
				"icon":         map[string]any{"type": "string", "enum": icons, "default": defaultIcon, "description": "Icon of this login on the sign-in chooser"},
			},
		},
	})
}

// ---- auth.v1 ----

type identity struct {
	Sub    string   `json:"sub"`
	Groups []string `json:"groups,omitempty"`
}

func (s *server) handleAuthenticate(w http.ResponseWriter, r *http.Request) {
	if s.config() == nil {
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
	var id *identity
	if u := s.identify(req.Headers); u != nil {
		id = &identity{Sub: u.Username, Groups: u.Groups}
	}
	writeJSON(w, http.StatusOK, map[string]any{"identity": id})
}

func isJSONObject(b []byte) bool {
	b = bytes.TrimSpace(b)
	return len(b) > 0 && b[0] == '{'
}

// identify resolves the forwarded Cookie and Authorization headers to a user, or nil.
func (s *server) identify(headers map[string][]string) *User {
	var cookies, authz []string
	for k, v := range headers {
		switch strings.ToLower(k) {
		case "cookie":
			cookies = append(cookies, v...)
		case "authorization":
			authz = append(authz, v...)
		}
	}
	if sp, ok := s.signer.fromCookies(cookies); ok {
		// Groups come from the store now, so removal and group changes apply quickly.
		if u, ok := s.store.lookup(sp.Sub); ok && s.sessionCurrent(sp, u) {
			return &u
		}
	}
	r := http.Request{Header: http.Header{"Authorization": authz}}
	if user, pass, ok := r.BasicAuth(); ok {
		if u, ok := s.checkPassword(user, pass); ok {
			return u
		}
	}
	return nil
}

// sessionCurrent reports whether a signed session still matches the user's current
// password and the configured TTL, so a password change or a lowered sessionTTL
// ends sessions already issued.
func (s *server) sessionCurrent(sp sessionPayload, u User) bool {
	cfg := s.config()
	if cfg == nil || sp.Iat == 0 || sp.Pwf == "" {
		return false
	}
	if subtle.ConstantTimeCompare([]byte(sp.Pwf), []byte(s.signer.fingerprint(u.PasswordHash))) != 1 {
		return false
	}
	return s.signer.now().Unix() < sp.Iat+int64(cfg.SessionTTL/time.Second)
}

// logName is the form of a typed username that the limiter counts and logs
// carry: lower case and at most 64 bytes.
func logName(username string) string {
	name := strings.ToLower(username)
	if len(name) > 64 {
		name = name[:64]
	}
	return name
}

// checkPassword verifies credentials, applying the failed-login limiter. bcrypt
// always runs (against a dummy hash for unknown users) so timing does not reveal
// which usernames exist. Failures are counted for unknown names too.
func (s *server) checkPassword(username, password string) (*User, bool) {
	name := logName(username)
	if s.limiter.locked(name) {
		return nil, false
	}
	u, found := s.store.lookup(name)
	hash := s.dummyHash
	if found {
		hash = []byte(u.PasswordHash)
	}
	err := bcrypt.CompareHashAndPassword(hash, []byte(password))
	if err != nil || !found {
		s.limiter.failure(name)
		if err != nil && !errors.Is(err, bcrypt.ErrMismatchedHashAndPassword) {
			slog.Warn("password check failed", "user", name, "err", err)
		}
		return nil, false
	}
	s.limiter.success(name)
	return &u, true
}
