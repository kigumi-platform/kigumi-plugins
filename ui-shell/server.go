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
	"regexp"
	"strings"
	"sync"
	"unicode/utf8"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/buildinfo"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/health"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/logs"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/metrics"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/route"
)

const (
	maxBodyBytes = 1 << 20
	capPath      = "/_kigumi/cap/ui.v1/"
	// maxHeader is how many top bar items the header key may name.
	maxHeader = 16
	// defaultGuide is how to use kigumi, for everyone.
	defaultGuide = "https://kigumi.sadman.xyz/docs/using-kigumi/"
	maxGuide     = 2048
)

// headerRef is a top bar item as the header key names it: plugin/id.
var headerRef = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}/[a-z][a-z0-9-]{0,31}$`)

type config struct {
	Title  string `json:"title"`
	Colors colors `json:"colors"`
	Styles styles `json:"styles"`
	// Paths of files on the host, read by parseConfig.
	Logo     string `json:"logo"`
	LogoDark string `json:"logoDark"`
	Favicon  string `json:"favicon"`
	CSS      string `json:"css"` // appended to kit.css
	// Header picks and orders plugins' top bar items ("plugin/id"); unset
	// shows every item in the plugins' order.
	Header []string `json:"header"`
	// Guide is where the user menu's User guide goes; empty for none.
	Guide string `json:"guide"`

	logo, logoDark, favicon *brandImage
	css                     []byte
}

func defaultConfig() config { return config{Title: "kigumi", Guide: defaultGuide} }

// parseConfig decodes and validates a config document and reads the files it
// names; absent keys take defaults.
func parseConfig(raw []byte) (config, error) {
	c := defaultConfig()
	if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return c, errors.New("invalid config: a JSON object is required")
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&c); err != nil {
		return c, fmt.Errorf("invalid config: %v", err)
	}
	if dec.More() {
		return c, errors.New("invalid config: trailing data")
	}
	if n := utf8.RuneCountInString(c.Title); n < 1 || n > 64 {
		return c, errors.New("invalid config: title must be 1 to 64 characters")
	}
	if err := c.Colors.normalize(); err != nil {
		return c, err
	}
	if err := c.Styles.validate(); err != nil {
		return c, err
	}
	if c.LogoDark != "" && c.Logo == "" {
		return c, errors.New("invalid config: logoDark needs logo")
	}
	if err := checkHeader(c.Header); err != nil {
		return c, err
	}
	if err := checkGuide(c.Guide); err != nil {
		return c, err
	}
	// Files last, so a config with a bad value does not touch the disk.
	for _, img := range []struct {
		key, path string
		ico       bool
		dst       **brandImage
	}{{"logo", c.Logo, false, &c.logo}, {"logoDark", c.LogoDark, false, &c.logoDark}, {"favicon", c.Favicon, true, &c.favicon}} {
		if img.path == "" {
			continue
		}
		b, err := readImage(img.key, img.path, img.ico)
		if err != nil {
			return c, err
		}
		*img.dst = b
	}
	if c.CSS != "" {
		b, err := readCSS(c.CSS)
		if err != nil {
			return c, err
		}
		c.css = b
	}
	return c, nil
}

// checkGuide takes a page on the web or, from the root, one of kigumi's own.
func checkGuide(to string) error {
	if to == "" {
		return nil
	}
	u, err := url.Parse(to)
	if err != nil || len(to) > maxGuide || u.User != nil ||
		!((u.Scheme == "https" || u.Scheme == "http") && u.Host != "" || u.Scheme == "" && u.Host == "" && strings.HasPrefix(to, "/") && !strings.ContainsAny(to, "\\\t\r\n")) {
		return errors.New("invalid config: guide is an http or https URL, or a path such as /docs/")
	}
	return nil
}

func checkHeader(refs []string) error {
	if len(refs) > maxHeader {
		return fmt.Errorf("invalid config: header names at most %d items", maxHeader)
	}
	seen := map[string]bool{}
	for _, ref := range refs {
		if !headerRef.MatchString(ref) {
			return fmt.Errorf("invalid config: header item %q is not plugin/id", ref)
		}
		if seen[ref] {
			return fmt.Errorf("invalid config: header item %q is named twice", ref)
		}
		seen[ref] = true
	}
	return nil
}

type server struct {
	health health.Conditions // its answer to GET /_kigumi/health
	name   string
	token  [sha256.Size]byte // sha256 of the bearer token, compared in constant time
	api    *http.ServeMux
	// core is core's local URL, which the login chooser asks for the ways
	// to sign in.
	core   string
	client *http.Client

	mu  sync.Mutex
	set *assetSet // nil until the first config push
	cfg config    // the applied config, defaults before the first push
}

func newServer(name, token string) *server {
	s := &server{name: name, token: sha256.Sum256([]byte(token)), cfg: defaultConfig(), client: &http.Client{Timeout: coreTimeout, Transport: logs.Transport(nil)}}
	s.api = http.NewServeMux()
	s.api.HandleFunc("GET /_kigumi/manifest", s.handleManifest)
	s.api.HandleFunc("GET /_kigumi/health", s.handleHealth)
	s.api.Handle("GET /_kigumi/metrics", metrics.Handler())
	s.api.HandleFunc("PUT /_kigumi/config", health.TakeConfig(s.handleConfig))
	s.api.HandleFunc("GET "+capPath+"{file}", s.handleAsset) // also matches HEAD
	s.api.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		// Browser paths (the home page and HTML 404s) arrive with the full
		// mount path; the plugin protocol keeps its JSON errors.
		if (r.Method == http.MethodGet || r.Method == http.MethodHead) && !strings.HasPrefix(r.URL.Path, "/_kigumi/") {
			s.page(w, r)
			return
		}
		writeError(w, http.StatusNotFound, "not_found", "no such endpoint")
	})
	return s
}

func (s *server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !s.tokenOK(r) {
		w.Header().Set("WWW-Authenticate", "Bearer")
		writeError(w, http.StatusUnauthorized, "unauthorized", "missing or invalid plugin token")
		return
	}
	route.Hand(s.api, nil, mountPrefix).ServeHTTP(w, r)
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

func (s *server) assets() *assetSet {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.set
}

// current returns the applied asset set, or nil before the first config.
func (s *server) current() *assetSet { return s.assets() }

// title is the configured product name, "kigumi" before the first config.
func (s *server) title() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cfg.Title
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, code int, errCode, msg string) {
	writeJSON(w, code, map[string]any{"error": map[string]string{"code": errCode, "message": msg}})
}

// applyConfig validates raw, renders the assets and swaps them in. An invalid
// config changes nothing.
func (s *server) applyConfig(raw []byte) error {
	c, err := parseConfig(raw)
	if err != nil {
		return err
	}
	set, err := render(c)
	if err != nil {
		return err
	}
	s.mu.Lock()
	s.set, s.cfg = set, c
	s.mu.Unlock()
	return nil
}

func (s *server) handleConfig(w http.ResponseWriter, r *http.Request) {
	raw, err := io.ReadAll(io.LimitReader(r.Body, maxBodyBytes))
	if err == nil {
		err = s.applyConfig(raw)
	}
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_config", err.Error())
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *server) handleHealth(w http.ResponseWriter, r *http.Request) {
	s.health.SetConfigured(s.assets() != nil)
	s.health.Write(w)
}

func (s *server) handleManifest(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.manifest())
}

// manifest is the plugin manifest core fetches from /_kigumi/manifest.
func (s *server) manifest() map[string]any {
	return map[string]any{
		"apiVersion":  "kigumi/v1",
		"telemetry":   map[string]any{"metrics": map[string]any{}}, // the SDK's shared metrics only
		"name":        s.name,
		"version":     buildinfo.Version(),
		"description": "Page chrome, styles and home page for kigumi UIs",
		"provides":    []string{"ui.v1"},
		"mount":       "/home",
		// Branding files (css, logo, favicon) are read from the host.
		"runtime": map[string]any{"localFs": true},
		"ui": map[string]any{"entry": "/", "nav": map[string]any{"label": "Home", "icon": "home", "order": 0},
			"menu": []map[string]any{
				// Status is under help, not admin: core.status.read only reads, and
				// may be granted to everyone, to see whether a tool is down.
				{"label": "Status", "path": "/status", "section": "help", "icon": "server", "order": 85, "permission": "core.status.read"},
				{"label": "User sessions", "path": "/user-sessions", "section": "admin", "icon": "users", "order": 80, "permission": "core.sessions.manage"},
				{"label": "Events", "path": "/events", "section": "admin", "icon": "rss", "order": 90, "permission": "core.events.watch"},
			}},
		"configSchema": map[string]any{
			"type":                 "object",
			"additionalProperties": false,
			"properties": map[string]any{
				"title":    map[string]any{"type": "string", "minLength": 1, "maxLength": 64, "default": "kigumi", "description": "Name shown in the top bar"},
				"colors":   colorsSchema(),
				"styles":   stylesSchema(),
				"logo":     map[string]any{"type": "string", "description": "Path of an SVG, PNG or WebP logo shown in the top bar (at most 512 KiB); default: kigumi's"},
				"logoDark": map[string]any{"type": "string", "description": "Path of the logo for the dark theme; needs logo"},
				"favicon":  map[string]any{"type": "string", "description": "Path of an ICO, PNG, SVG or WebP favicon; default: the logo"},
				"css":      map[string]any{"type": "string", "description": "Path of a stylesheet appended to kit.css (at most 256 KiB)"},
				"header": map[string]any{"type": "array", "maxItems": maxHeader, "uniqueItems": true,
					"items":       map[string]any{"type": "string", "pattern": headerRef.String()},
					"description": "Plugins' top bar items to show, as plugin/id, in this order; default: all of them"},
				"guide": map[string]any{"type": "string", "maxLength": maxGuide, "default": defaultGuide, "description": "Where User guide in the user menu goes: a URL, or a path such as /docs/; empty for no link"},
			},
		},
	}
}
