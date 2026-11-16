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
	"sort"
	"strings"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/authz"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/catalog"
)

// defaultPluginName is the plugin's name unless core configures another
// (KIGUMI_PLUGIN_NAME), which lets one binary run as several plugins.
const defaultPluginName = "workflow-dagu"

const (
	pluginVersion = "0.1.0"
	maxBodyBytes  = 1 << 20
	capability    = "workflow.v1"
	maxLabels     = 10
	daguTimeout   = 10 * time.Second

	// startedByLabel names who started a run; it is not the operator's to set.
	startedByLabel = "started-by"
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
	// TokenFile holds a Dagu API key, read on each call so it can be rotated
	// in place. It needs Dagu's operator role, to start runs.
	TokenFile string `json:"tokenFile"`
	// Labels are the Dagu labels every run gets, each a template of the
	// Workflow entity's fields (see labels.go). They replace a Workflow's
	// own labels of the same key. catalog-dagu finds the entity's runs by
	// them, so its config should have the same ones.
	Labels map[string]string `json:"labels"`
	// EntityLabels are the labels catalog-dagu finds an entity's runs by. A
	// run started for an entity, with all of them, is linked there.
	EntityLabels map[string]string `json:"entityLabels"`
	// Notify is how runs are told of through notify.v1 (see watch.go).
	Notify notifyConfig `json:"notify"`
	// EngineTitle is the engine's name on workflow pages, so that two Dagu
	// instances, such as prod and staging, are told apart.
	EngineTitle string `json:"engineTitle"`

	labels       []label // Labels, read and sorted by key
	entityLabels []label // EntityLabels, the same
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
	if len(c.Labels) > maxLabels {
		return nil, fmt.Errorf("invalid config: labels: at most %d", maxLabels)
	}
	for key, tmpl := range c.Labels {
		l, err := readLabel(key, tmpl)
		if err != nil {
			return nil, fmt.Errorf("invalid config: labels: %v", err)
		}
		c.labels = append(c.labels, l)
	}
	sort.Slice(c.labels, func(i, j int) bool { return c.labels[i].key < c.labels[j].key })
	if len(c.EntityLabels) > maxLabels {
		return nil, fmt.Errorf("invalid config: entityLabels: at most %d", maxLabels)
	}
	for key, tmpl := range c.EntityLabels {
		l, err := readLabel(key, tmpl)
		if err != nil {
			return nil, fmt.Errorf("invalid config: entityLabels: %v", err)
		}
		c.entityLabels = append(c.entityLabels, l)
	}
	if err := c.Notify.read(); err != nil {
		return nil, err
	}
	switch n := utf8.RuneCountInString(c.EngineTitle); {
	case n == 0:
		c.EngineTitle = defaultEngineTitle
	case n > maxEngineTitle || strings.TrimSpace(c.EngineTitle) != c.EngineTitle:
		return nil, fmt.Errorf("invalid config: engineTitle: 1 to %d characters, no space around", maxEngineTitle)
	}
	return &c, nil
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

type server struct {
	name  string            // the configured plugin name
	token [sha256.Size]byte // sha256 of the bearer token, compared in constant time
	mux   *http.ServeMux
	cfg   atomic.Pointer[config]

	// core is core's local URL for capability calls; coreToken our token.
	core      string
	coreToken string
	client    *http.Client
	// authz asks permission.v1 through core; Core is set with core.
	authz authz.Client
	// catalog lists entities through core; Core is set with core.
	catalog catalog.Client
	// watcher tells of finished runs; nil without a data directory.
	watcher *watcher
	// workflows are the catalog's Workflows this plugin runs, for the
	// watcher.
	workflows catalog.Cache[[]entity]
	// started is when the plugin started: until catalogWait after it, runs
	// wait for the catalog to read every source.
	started time.Time
	now     func() time.Time
}

func newServer(token string) *server {
	s := &server{name: defaultPluginName, token: sha256.Sum256([]byte(token)), coreToken: token, client: &http.Client{Timeout: daguTimeout}, started: time.Now(), now: time.Now}
	s.authz.Token = token
	s.catalog = catalog.Client{Token: token, HTTP: s.client}
	s.workflows = catalog.Cache[[]entity]{What: "workflows", TTL: workflowsTTL, Fetch: s.fetchWorkflows, Now: func() time.Time { return s.now() }}
	s.mux = http.NewServeMux()
	s.mux.HandleFunc("GET /_kigumi/manifest", s.handleManifest)
	s.mux.HandleFunc("GET /_kigumi/health", s.handleHealth)
	s.mux.HandleFunc("PUT /_kigumi/config", s.handleConfig)
	s.mux.HandleFunc("GET /_kigumi/cap/"+capability+"/workflows/{namespace}/{name}", s.handleDescribe)
	s.mux.HandleFunc("POST /_kigumi/cap/"+capability+"/workflows/{namespace}/{name}/runs", s.handleStart)
	s.mux.HandleFunc("PUT /_kigumi/cap/"+capability+"/workflows/{namespace}/{name}/triggers/{id}/suspended", s.handleSuspend)
	s.mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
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
	s.cfg.Store(c)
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
	if s.cfg.Load() == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"status": "not configured"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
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
		"apiVersion":    "kigumi/v1",
		"name":          s.name,
		"version":       pluginVersion,
		"description":   "Starts catalog Workflows in Dagu: their fields come from the DAG's params",
		"title":         "Dagu workflows",
		"provides":      []string{capability},
		"requires":      []string{"catalog.v1"},
		"optional":      []string{"permission.v1", extensionCapability, "notify.v1"},
		"notifications": topics,
		"permissions": []map[string]string{
			{"name": permRunStart, "description": "Start a run of a catalog Workflow", "resource": "catalog-entity"},
			{"name": permTriggerManage, "description": "Pause and resume the schedule of a catalog Workflow's DAG", "resource": "catalog-entity"},
		},
		"configSchema": map[string]any{
			"type":                 "object",
			"additionalProperties": false,
			"required":             []string{"url"},
			"properties": map[string]any{
				"url":          map[string]any{"type": "string", "pattern": "^https?://", "description": "Dagu's base URL, as kigumi reaches it"},
				"engineTitle":  map[string]any{"type": "string", "minLength": 1, "maxLength": maxEngineTitle, "description": "The engine's name on workflow pages, such as Dagu (prod) beside Dagu (staging); default Dagu"},
				"externalUrl":  map[string]any{"type": "string", "pattern": "^https?://", "description": "Dagu's address for users, when it differs from url; default url"},
				"tokenFile":    map[string]any{"type": "string", "minLength": 1, "description": "File with a Dagu API key (operator role); read on every call, so it can be rotated in place"},
				"labels":       labelsSchema("Labels added to every run, 1 to 10; use the ones catalog-dagu uses for the workflow kind"),
				"entityLabels": labelsSchema("The labels catalog-dagu finds an entity's runs by; needed for links to an entity's Runs tab"),
				"notify": map[string]any{
					"type":                 "object",
					"additionalProperties": false,
					"description":          "Notifications of finished runs, through notify.v1",
					"properties": map[string]any{
						"interval": map[string]any{"type": "string", "minLength": 2, "description": "How often Dagu is asked for finished runs, 5s to 10m; default 30s"},
						"lookback": map[string]any{"type": "string", "minLength": 2, "description": "Runs that started longer ago than this, 1h to 168h, are not told of; default 24h"},
						"starter":  map[string]any{"type": "boolean", "description": "Tell who started a run in kigumi how it went; default true"},
					},
				},
			},
		},
	}
}
