package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	pathpkg "path"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/buildinfo"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/editurl"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/health"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/metrics"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/route"
)

// defaultPluginName is the plugin's name unless core configures another
// (KIGUMI_PLUGIN_NAME), which lets one binary run as several plugins.
const defaultPluginName = "catalog-source-git"

const (
	maxBodyBytes    = 1 << 20
	defaultInterval = time.Minute
	minInterval     = 5 * time.Second
)

var (
	defaultInclude = []string{"**/*.yaml", "**/*.yml"}
	// scpURLRE is git's scp-like syntax, user@host:path.
	scpURLRE = regexp.MustCompile(`^[A-Za-z0-9._~-]+@[A-Za-z0-9.-]+:[^/].*$`)
	branchRE = regexp.MustCompile(`^[A-Za-z0-9._/-]+$`)
)

type config struct {
	URL      string
	Branch   string // "" means the remote's default branch
	Path     string // the folder to read, relative to the repository; "" is its root
	Include  []string
	Exclude  []string
	Interval time.Duration
	EditURL  *editurl.Pattern // where a file is edited; nil, nowhere
	History  bool             // keep the commits, for when each file was created and changed
}

// answer is a documents answer as sent: the JSON body and its ETag.
type answer struct {
	body []byte
	etag string
}

type server struct {
	health  health.Conditions // its answer to GET /_kigumi/health
	metrics *gitMetrics       // see metrics.go
	name    string            // the configured plugin name
	token   [sha256.Size]byte // sha256 of the bearer token, compared in constant time
	api     *http.ServeMux
	dataDir string
	// newTicker is replaceable so tests can drive fetching without sleeping.
	newTicker func(time.Duration) (<-chan time.Time, func())

	mu     sync.Mutex
	cur    *repo
	cancel context.CancelFunc // stops the current fetch loop
	done   chan struct{}      // closed when the current fetch loop has stopped
}

func newServer(token, dataDir string) *server {
	s := &server{name: defaultPluginName, token: sha256.Sum256([]byte(token)), dataDir: dataDir, newTicker: realTicker}
	s.health.ReadyWhenTried("RepositorySynced") // serves what it has once the first clone ended
	s.api = http.NewServeMux()
	s.api.HandleFunc("GET /_kigumi/manifest", s.handleManifest)
	s.api.HandleFunc("GET /_kigumi/health", s.handleHealth)
	s.initMetrics()
	s.api.HandleFunc("PUT /_kigumi/config", health.TakeConfig(s.handleConfig))
	s.api.HandleFunc("GET /_kigumi/cap/catalog-source.v1/documents", s.handleDocuments)
	s.api.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		writeError(w, http.StatusNotFound, "not_found", "no such endpoint")
	})
	return s
}

func realTicker(d time.Duration) (<-chan time.Time, func()) {
	t := time.NewTicker(d)
	return t.C, t.Stop
}

// Close stops the fetch loop and waits for it.
func (s *server) Close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stopLocked()
}

// stopLocked stops the current fetch loop, if any, and waits until it has
// returned, so that no git command still runs in its checkout.
func (s *server) stopLocked() {
	if s.cancel != nil {
		s.cancel()
		<-s.done
		s.cancel, s.done = nil, nil
	}
}

// ServeHTTP checks the bearer token on every request before routing.
func (s *server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !s.tokenOK(r) {
		w.Header().Set("WWW-Authenticate", "Bearer")
		writeError(w, http.StatusUnauthorized, "unauthorized", "missing or invalid plugin token")
		return
	}
	route.Named(s.api).ServeHTTP(w, r)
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
		URL      *string   `json:"url"`
		Branch   *string   `json:"branch"`
		Path     *string   `json:"path"`
		Include  *[]string `json:"include"`
		Exclude  *[]string `json:"exclude"`
		Interval *string   `json:"interval"`
		EditURL  *string   `json:"editUrl"`
		History  *bool     `json:"history"`
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		return nil, fmt.Errorf("invalid config: %w", err)
	}
	if dec.More() {
		return nil, errors.New("invalid config: trailing data")
	}
	if in.URL == nil || *in.URL == "" {
		return nil, errors.New("invalid config: url is required")
	}
	if err := validateURL(*in.URL); err != nil {
		return nil, err
	}
	c := &config{URL: *in.URL, Include: defaultInclude, Exclude: []string{}, Interval: defaultInterval, History: true}
	if in.History != nil {
		c.History = *in.History
	}
	if in.Branch != nil && *in.Branch != "" {
		b := *in.Branch
		if !branchRE.MatchString(b) || strings.HasPrefix(b, "-") || strings.Contains(b, "..") || strings.HasSuffix(b, "/") || strings.HasSuffix(b, ".lock") {
			return nil, fmt.Errorf("invalid branch %q: want a branch name such as main", b)
		}
		c.Branch = b
	}
	if in.Path != nil && *in.Path != "" {
		if err := validatePath(*in.Path); err != nil {
			return nil, err
		}
		c.Path = *in.Path
	}
	if in.Include != nil {
		if len(*in.Include) == 0 {
			return nil, errors.New("invalid config: include must not be empty")
		}
		if err := validatePatterns("include", *in.Include); err != nil {
			return nil, err
		}
		c.Include = *in.Include
	}
	if in.Exclude != nil {
		if err := validatePatterns("exclude", *in.Exclude); err != nil {
			return nil, err
		}
		c.Exclude = *in.Exclude
	}
	if in.Interval != nil {
		d, err := time.ParseDuration(*in.Interval)
		if err != nil || d < minInterval {
			return nil, fmt.Errorf("invalid interval %q: want a Go duration of at least 5s, such as 1m", *in.Interval)
		}
		c.Interval = d
	}
	if in.EditURL != nil && *in.EditURL != "" {
		if strings.Contains(*in.EditURL, "{branch}") && c.Branch == "" {
			return nil, errors.New("invalid editUrl: it uses {branch}, so set branch as well")
		}
		allowed := []string{"line"}
		if c.Branch != "" {
			allowed = append(allowed, "branch")
		}
		p, err := editurl.Parse(*in.EditURL, allowed...)
		if err != nil {
			return nil, fmt.Errorf("invalid editUrl: %w", err)
		}
		c.EditURL = p
	}
	return c, nil
}

// validatePath accepts a folder of the repository: relative, slash-separated
// and clean, so it cannot leave the checkout by name. Symlinks are checked
// when it is read.
func validatePath(p string) error {
	if strings.HasPrefix(p, "/") || strings.Contains(p, "\\") || pathpkg.Clean(p) != p || p == "." ||
		slices.Contains(strings.Split(p, "/"), "..") {
		return fmt.Errorf("invalid path %q: want a folder of the repository, such as catalog or services/payments", p)
	}
	return nil
}

// validateURL accepts the URL forms git understands that make sense here:
// https://, ssh://, file:// and scp-like user@host:path. The message never
// repeats the URL, which may hold credentials.
func validateURL(u string) error {
	for _, p := range []string{"https://", "ssh://", "file://"} {
		if strings.HasPrefix(u, p) && len(u) > len(p) {
			return nil
		}
	}
	if scpURLRE.MatchString(u) {
		return nil
	}
	return errors.New("invalid url: want https://, ssh://, file:// or user@host:path")
}

func validatePatterns(key string, patterns []string) error {
	for _, p := range patterns {
		if p == "" {
			return fmt.Errorf("invalid config: %s patterns must not be empty", key)
		}
		if err := validateGlob(p); err != nil {
			return fmt.Errorf("invalid config: %w", err)
		}
	}
	return nil
}

// applyConfig validates raw, stops the current fetch loop and starts one for
// the new config, which clones (or reuses a checkout) straight away and then
// fetches every interval. An invalid config changes nothing.
func (s *server) applyConfig(raw []byte) error {
	c, err := parseConfig(raw)
	if err != nil {
		return err
	}
	r := newRepo(c, s.dataDir)
	r.metrics = s.metrics
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})

	s.mu.Lock()
	s.stopLocked() // the new loop may use the same checkout
	s.cur, s.cancel, s.done = r, cancel, done
	ticks, stop := s.newTicker(c.Interval)
	s.mu.Unlock()

	slog.Info("catalog repository configured", "url", redact(c.URL), "branch", c.Branch, "dir", r.dir)
	go func() {
		defer close(done)
		defer stop()
		r.sync(ctx)
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticks:
				r.sync(ctx)
			}
		}
	}()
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

func (s *server) current() *repo {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cur
}

// ---- documents ----

// encodeAnswer builds the body and its strong ETag: the commit and a hash of
// the body, which changes with include, exclude and problems.
func encodeAnswer(commit string, docs []Document, probs []Problem) *answer {
	if docs == nil {
		docs = []Document{}
	}
	if probs == nil {
		probs = []Problem{}
	}
	body, _ := json.Marshal(map[string]any{"items": docs, "problems": probs})
	body = append(body, '\n')
	sum := sha256.Sum256(body)
	return &answer{body: body, etag: `"` + commit + "-" + hex.EncodeToString(sum[:8]) + `"`}
}

func (s *server) handleDocuments(w http.ResponseWriter, r *http.Request) {
	repo := s.current()
	if repo == nil {
		writeError(w, http.StatusServiceUnavailable, "source_unavailable", "not configured yet")
		return
	}
	a, errMsg := repo.answer()
	if a == nil {
		writeError(w, http.StatusServiceUnavailable, "source_unavailable", errMsg)
		return
	}
	w.Header().Set("ETag", a.etag)
	if etagMatches(r.Header.Get("If-None-Match"), a.etag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Write(a.body)
}

// etagMatches reports whether an If-None-Match header names etag.
func etagMatches(header, etag string) bool {
	for _, t := range strings.Split(header, ",") {
		if t = strings.TrimSpace(t); t == etag || t == "*" {
			return true
		}
	}
	return false
}

// handleHealth is 200 once the first clone has been tried, whether or not it
// worked: a failure shows through documents, as a problem in the catalog.
func (s *server) handleHealth(w http.ResponseWriter, r *http.Request) {
	repo := s.current()
	s.health.SetConfigured(repo != nil)
	if repo == nil {
		s.health.Remove("RepositorySynced")
	} else {
		switch tried, lastErr := repo.synced(); {
		case !tried:
			s.health.SetStatus("RepositorySynced", health.Unknown, "Cloning", "Cloning the repository for the first time")
		case lastErr != "":
			// It serves the files of the last fetch that worked, if any.
			s.health.Set("RepositorySynced", false, "FetchFailed", lastErr)
		default:
			s.health.Set("RepositorySynced", true, "Fetched", "")
		}
	}
	s.health.Write(w)
}

func (s *server) handleManifest(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.manifest())
}

// manifest is the plugin manifest core fetches from /_kigumi/manifest.
func (s *server) manifest() map[string]any {
	patterns := func(def []string, desc string) map[string]any {
		return map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "default": def, "description": desc}
	}
	include := patterns(defaultInclude, "Glob patterns relative to path; ** matches any number of directories")
	include["minItems"] = 1
	return map[string]any{
		"apiVersion":  "kigumi/v1",
		"telemetry":   map[string]any{"metrics": map[string]any{"prefix": metrics.Prefix(defaultPluginName)}},
		"name":        s.name,
		"version":     buildinfo.Version(),
		"description": "Catalog source: Backstage-compatible YAML files in a git repository",
		"title":       "Catalog from Git",
		"provides":    []string{"catalog-source.v1"},
		"runtime":     map[string]any{"localFs": true},
		"configSchema": map[string]any{
			"type":                 "object",
			"additionalProperties": false,
			"required":             []string{"url"},
			"properties": map[string]any{
				"url":      map[string]any{"type": "string", "description": "Repository to clone: https://, ssh://, file:// or user@host:path. Credentials come from git's own setup, not from here"},
				"branch":   map[string]any{"type": "string", "description": "Branch to follow; the remote's default branch when unset"},
				"path":     map[string]any{"type": "string", "description": "Folder of the repository to read, such as catalog; the whole repository when unset"},
				"include":  include,
				"exclude":  patterns([]string{}, "Glob patterns relative to path for files to skip even when included"),
				"interval": map[string]any{"type": "string", "default": "1m", "description": "How often to fetch, as a Go duration of at least 5s"},
				"editUrl":  map[string]any{"type": "string", "description": "Where a file is edited, as a pattern such as https://github.com/acme/catalog/edit/{branch}/{path}: {path} is the file in the repository, {branch} the branch (set branch to use it) and {line} where the entity starts"},
				"history":  map[string]any{"type": "boolean", "default": true, "description": "Keep the branch's commits (without old file contents), so the catalog shows when each entity's file was created and last changed, and by whom; false keeps only the latest commit"},
			},
		},
	}
}
