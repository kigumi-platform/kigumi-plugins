package main

import (
	"bytes"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/buildinfo"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/editurl"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/health"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/metrics"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/route"
)

// defaultPluginName is the plugin's name unless core configures another
// (KIGUMI_PLUGIN_NAME), which lets one binary run as several plugins.
const defaultPluginName = "catalog-source-fs"

const (
	maxBodyBytes = 1 << 20
)

var defaultInclude = []string{"**/*.yaml", "**/*.yml"}

type config struct {
	Path    string
	Include []string
	Exclude []string
	EditURL *editurl.Pattern // where a file is edited; nil, nowhere
}

// answer is a documents answer as sent: the JSON body and its ETag.
type answer struct {
	body []byte
	etag string
}

type server struct {
	health health.Conditions // its answer to GET /_kigumi/health
	name   string            // the configured plugin name
	token  [sha256.Size]byte // sha256 of the bearer token, compared in constant time
	api    *http.ServeMux

	configured atomic.Bool // apart from mu, which a read of many files holds long
	// mu serialises reads of path; the fields below belong to the current config.
	mu       sync.Mutex
	cfg      *config
	lastScan []fileInfo // the scan last read in full
	last     *answer    // the answer for lastScan; nil until path was read once
}

func newServer(token string) *server {
	s := &server{name: defaultPluginName, token: sha256.Sum256([]byte(token))}
	s.api = http.NewServeMux()
	s.api.HandleFunc("GET /_kigumi/manifest", s.handleManifest)
	s.api.HandleFunc("GET /_kigumi/health", s.handleHealth)
	s.api.Handle("GET /_kigumi/metrics", metrics.Handler())
	s.api.HandleFunc("PUT /_kigumi/config", health.TakeConfig(s.handleConfig))
	s.api.HandleFunc("GET /_kigumi/cap/catalog-source.v1/documents", s.handleDocuments)
	s.api.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		writeError(w, http.StatusNotFound, "not_found", "no such endpoint")
	})
	return s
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
		Path    *string   `json:"path"`
		Include *[]string `json:"include"`
		Exclude *[]string `json:"exclude"`
		EditURL *string   `json:"editUrl"`
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		return nil, fmt.Errorf("invalid config: %w", err)
	}
	if dec.More() {
		return nil, errors.New("invalid config: trailing data")
	}
	if in.Path == nil || *in.Path == "" {
		return nil, errors.New("invalid config: path is required")
	}
	c := &config{Path: *in.Path, Include: defaultInclude, Exclude: []string{}}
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
	if in.EditURL != nil && *in.EditURL != "" {
		p, err := editurl.Parse(*in.EditURL, "line")
		if err != nil {
			return nil, fmt.Errorf("invalid editUrl: %w", err)
		}
		c.EditURL = p
	}
	return c, nil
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

// applyConfig validates raw and makes it current. A config replaces any
// earlier one; an invalid one changes nothing. Path is read on each
// documents call, not here.
func (s *server) applyConfig(raw []byte) error {
	c, err := parseConfig(raw)
	if err != nil {
		return err
	}
	s.mu.Lock()
	s.cfg, s.lastScan, s.last = c, nil, nil
	s.configured.Store(true)
	s.mu.Unlock()
	if _, err := os.Stat(c.Path); err != nil {
		slog.Warn("catalog path is not readable yet", "path", c.Path, "err", err)
	}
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

// ---- documents ----

// documents returns the answer for the current state of path. Files are read
// again only when the scan (paths, sizes, modification times) changed. When
// path is unusable after an earlier read, the last documents are kept and the
// failure is a problem; before any read it is an error.
func (s *server) documents() (*answer, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cfg == nil {
		return nil, errors.New("not configured yet")
	}
	c := s.cfg
	res, err := scanFiles(c.Path, c.Include, c.Exclude)
	if err != nil {
		msg := pathError(c.Path, err)
		if s.last == nil {
			return nil, errors.New(msg)
		}
		var prev struct {
			Items    []Document `json:"items"`
			Problems []Problem  `json:"problems"`
		}
		json.Unmarshal(s.last.body, &prev)
		return encodeAnswer(prev.Items, []Problem{{Location: "", Line: 0, Message: msg}}), nil
	}
	if s.last != nil && slices.Equal(res.files, s.lastScan) {
		return s.last, nil
	}
	docs, probs := readScanned(c.Path, res)
	if c.EditURL != nil {
		for i := range docs {
			docs[i].EditURL = c.EditURL.Expand(docs[i].Location, map[string]string{"line": strconv.Itoa(docs[i].Line)})
		}
	}
	slog.Info("read catalog files", "path", c.Path, "files", len(res.files), "documents", len(docs), "problems", len(probs))
	s.lastScan, s.last = res.files, encodeAnswer(docs, probs)
	return s.last, nil
}

// encodeAnswer builds the body and its strong ETag, a hash of the body.
func encodeAnswer(docs []Document, probs []Problem) *answer {
	if docs == nil {
		docs = []Document{}
	}
	if probs == nil {
		probs = []Problem{}
	}
	body, _ := json.Marshal(map[string]any{"items": docs, "problems": probs})
	body = append(body, '\n')
	sum := sha256.Sum256(body)
	return &answer{body: body, etag: `"` + hex.EncodeToString(sum[:16]) + `"`}
}

func (s *server) handleDocuments(w http.ResponseWriter, r *http.Request) {
	a, err := s.documents()
	if err != nil {
		slog.WarnContext(r.Context(), "cannot read catalog documents", "err", err)
		writeError(w, http.StatusServiceUnavailable, "source_unavailable", err.Error())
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

func (s *server) handleHealth(w http.ResponseWriter, r *http.Request) {
	s.health.SetConfigured(s.configured.Load())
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
		"telemetry":   map[string]any{"metrics": map[string]any{}}, // the SDK's shared metrics only
		"name":        s.name,
		"version":     buildinfo.Version(),
		"description": "Catalog source: Backstage-compatible YAML files in a directory",
		"title":       "Catalog files",
		"provides":    []string{"catalog-source.v1"},
		"runtime":     map[string]any{"localFs": true},
		"configSchema": map[string]any{
			"type":                 "object",
			"additionalProperties": false,
			"required":             []string{"path"},
			"properties": map[string]any{
				"path":    map[string]any{"type": "string", "description": "Directory to read catalog files from; an absolute path is recommended"},
				"include": include,
				"exclude": patterns([]string{}, "Glob patterns relative to path for files to skip even when included"),
				"editUrl": map[string]any{"type": "string", "description": "Where a file is edited, when path is a checkout of a repository, as a pattern such as https://github.com/acme/catalog/edit/main/{path}: {path} is the file relative to path and {line} where the entity starts"},
			},
		},
	}
}
