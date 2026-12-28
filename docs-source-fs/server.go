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
	"mime"
	"net/http"
	"os"
	"path"
	"strings"
	"sync"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/buildinfo"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/editurl"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/health"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/metrics"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/route"
)

// defaultPluginName is the plugin's name unless core configures another
// (KIGUMI_PLUGIN_NAME), which lets one binary run as several plugins.
const defaultPluginName = "docs-source-fs"

const (
	maxBodyBytes = 1 << 20
)

type config struct {
	Roots   map[string]*root
	Include []string
	Exclude []string
}

type server struct {
	health health.Conditions // its answer to GET /_kigumi/health
	name   string            // the configured plugin name
	token  [sha256.Size]byte // sha256 of the bearer token, compared in constant time
	api    *http.ServeMux

	mu  sync.Mutex
	cfg *config // nil until configured
}

func newServer(token string) *server {
	s := &server{name: defaultPluginName, token: sha256.Sum256([]byte(token))}
	s.api = http.NewServeMux()
	s.api.HandleFunc("GET /_kigumi/manifest", s.handleManifest)
	s.api.HandleFunc("GET /_kigumi/health", s.handleHealth)
	s.api.Handle("GET /_kigumi/metrics", metrics.Handler())
	s.api.HandleFunc("PUT /_kigumi/config", health.TakeConfig(s.handleConfig))
	s.api.HandleFunc("GET /_kigumi/cap/docs-source.v1/info", s.handleInfo)
	s.api.HandleFunc("GET /_kigumi/cap/docs-source.v1/tree", s.handleTree)
	s.api.HandleFunc("GET /_kigumi/cap/docs-source.v1/file", s.handleFile)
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

// writeSrcError answers a srcError as itself and anything else as a 404.
func writeSrcError(w http.ResponseWriter, err error) {
	var se *srcError
	if errors.As(err, &se) {
		writeError(w, se.status, se.code, se.msg)
		return
	}
	writeError(w, http.StatusNotFound, "source_not_found", err.Error())
}

// ---- config ----

func parseConfig(raw []byte) (*config, error) {
	var in struct {
		Roots   map[string]json.RawMessage `json:"roots"`
		Include *[]string                  `json:"include"`
		Exclude *[]string                  `json:"exclude"`
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		return nil, fmt.Errorf("invalid config: %w", err)
	}
	if dec.More() {
		return nil, errors.New("invalid config: trailing data")
	}
	if len(in.Roots) == 0 {
		return nil, errors.New("invalid config: roots is required: name at least one folder, such as {handbook: /srv/handbook}")
	}
	c := &config{Roots: map[string]*root{}, Include: defaultInclude, Exclude: defaultExclude}
	for name, raw := range in.Roots {
		if !rootNameRE.MatchString(name) {
			return nil, fmt.Errorf("invalid root name %q: want lowercase letters, digits, '.', '_' and '-', such as handbook", name)
		}
		r := &root{}
		var p string
		if err := json.Unmarshal(raw, &p); err == nil {
			r.Path = p
		} else {
			var obj struct {
				Path    string   `json:"path"`
				Exclude []string `json:"exclude"`
				EditURL *string  `json:"editUrl"`
			}
			dec := json.NewDecoder(bytes.NewReader(raw))
			dec.DisallowUnknownFields()
			if err := dec.Decode(&obj); err != nil {
				return nil, fmt.Errorf("invalid root %s: want a path or {path, exclude}: %w", name, err)
			}
			if err := validatePatterns("roots."+name+".exclude", obj.Exclude); err != nil {
				return nil, err
			}
			r.Path, r.Exclude = obj.Path, obj.Exclude
			if obj.EditURL != nil {
				p, err := editurl.Parse(*obj.EditURL)
				if err != nil {
					return nil, fmt.Errorf("invalid roots.%s.editUrl: %w", name, err)
				}
				r.Edit = p
			}
		}
		if r.Path == "" {
			return nil, fmt.Errorf("invalid root %s: path is required", name)
		}
		c.Roots[name] = r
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
	return c, nil
}

func validatePatterns(key string, patterns []string) error {
	for _, p := range patterns {
		if p == "" {
			return fmt.Errorf("invalid %s: empty pattern", key)
		}
		if err := validateGlob(p); err != nil {
			return fmt.Errorf("invalid %s: %w", key, err)
		}
	}
	return nil
}

// applyConfig validates raw and makes it current. A config replaces any
// earlier one; an invalid one changes nothing.
func (s *server) applyConfig(raw []byte) error {
	c, err := parseConfig(raw)
	if err != nil {
		return err
	}
	s.mu.Lock()
	s.cfg = c
	s.mu.Unlock()
	for name, r := range c.Roots {
		if _, err := os.Stat(r.Path); err != nil {
			slog.Warn("docs root is not readable yet", "root", name, "path", r.Path, "err", err)
		}
	}
	return nil
}

func (s *server) config() *config {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cfg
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

// ---- docs-source.v1 ----

func (s *server) handleInfo(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"schemes": []string{"fs"}})
}

// source resolves the request's source, or answers why not.
func (s *server) source(w http.ResponseWriter, r *http.Request) (*config, *folder, bool) {
	c := s.config()
	if c == nil {
		writeError(w, http.StatusServiceUnavailable, "source_unavailable", "not configured yet")
		return nil, nil, false
	}
	f, err := c.resolve(r.URL.Query().Get("source"))
	if err != nil {
		writeSrcError(w, err)
		return nil, nil, false
	}
	return c, f, true
}

func (s *server) handleTree(w http.ResponseWriter, r *http.Request) {
	c, f, ok := s.source(w, r)
	if !ok {
		return
	}
	files, revision, truncated, err := c.tree(f)
	if err != nil {
		writeSrcError(w, err)
		return
	}
	edit := f.editURL()
	// The ETag covers the edit link too, which a config change can move.
	sum := sha256.Sum256([]byte(revision + "\x00" + edit))
	etag := `"` + hex.EncodeToString(sum[:16]) + `"`
	w.Header().Set("ETag", etag)
	if etagMatches(r.Header.Get("If-None-Match"), etag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	if files == nil {
		files = []file{}
	}
	out := map[string]any{"revision": revision, "files": files}
	if truncated {
		out["truncated"] = true
	}
	if edit != "" {
		out["editUrl"] = edit
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *server) handleFile(w http.ResponseWriter, r *http.Request) {
	c, f, ok := s.source(w, r)
	if !ok {
		return
	}
	rel := r.URL.Query().Get("path")
	p, st, err := c.lookup(f, rel)
	if err != nil {
		writeSrcError(w, err)
		return
	}
	etag := fileETag(rel, st)
	w.Header().Set("ETag", etag)
	if etagMatches(r.Header.Get("If-None-Match"), etag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	fh, err := os.Open(p)
	if err != nil {
		writeError(w, http.StatusNotFound, "not_found", "no such file")
		return
	}
	defer fh.Close()
	w.Header().Set("Content-Type", contentType(rel))
	w.Header().Set("X-Content-Type-Options", "nosniff")
	io.Copy(w, io.LimitReader(fh, maxFileBytes))
}

// contentType guesses a file's media type from its extension.
func contentType(rel string) string {
	ext := strings.ToLower(path.Ext(rel))
	if ext == ".md" || ext == ".markdown" {
		return "text/markdown; charset=utf-8"
	}
	if t := mime.TypeByExtension(ext); t != "" {
		return t
	}
	return "application/octet-stream"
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
	s.health.SetConfigured(s.config() != nil)
	s.health.Write(w)
}

func (s *server) handleManifest(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.manifest())
}

// manifest is the plugin manifest core fetches from /_kigumi/manifest.
func (s *server) manifest() map[string]any {
	patterns := func(def []string, desc string) map[string]any {
		return map[string]any{"type": "array", "items": map[string]any{"type": "string", "minLength": 1}, "default": def, "description": desc}
	}
	include := patterns(defaultInclude, "Files to serve, as glob patterns relative to the root; ** matches any number of folders")
	include["minItems"] = 1
	return map[string]any{
		"apiVersion":  "kigumi/v1",
		"telemetry":   map[string]any{"metrics": map[string]any{}}, // the SDK's shared metrics only
		"name":        s.name,
		"version":     buildinfo.Version(),
		"description": "Docs source: documentation pages from folders the admin names",
		"title":       "Docs files",
		"provides":    []string{"docs-source.v1"},
		"runtime":     map[string]any{"localFs": true},
		"configSchema": map[string]any{
			"type":                 "object",
			"additionalProperties": false,
			"required":             []string{"roots"},
			"properties": map[string]any{
				"roots": map[string]any{
					"type": "object", "minProperties": 1,
					"description":   "The folders Documentation entities may point into, by name: fs:<name>/<folder>. Each is a path, or {path, exclude, editUrl}",
					"propertyNames": map[string]any{"pattern": rootNameRE.String()},
					"additionalProperties": map[string]any{
						"oneOf": []any{
							map[string]any{"type": "string", "minLength": 1},
							map[string]any{
								"type": "object", "additionalProperties": false, "required": []string{"path"},
								"properties": map[string]any{
									"path":    map[string]any{"type": "string", "minLength": 1, "description": "The folder on the host; use an absolute path"},
									"exclude": patterns([]string{}, "Added to exclude for this root"),
									"editUrl": map[string]any{"type": "string", "description": "Where the root's files are edited, when it is a checkout of a repository, as a pattern such as https://github.com/acme/handbook/edit/main/{path}: {path} is the file relative to the root"},
								},
							},
						},
					},
				},
				"include": include,
				"exclude": patterns(defaultExclude, "Files never to serve, even when included, as glob patterns relative to the root"),
			},
		},
	}
}
