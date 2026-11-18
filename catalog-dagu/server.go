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
	"net/url"
	"regexp"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/authz"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/entitymatch"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/entitytemplate"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/workflowruns"
)

// defaultPluginName is the plugin's name unless core configures another
// (KIGUMI_PLUGIN_NAME), which lets one binary run as several plugins.
const defaultPluginName = "catalog-dagu"

const (
	pluginVersion = "0.1.0"
	defaultPrefix = "/catalog-dagu"
	maxBodyBytes  = 1 << 20
	capability    = "catalog-entity-ui.v1"
	maxLabels     = 10
	daguTimeout   = 5 * time.Second

	permRunRead = workflowruns.PermRunRead

	defaultRefresh        = 15 * time.Second
	defaultRunningRefresh = 5 * time.Second
)

// Dagu's own rules for label keys (at most 63 characters); values are
// checked when an entity's labels are built (see labels.go).
var labelKeyRE = regexp.MustCompile(`^[a-z0-9][a-z0-9_.-]{0,62}$`)

// config is the plugin's configuration from kigumi.yml.
type config struct {
	// URL is where the plugin reaches Dagu's API; ExternalURL is where users
	// reach Dagu, for links to runs, URL when not set.
	URL         string `json:"url"`
	ExternalURL string `json:"externalUrl"`
	// TokenFile holds a Dagu API key, read on each request so it can be
	// rotated in place. A viewer key is enough.
	TokenFile string `json:"tokenFile"`
	// ActionsTokenFile holds the Dagu API key for run actions (stop,
	// retry, run again, delete), read on each action. Without it there are
	// no actions. Dagu's operator role can do all but delete, which needs
	// developer.
	ActionsTokenFile string `json:"actionsTokenFile"`
	// Labels are the Dagu labels an entity's runs carry, each a template of
	// the entity's fields (see labels.go).
	Labels map[string]string `json:"labels"`
	// KindLabels are the labels of the entities of a kind, lowercase, in
	// place of Labels.
	KindLabels map[string]map[string]string `json:"kindLabels"`
	// Match selects the entities that get the card and tab, as an extension
	// match of catalog-entity-ui.v1. Components when not set.
	Match *entitymatch.Match `json:"match"`
	// Refresh is how often the card and tab ask again for runs, and
	// RunningRefresh how often while one they show is running or waiting;
	// 0 never. Go durations: "15s", "5m".
	Refresh        *string `json:"refresh"`
	RunningRefresh *string `json:"runningRefresh"`

	labels     []label            // Labels, read and sorted by key
	kindLabels map[string][]label // KindLabels, the same
	refresh    refresh
}

// labelsOf is the labels of e's runs.
func (c *config) labelsOf(e *entity) []label {
	if l, ok := c.kindLabels[strings.ToLower(e.Kind)]; ok {
		return l
	}
	return c.labels
}

// refresh holds Refresh and RunningRefresh in seconds, for the elements.
type refresh struct {
	Idle    int `json:"idle"`
	Running int `json:"running"`
}

// readConfig checks raw and reads its templates.
func readConfig(raw []byte) (*config, error) {
	if t := bytes.TrimSpace(raw); len(t) == 0 || t[0] != '{' {
		return nil, errors.New("invalid config: a JSON object is required")
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var c config
	if err := dec.Decode(&c); err != nil {
		return nil, fmt.Errorf("invalid config: %w", err)
	}
	if dec.More() {
		return nil, errors.New("invalid config: trailing data")
	}
	var err error
	if c.URL, err = baseURL("url", c.URL); err != nil {
		return nil, err
	}
	if c.ExternalURL == "" {
		c.ExternalURL = c.URL
	} else if c.ExternalURL, err = baseURL("externalUrl", c.ExternalURL); err != nil {
		return nil, err
	}
	if c.labels, err = readLabels("labels", c.Labels); err != nil {
		return nil, err
	}
	c.kindLabels = map[string][]label{}
	for kind, labels := range c.KindLabels {
		if kind != strings.ToLower(kind) {
			return nil, fmt.Errorf("invalid config: kindLabels: %q: a lowercase kind is required", kind)
		}
		if c.kindLabels[kind], err = readLabels("kindLabels."+kind, labels); err != nil {
			return nil, err
		}
	}
	if c.refresh.Idle, err = seconds("refresh", c.Refresh, defaultRefresh); err != nil {
		return nil, err
	}
	if c.refresh.Running, err = seconds("runningRefresh", c.RunningRefresh, defaultRunningRefresh); err != nil {
		return nil, err
	}
	if c.Match == nil {
		c.Match = &entitymatch.Match{Kinds: []string{"component"}}
	}
	if err := c.Match.Check(); err != nil {
		return nil, fmt.Errorf("invalid config: match.%w", err)
	}
	return &c, nil
}

// readLabels reads the label templates of the config key name.
func readLabels(name string, templates map[string]string) ([]label, error) {
	switch n := len(templates); {
	case n == 0:
		return nil, fmt.Errorf("invalid config: %s: at least one label is required", name)
	case n > maxLabels:
		return nil, fmt.Errorf("invalid config: %s: at most %d", name, maxLabels)
	}
	var out []label
	for key, tmpl := range templates {
		if !labelKeyRE.MatchString(key) {
			return nil, fmt.Errorf("invalid config: %s: %q is not a Dagu label key (lowercase letters, digits, '_', '.', '-', at most 63)", name, key)
		}
		t, err := entitytemplate.Parse(tmpl)
		if err != nil {
			return nil, fmt.Errorf("invalid config: %s.%s: %v", name, key, err)
		}
		out = append(out, label{key, t})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].key < out[j].key })
	return out, nil
}

// seconds reads a refresh interval: 0, or from a second to an hour.
func seconds(field string, s *string, def time.Duration) (int, error) {
	d := def
	if s != nil {
		var err error
		if d, err = time.ParseDuration(*s); err != nil || d != 0 && (d < time.Second || d > time.Hour) {
			return 0, fmt.Errorf("invalid config: %s: want 0s, or a duration from 1s to 1h such as \"15s\" or \"5m\"", field)
		}
	}
	return int(d / time.Second), nil
}

// baseURL checks an http(s) URL without query or fragment and drops its
// trailing slash.
func baseURL(field, s string) (string, error) {
	u, err := url.Parse(s)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", fmt.Errorf("invalid config: %s: an http or https URL without query or fragment is required", field)
	}
	return strings.TrimRight(s, "/"), nil
}

// extensionsFor is the catalog-entity-ui.v1 answer for c: the runs card,
// and the Runs tab with every run. Both are plain markup, drawn with
// the page's kit. withNot says the catalog applies not; one that does not
// gets neither when the match has a not, which it would ignore.
func extensionsFor(c *config, withNot bool) extensionsAnswer {
	if !withNot && len(c.Match.Not) > 0 {
		return answer(mustJSON(map[string]any{"items": []any{}}), true)
	}
	return answer(mustJSON(map[string]any{"items": []any{
		map[string]any{
			"id":        "runs",
			"title":     "Workflow runs",
			"placement": "card",
			"module":    "/assets/runs.js",
			"element":   "catalog-dagu-runs",
			"match":     c.Match,
			"kit":       true,
			"presence":  true,
		},
		map[string]any{
			"id":        "workflows",
			"title":     "Runs",
			"placement": "tab",
			"module":    "/assets/runs.js",
			"element":   "catalog-dagu-workflows",
			"match":     c.Match,
			"kit":       true,
			"presence":  true,
		},
	}}), false)
}

// extensionsAnswer is an answer to the catalog's extensions call.
type extensionsAnswer struct {
	body     []byte
	etag     string
	withheld bool // the card and tab are left out: their match has not, which the catalog does not apply
}

func answer(body []byte, withheld bool) extensionsAnswer {
	sum := sha256.Sum256(body)
	return extensionsAnswer{body, `"` + hex.EncodeToString(sum[:8]) + `"`, withheld}
}

func mustJSON(v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return b
}

// state is what the current config makes: the config and the extension
// answers, for a catalog without and with not.
type state struct {
	cfg      *config
	answers  [2]extensionsAnswer
	withheld sync.Once // logs that the extensions are withheld from a catalog without not
}

type server struct {
	name  string            // the configured plugin name
	token [sha256.Size]byte // sha256 of the bearer token, compared in constant time
	mux   *http.ServeMux
	state atomic.Pointer[state]

	// core is core's local URL for catalog.v1 calls; coreToken our token.
	core      string
	coreToken string
	client    *http.Client
	// authz asks permission.v1 through core; Core is set with core.
	authz authz.Client
}

func newServer(token string) *server {
	s := &server{name: defaultPluginName, token: sha256.Sum256([]byte(token)), coreToken: token, client: &http.Client{Timeout: daguTimeout}}
	s.authz.Token = token
	s.mux = http.NewServeMux()
	s.mux.HandleFunc("GET /_kigumi/manifest", s.handleManifest)
	s.mux.HandleFunc("GET /_kigumi/health", s.handleHealth)
	s.mux.HandleFunc("PUT /_kigumi/config", s.handleConfig)
	s.mux.HandleFunc("GET /_kigumi/cap/"+capability+"/extensions", s.handleExtensions)
	s.mux.HandleFunc("GET /_kigumi/cap/"+capability+"/presence", s.handlePresence)
	s.mux.HandleFunc("/_kigumi/", func(w http.ResponseWriter, r *http.Request) {
		writeError(w, http.StatusNotFound, "not_found", "no such endpoint")
	})
	s.mux.HandleFunc("/", s.serveUI)
	return s
}

// ServeHTTP checks the bearer token on every request before routing.
func (s *server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !s.tokenOK(r) {
		w.Header().Set("WWW-Authenticate", "Bearer")
		writeError(w, http.StatusUnauthorized, "unauthorized", "missing or invalid plugin token")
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

func writeError(w http.ResponseWriter, code int, errCode, msg string) {
	writeJSON(w, code, map[string]any{"error": map[string]string{"code": errCode, "message": msg}})
}

// applyConfig checks raw and makes it the current config.
func (s *server) applyConfig(raw []byte) error {
	c, err := readConfig(raw)
	if err != nil {
		return err
	}
	s.state.Store(&state{cfg: c, answers: [2]extensionsAnswer{extensionsFor(c, false), extensionsFor(c, true)}})
	s.authz.Reset()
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
	if s.state.Load() == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"status": "not configured"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

// handleExtensions answers with no extensions until the plugin is
// configured.
func (s *server) handleExtensions(w http.ResponseWriter, r *http.Request) {
	st := s.state.Load()
	if st == nil {
		writeJSON(w, http.StatusOK, map[string]any{"items": []any{}})
		return
	}
	ans := st.answers[0]
	if entitymatch.Supports(r, "not") {
		ans = st.answers[1]
	}
	if ans.withheld {
		st.withheld.Do(func() {
			slog.WarnContext(r.Context(), "runs card and tab left out: match has not, which the catalog does not apply; upgrade the catalog")
		})
	}
	h := w.Header()
	h.Set("Vary", entitymatch.Header)
	h.Set("ETag", ans.etag)
	if r.Header.Get("If-None-Match") == ans.etag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	h.Set("Content-Type", "application/json")
	w.Write(ans.body)
}

// labelsSchema is the schema of a set of Dagu run labels, described by desc.
func labelsSchema(desc string) map[string]any {
	return map[string]any{
		"description":          desc,
		"type":                 "object",
		"minProperties":        1,
		"maxProperties":        maxLabels,
		"propertyNames":        map[string]any{"pattern": labelKeyRE.String()},
		"additionalProperties": map[string]any{"type": "string", "minLength": 1},
	}
}

func (s *server) handleManifest(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.manifest())
}

// manifest is the plugin manifest core fetches from /_kigumi/manifest.
func (s *server) manifest() map[string]any {
	return map[string]any{
		"apiVersion":  "kigumi/v1",
		"name":        s.name,
		"version":     pluginVersion,
		"description": "Dagu workflow runs on catalog entities: a card on the Overview and a Workflows tab",
		"title":       "Workflow runs",
		"provides":    []string{capability},
		"requires":    []string{"catalog.v1"},
		"optional":    []string{"permission.v1"},
		"mount":       defaultPrefix,
		"public":      []string{"/assets/"}, // the elements, loaded by sandboxed frames
		"api":         map[string]any{"openapi": "/openapi.yml"},
		"permissions": []map[string]string{
			{"name": permRunRead, "description": "See the workflow runs of a catalog entity", "resource": "catalog-entity"},
			{"name": permRunStart, "description": "Retry a workflow run of a catalog entity, or run it again; checked with the run's context labels, target, fields and entities (see README)", "resource": "catalog-entity"},
			{"name": permRunStop, "description": "Stop a running workflow run of a catalog entity, or cancel a queued one; checked with the run's context (see README)", "resource": "catalog-entity"},
			{"name": permRunDelete, "description": "Delete a finished workflow run of a catalog entity; checked with the run's context (see README)", "resource": "catalog-entity"},
			{"name": permLogRead, "description": "Read the logs of a workflow run of a catalog entity", "resource": "catalog-entity"},
		},
		"configSchema": map[string]any{
			"type":                 "object",
			"additionalProperties": false,
			"required":             []string{"url", "labels"},
			"properties": map[string]any{
				"url":              map[string]any{"type": "string", "pattern": "^https?://", "description": "Dagu's base URL, as kigumi reaches it"},
				"externalUrl":      map[string]any{"type": "string", "pattern": "^https?://", "description": "Dagu's address for users, when it differs from url; default url"},
				"tokenFile":        map[string]any{"type": "string", "minLength": 1, "description": "File with a Dagu API key for reading runs (viewer role); read on every call, so it can be rotated in place"},
				"actionsTokenFile": map[string]any{"type": "string", "minLength": 1, "description": "File with a Dagu API key for actions (operator, or developer to delete); unset, no actions"},
				"refresh":          map[string]any{"type": "string", "minLength": 1, "description": "How often an open page checks for new runs, as a Go duration, default 15s; 0s turns it off"},
				"runningRefresh":   map[string]any{"type": "string", "minLength": 1, "description": "How often an open page checks while a run is going, as a Go duration, default 5s"},
				"labels":           labelsSchema("Labels an entity's runs carry, 1 to 10; each value a template such as \"{name}\" or \"{labels.env}\" of the entity's fields: name, namespace, kind, spec.<path>, labels.<key> or annotations.<key>"),
				"kindLabels": map[string]any{
					"description":          "Labels for entities of one kind, by kind, in place of labels",
					"type":                 "object",
					"additionalProperties": labelsSchema("Labels the runs of entities of this kind carry"),
				},
				"match": entitymatch.Schema("The entities that get the runs card and tab; components when not set"),
			},
		},
	}
}
