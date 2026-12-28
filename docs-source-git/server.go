package main

import (
	"bytes"
	"cmp"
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
	"path/filepath"
	"sort"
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
const defaultPluginName = "docs-source-git"

const (
	maxBodyBytes    = 1 << 20
	maxFiles        = 10000 // a tree lists at most this many files
	defaultInterval = time.Minute
	minInterval     = 5 * time.Second
)

// maxFileBytes is the largest file served; clones leave larger blobs out. A
// variable for the tests.
var maxFileBytes = 8 << 20

type config struct {
	Allowed  []rule
	Include  []string
	Exclude  []string
	Interval time.Duration
	hash     string // of the patterns, part of every revision
}

type server struct {
	health  health.Conditions // its answer to GET /_kigumi/health
	metrics *gitMetrics       // see metrics.go

	name  string            // the configured plugin name
	token [sha256.Size]byte // sha256 of the bearer token, compared in constant time
	api   *http.ServeMux
	git   *gitEnv
	repos *clones

	mu  sync.Mutex
	cfg *config // nil until configured
}

func newServer(token, dataDir string) *server {
	g, err := newGitEnv(filepath.Join(dataDir, "home"))
	if err != nil {
		slog.Error("cannot make git's home", "err", err)
	}
	s := &server{name: defaultPluginName, token: sha256.Sum256([]byte(token)), git: g, repos: &clones{dir: filepath.Join(dataDir, "repos"), all: map[string]*clone{}}}
	s.health.ReadyWhen(health.Configured) // a repository that fails serves what it had
	s.api = http.NewServeMux()
	s.api.HandleFunc("GET /_kigumi/manifest", s.handleManifest)
	s.api.HandleFunc("GET /_kigumi/health", s.handleHealth)
	s.initMetrics()
	s.api.HandleFunc("PUT /_kigumi/config", health.TakeConfig(s.handleConfig))
	s.api.HandleFunc("GET /_kigumi/cap/docs-source.v1/info", s.handleInfo)
	s.api.HandleFunc("GET /_kigumi/cap/docs-source.v1/tree", s.handleTree)
	s.api.HandleFunc("GET /_kigumi/cap/docs-source.v1/file", s.handleFile)
	s.api.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		writeError(w, http.StatusNotFound, "not_found", "no such endpoint")
	})
	return s
}

// Close does nothing yet: fetches stop with their own timeouts.
func (s *server) Close() {}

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

// writeSrcError answers a srcError as itself and anything else as a 502.
func writeSrcError(w http.ResponseWriter, r *http.Request, err error) {
	var se *srcError
	if errors.As(err, &se) {
		writeError(w, se.status, se.code, se.msg)
		return
	}
	slog.WarnContext(r.Context(), "docs source unreachable", "err", err)
	writeError(w, http.StatusServiceUnavailable, "source_unreachable", err.Error())
}

// ---- config ----

func parseConfig(raw []byte) (*config, error) {
	var in struct {
		Allowed  []rule    `json:"allowed"`
		Include  *[]string `json:"include"`
		Exclude  *[]string `json:"exclude"`
		Interval string    `json:"interval"`
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		return nil, fmt.Errorf("invalid config: %w", err)
	}
	if dec.More() {
		return nil, errors.New("invalid config: trailing data")
	}
	if len(in.Allowed) == 0 {
		return nil, errors.New("invalid config: allowed is required: name at least one host, such as {host: github.com, repos: [my-org/*]}")
	}
	c := &config{Allowed: in.Allowed, Include: defaultInclude, Exclude: defaultExclude, Interval: defaultInterval}
	for i := range c.Allowed {
		ru := &c.Allowed[i]
		key := fmt.Sprintf("allowed[%d]", i)
		ru.Host = strings.ToLower(ru.Host)
		if !hostRE.MatchString(ru.Host) {
			return nil, fmt.Errorf("invalid %s.host %q: want a host such as github.com, *.example.com (its subdomains) or *, with an optional :port", key, ru.Host)
		}
		if err := validatePatterns(key+".repos", ru.Repos); err != nil {
			return nil, err
		}
		if err := validatePatterns(key+".exclude", ru.Exclude); err != nil {
			return nil, err
		}
		if ru.EditURL != "" {
			p, err := editurl.Parse(ru.EditURL, "repo", "ref")
			if err != nil {
				return nil, fmt.Errorf("invalid %s.editUrl: %w", key, err)
			}
			ru.edit = p
		}
		if cr := ru.Credentials; cr != nil {
			if ru.AllowHTTP {
				return nil, fmt.Errorf("invalid %s: credentials are never sent over http; drop allowHttp", key)
			}
			if cr.Username == "" {
				cr.Username = "x-access-token"
			}
			if !filepath.IsAbs(cr.TokenFile) {
				return nil, fmt.Errorf("invalid %s.credentials.tokenFile: an absolute path is required", key)
			}
			if st, err := os.Stat(cr.TokenFile); err != nil || !st.Mode().IsRegular() {
				return nil, fmt.Errorf("invalid %s.credentials.tokenFile: cannot read %s", key, cr.TokenFile)
			}
		}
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
	if in.Interval != "" {
		d, err := time.ParseDuration(in.Interval)
		if err != nil || d < minInterval {
			return nil, fmt.Errorf("invalid interval %q: want a duration of at least 5s, such as 1m", in.Interval)
		}
		c.Interval = d
	}
	b, _ := json.Marshal([]any{c.Allowed, c.Include, c.Exclude})
	sum := sha256.Sum256(b)
	c.hash = hex.EncodeToString(sum[:6])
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
	writeJSON(w, http.StatusOK, map[string]any{"schemes": []string{"git"}})
}

// listing is what a source serves: its files, by path relative to its
// folder, and the revision they are at.
type listing struct {
	revision  string
	files     []entry // paths relative to the folder, sorted
	truncated bool
	editURL   string // the contract's pattern for the files, "" for none
}

// list reads the request's source at its current commit.
func (s *server) list(w http.ResponseWriter, r *http.Request) (*config, *repo, *clone, *listing, bool) {
	c := s.config()
	if c == nil || s.git == nil {
		writeError(w, http.StatusServiceUnavailable, "source_unavailable", "not configured yet")
		return nil, nil, nil, nil, false
	}
	rp, err := c.parse(r.URL.Query().Get("source"))
	if err != nil {
		writeSrcError(w, r, err)
		return nil, nil, nil, nil, false
	}
	cl := s.repos.get(rp)
	commit, branch, err := cl.current(r.Context(), rp, s.git, c.Interval)
	if err != nil {
		writeSrcError(w, r, err)
		return nil, nil, nil, nil, false
	}
	if rp.sub != "" && !s.git.dirExists(r.Context(), cl.dir, commit, rp.sub) {
		writeError(w, http.StatusNotFound, "source_not_found", "no folder "+rp.sub+" in the repository")
		return nil, nil, nil, nil, false
	}
	es, err := s.git.files(r.Context(), cl.dir, commit, rp.sub)
	if err != nil {
		writeSrcError(w, r, err)
		return nil, nil, nil, nil, false
	}
	l := &listing{}
	for _, e := range es {
		rel := e.path
		if rp.sub != "" {
			rel = strings.TrimPrefix(e.path, rp.sub+"/")
		}
		if hidden(rel) || !c.admits(rp.rule, e.path) {
			continue
		}
		e.path = rel
		l.files = append(l.files, e)
	}
	sort.Slice(l.files, func(i, j int) bool { return l.files[i].path < l.files[j].path })
	if len(l.files) > maxFiles {
		l.files, l.truncated = l.files[:maxFiles], true
	}
	sum := sha256.Sum256([]byte(commit + "\x00" + rp.sub + "\x00" + c.hash))
	l.revision = hex.EncodeToString(sum[:16])
	if ref := cmp.Or(rp.ref, branch); rp.rule.edit != nil && ref != "" {
		prefix := ""
		if rp.sub != "" {
			prefix = rp.sub + "/"
		}
		l.editURL = rp.rule.edit.Bind(prefix, map[string]string{"repo": rp.name, "ref": ref})
	}
	return c, rp, cl, l, true
}

// hidden reports whether a path has a hidden part.
func hidden(p string) bool {
	for _, seg := range strings.Split(p, "/") {
		if strings.HasPrefix(seg, ".") {
			return true
		}
	}
	return false
}

func (s *server) handleTree(w http.ResponseWriter, r *http.Request) {
	_, _, _, l, ok := s.list(w, r)
	if !ok {
		return
	}
	etag := `"` + l.revision + `"`
	w.Header().Set("ETag", etag)
	if etagMatches(r.Header.Get("If-None-Match"), etag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	type file struct {
		Path string `json:"path"`
		Size int64  `json:"size"`
	}
	files := []file{}
	for _, e := range l.files {
		files = append(files, file{e.path, e.size})
	}
	out := map[string]any{"revision": l.revision, "files": files}
	if l.truncated {
		out["truncated"] = true
	}
	if l.editURL != "" {
		out["editUrl"] = l.editURL
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *server) handleFile(w http.ResponseWriter, r *http.Request) {
	rel := r.URL.Query().Get("path")
	if !cleanRel(rel) {
		writeError(w, http.StatusBadRequest, "bad_path", "the path must be a plain relative path, without .., empty or hidden parts")
		return
	}
	_, _, cl, l, ok := s.list(w, r)
	if !ok {
		return
	}
	i := sort.Search(len(l.files), func(i int) bool { return l.files[i].path >= rel })
	if i == len(l.files) || l.files[i].path != rel {
		writeError(w, http.StatusNotFound, "not_found", "no such file")
		return
	}
	e := l.files[i]
	etag := `"` + e.oid + `"`
	w.Header().Set("ETag", etag)
	if etagMatches(r.Header.Get("If-None-Match"), etag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	b, err := s.git.blob(r.Context(), cl.dir, e.oid)
	if err != nil {
		writeError(w, http.StatusNotFound, "not_found", "no such file")
		return
	}
	w.Header().Set("Content-Type", contentType(rel))
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Write(b)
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
	// Repositories are fetched as documents ask for them: one that fails
	// serves what it had, so this is for admins only.
	switch failed, total, first := s.repos.failing(); {
	case failed > 0:
		s.health.Set("RepositoriesSynced", false, "FetchFailed", fmt.Sprintf("%d of %d repositories failed to fetch: %v", failed, total, first))
	default:
		s.health.Set("RepositoriesSynced", true, "Fetched", fmt.Sprintf("%d repositories in use", total))
	}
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
	include := patterns(defaultInclude, "Files to serve, as glob patterns relative to the repository; ** matches any number of folders")
	include["minItems"] = 1
	return map[string]any{
		"apiVersion":  "kigumi/v1",
		"telemetry":   map[string]any{"metrics": map[string]any{"prefix": metrics.Prefix(defaultPluginName)}},
		"name":        s.name,
		"version":     buildinfo.Version(),
		"description": "Docs source: documentation pages from the git repositories the admin allows",
		"title":       "Docs from Git",
		"provides":    []string{"docs-source.v1"},
		"configSchema": map[string]any{
			"type":                 "object",
			"additionalProperties": false,
			"required":             []string{"allowed"},
			"properties": map[string]any{
				"allowed": map[string]any{
					"type": "array", "minItems": 1,
					"description": "The repositories Documentation entities may point at, as git:<URL>#<folder>; the first rule that matches applies",
					"items": map[string]any{
						"type": "object", "additionalProperties": false, "required": []string{"host"},
						"properties": map[string]any{
							"host":      map[string]any{"type": "string", "pattern": hostRE.String(), "description": "github.com, *.example.com (its subdomains) or * (any host); with :port for another port"},
							"repos":     patterns([]string{}, "Repositories on the host, such as my-org/*; all when empty"),
							"exclude":   patterns([]string{}, "Added to exclude for these repositories"),
							"allowHttp": map[string]any{"type": "boolean", "default": false, "description": "Also allow http:// URLs, without TLS"},
							"editUrl":   map[string]any{"type": "string", "description": "Where the repositories' files are edited, as a pattern such as https://github.com/{repo}/edit/{ref}/{path}: {repo} is the repository's path, {ref} the source's ref or else the default branch, and {path} the file in the repository"},
							"credentials": map[string]any{
								"description": "HTTPS credentials sent only to the repositories this rule matches; without them repositories are read anonymously. Not with allowHttp",
								"type":        "object", "additionalProperties": false, "required": []string{"tokenFile"},
								"properties": map[string]any{
									"username":  map[string]any{"type": "string", "default": "x-access-token", "description": "User name sent with the token; GitLab wants oauth2"},
									"tokenFile": map[string]any{"type": "string", "minLength": 1, "description": "Absolute path of a file holding the token"},
								},
							},
						},
					},
				},
				"include":  include,
				"exclude":  patterns(defaultExclude, "Files never to serve, even when included, as glob patterns relative to the repository"),
				"interval": map[string]any{"type": "string", "default": "1m", "description": "How long a fetched repository is used before it is fetched again; at least 5s"},
			},
		},
	}
}
