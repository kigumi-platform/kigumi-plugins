package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	pluginVersion       = "0.1.0"
	maxBodyBytes        = 1 << 20
	defaultPollInterval = 5 * time.Second
	minPollInterval     = time.Second
)

var extraKindRE = regexp.MustCompile(`^[A-Z][A-Za-z0-9]*$`)

var defaultInclude = []string{"**/*.yaml", "**/*.yml"}

type config struct {
	Root         string
	Include      []string
	PollInterval time.Duration
	ExtraKinds   []string
}

// loader holds the state of one applied configuration. Reloads for it are
// serialised; results are published only while it is still the current one.
type loader struct {
	cfg *config

	mu       sync.Mutex
	loaded   bool
	lastOK   bool // root was readable at the last load
	lastScan []fileInfo
}

type server struct {
	token [sha256.Size]byte // sha256 of the bearer token, compared in constant time
	api   *http.ServeMux
	// newTicker is replaceable so tests can drive polling without sleeping.
	newTicker func(time.Duration) (<-chan time.Time, func())

	idx atomic.Pointer[index] // nil until configured and first load done

	// core is core's local URL for capability calls; empty means permissions
	// cannot be enforced. The npMu fields remember core's answer that nobody
	// provides permission.v1 for a short while (see authz.go); a config push
	// resets them.
	core      string
	coreToken string
	client    *http.Client
	now       func() time.Time // replaceable for tests
	npMu      sync.Mutex
	npGen     uint64
	npUntil   time.Time

	mu     sync.Mutex
	cur    *loader
	cancel context.CancelFunc // stops the current poll loop
	wg     sync.WaitGroup
}

func newServer(token string) *server {
	s := &server{token: sha256.Sum256([]byte(token)), newTicker: realTicker, coreToken: token, now: time.Now, client: &http.Client{Timeout: authorizeTimeout}}
	s.api = http.NewServeMux()
	s.api.HandleFunc("GET /_kigumi/manifest", s.handleManifest)
	s.api.HandleFunc("GET /_kigumi/health", s.handleHealth)
	s.api.HandleFunc("PUT /_kigumi/config", s.handleConfig)
	s.api.HandleFunc("GET /_kigumi/cap/catalog.v1/entities", s.handleEntities)
	s.api.HandleFunc("GET /_kigumi/cap/catalog.v1/entities/{kind}/{namespace}/{name}", s.handleEntity)
	s.api.HandleFunc("GET /_kigumi/cap/catalog.v1/problems", s.handleProblems)
	s.api.HandleFunc("/_kigumi/", func(w http.ResponseWriter, r *http.Request) {
		writeError(w, http.StatusNotFound, "not_found", "no such endpoint")
	})
	return s
}

func realTicker(d time.Duration) (<-chan time.Time, func()) {
	t := time.NewTicker(d)
	return t.C, t.Stop
}

// Close stops the poll loop.
func (s *server) Close() {
	s.mu.Lock()
	if s.cancel != nil {
		s.cancel()
	}
	s.mu.Unlock()
	s.wg.Wait()
}

// index returns the current snapshot, or nil before configuration.
func (s *server) index() *index { return s.idx.Load() }

// ServeHTTP checks the bearer token on every request before routing.
func (s *server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !s.tokenOK(r) {
		w.Header().Set("WWW-Authenticate", "Bearer")
		writeError(w, http.StatusUnauthorized, "unauthorized", "missing or invalid plugin token")
		return
	}
	if strings.HasPrefix(r.URL.Path, "/_kigumi/") {
		s.api.ServeHTTP(w, r)
		return
	}
	s.serveUI(w, r)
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

func writeError(w http.ResponseWriter, code int, errCode, msg string) {
	writeJSON(w, code, map[string]any{"error": map[string]string{"code": errCode, "message": msg}})
}

// ---- config ----

func parseConfig(raw []byte) (*config, error) {
	var in struct {
		Root         *string   `json:"root"`
		Include      *[]string `json:"include"`
		PollInterval *string   `json:"pollInterval"`
		ExtraKinds   *[]string `json:"extraKinds"`
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		return nil, fmt.Errorf("invalid config: %w", err)
	}
	if dec.More() {
		return nil, errors.New("invalid config: trailing data")
	}
	if in.Root == nil || *in.Root == "" {
		return nil, errors.New("invalid config: root is required")
	}
	c := &config{Root: *in.Root, Include: defaultInclude, PollInterval: defaultPollInterval}
	if in.Include != nil {
		if len(*in.Include) == 0 {
			return nil, errors.New("invalid config: include must not be empty")
		}
		for _, p := range *in.Include {
			if p == "" {
				return nil, errors.New("invalid config: include patterns must not be empty")
			}
			if err := validateGlob(p); err != nil {
				return nil, fmt.Errorf("invalid config: %w", err)
			}
		}
		c.Include = *in.Include
	}
	if in.PollInterval != nil {
		d, err := time.ParseDuration(*in.PollInterval)
		if err != nil || d < minPollInterval {
			return nil, fmt.Errorf("invalid pollInterval %q: want a Go duration of at least 1s, such as 5s", *in.PollInterval)
		}
		c.PollInterval = d
	}
	if in.ExtraKinds != nil {
		seen := map[string]bool{}
		for _, k := range *in.ExtraKinds {
			if !extraKindRE.MatchString(k) {
				return nil, fmt.Errorf("invalid extraKinds entry %q: want a name such as Role (letters and digits, starting with a capital)", k)
			}
			if seen[strings.ToLower(k)] {
				return nil, fmt.Errorf("invalid extraKinds: %q is listed twice (kinds are case-insensitive)", k)
			}
			seen[strings.ToLower(k)] = true
		}
		c.ExtraKinds = *in.ExtraKinds
	}
	return c, nil
}

// applyConfig validates raw, does the first load and starts polling. A config
// replaces any earlier one; an invalid one changes nothing.
func (s *server) applyConfig(raw []byte) error {
	c, err := parseConfig(raw)
	if err != nil {
		return err
	}
	l := &loader{cfg: c}
	idx := s.reload(l)
	s.resetNoProvider() // ask core again whether permission.v1 is provided

	ctx, cancel := context.WithCancel(context.Background())
	s.mu.Lock()
	if s.cancel != nil {
		s.cancel()
	}
	s.cur, s.cancel = l, cancel
	s.idx.Store(idx)
	ticks, stop := s.newTicker(c.PollInterval)
	s.wg.Add(1)
	s.mu.Unlock()

	go func() {
		defer s.wg.Done()
		defer stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticks:
				if idx := s.reload(l); idx != nil {
					s.mu.Lock()
					if s.cur == l {
						s.idx.Store(idx)
					}
					s.mu.Unlock()
				}
			}
		}
	}()
	return nil
}

// reload rescans l's root and, if the matched files changed since the last
// load (or this is the first), returns a freshly built index. It returns nil
// when nothing changed. The returned index is complete; callers swap it in.
func (s *server) reload(l *loader) *index {
	l.mu.Lock()
	defer l.mu.Unlock()
	res, err := scanFiles(l.cfg.Root, l.cfg.Include)
	ok := err == nil
	if l.loaded && ok == l.lastOK && slices.Equal(res.files, l.lastScan) {
		return nil
	}
	l.loaded, l.lastOK, l.lastScan = true, ok, res.files
	slog.Info("loading catalog", "root", l.cfg.Root, "files", len(res.files))
	idx := loadScanned(l.cfg.Root, res, err, l.cfg.ExtraKinds)
	if len(idx.problems) > 0 {
		slog.Warn("catalog has problems", "count", len(idx.problems))
	}
	return idx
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
	x := s.index()
	switch {
	case x == nil:
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"status": "not configured"})
	case x.rootError:
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"status": "root unavailable"})
	default:
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	}
}

func (s *server) handleManifest(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"apiVersion":  "kigumi/v1",
		"name":        "catalog-fs",
		"version":     pluginVersion,
		"description": "Software catalog read from Backstage-compatible YAML files in a directory",
		"provides":    []string{"catalog.v1"},
		"optional":    []string{"permission.v1"},
		"mount":       "/catalog",
		"runtime":     map[string]any{"localFs": true},
		"ui":          map[string]any{"entry": "/", "nav": map[string]any{"label": "Catalog", "icon": "list", "order": 10}},
		"configSchema": map[string]any{
			"type":                 "object",
			"additionalProperties": false,
			"required":             []string{"root"},
			"properties": map[string]any{
				"root":         map[string]any{"type": "string", "description": "Directory to read catalog files from; an absolute path is recommended"},
				"include":      map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "default": defaultInclude, "minItems": 1, "description": "Glob patterns relative to root; ** matches any number of directories"},
				"pollInterval": map[string]any{"type": "string", "default": "5s", "description": "How often to check for changed files, as a Go duration of at least 1s"},
				"extraKinds":   map[string]any{"type": "array", "items": map[string]any{"type": "string", "pattern": extraKindRE.String()}, "default": []string{}, "description": "Additional entity kinds to load and serve as-is, without kind-specific validation or relations"},
			},
		},
	})
}
