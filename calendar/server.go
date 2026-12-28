package main

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync/atomic"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/buildinfo"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/catalog"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/entitymatch"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/health"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/identity"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/logs"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/metrics"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/permissions"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/route"
	openapiroute "kigumi.sadman.xyz/kigumi-plugins/sdk/go/route/openapi"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/store"
)

// defaultPluginName is the plugin's name unless core configures another
// (KIGUMI_PLUGIN_NAME), which lets one binary run as several plugins.
const defaultPluginName = "calendar"

const (
	defaultMount = "/calendar"
	maxBodyBytes = 1 << 20
	callTimeout  = 30 * time.Second

	sourceCapability = "calendar-source.v1"
	eventsPath       = "/_kigumi/cap/" + sourceCapability + "/events"
)

// colors are the layer colors calendar-source.v1 allows, which the page
// draws in its theme.
var colors = []string{"blue", "green", "red", "orange", "yellow", "purple", "teal", "gray"}

var (
	// layerIDRE is a provider's layer id, as calendar-source.v1 has it.
	layerIDRE = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)
	// layerNameRE is a layer's name here, <plugin>/<id>.
	layerNameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}/[a-z0-9][a-z0-9-]{0,62}$`)
)

// layerSetting is what the admin says of a layer.
type layerSetting struct {
	Disabled bool   `json:"disabled"`
	Default  string `json:"default"`
	Title    string `json:"title"`
	Color    string `json:"color"`
}

// settings is what the current config makes.
type settings struct {
	layers   map[string]layerSetting // by layer name
	cacheTTL time.Duration           // how long sources' answers are kept
	tab      *tabAnswers             // the catalog-entity-ui.v1 answers
}

type server struct {
	health   health.Conditions // its answer to GET /_kigumi/health
	metrics  *calendarMetrics  // see metrics.go
	name     string            // the configured plugin name
	token    [sha256.Size]byte // sha256 of the bearer token, compared in constant time
	mux      *http.ServeMux
	settings atomic.Pointer[settings]

	// core is core's local URL for capability calls; coreToken our token.
	core      string
	coreToken string
	client    *http.Client
	catalog   *catalog.Client
	verifier  *identity.Verifier
	db        *store.DB
	prefs     *prefStore
	cache     *answerCache
	now       func() time.Time
}

func newServer(name, token string, db *store.DB, core string) *server {
	client := &http.Client{Timeout: callTimeout, Transport: logs.Transport(nil)}
	s := &server{
		name:      name,
		token:     sha256.Sum256([]byte(token)),
		core:      core,
		coreToken: token,
		client:    client,
		catalog:   &catalog.Client{Core: core, Token: token, HTTP: client},
		verifier:  identity.NewVerifier(core, name, client),
		db:        db,
		prefs:     &prefStore{db},
		now:       time.Now,
	}
	s.cache = newAnswerCache(func() time.Time { return s.now() })
	s.mux = http.NewServeMux()
	s.mux.HandleFunc("GET /_kigumi/manifest", s.handleManifest)
	s.mux.HandleFunc("GET /_kigumi/health", s.handleHealth)
	s.initMetrics()
	s.mux.HandleFunc("PUT /_kigumi/config", health.TakeConfig(s.handleConfig))
	s.mux.HandleFunc("GET "+eventsPath, s.handleSourceEvents)
	s.mux.HandleFunc("GET /_kigumi/cap/"+extensionCapability+"/extensions", s.handleExtensions)
	s.mux.HandleFunc("GET /_kigumi/cap/"+extensionCapability+"/presence", s.handlePresence)
	s.mux.HandleFunc("/_kigumi/", func(w http.ResponseWriter, r *http.Request) {
		writeError(w, http.StatusNotFound, "not_found", "no such endpoint")
	})
	s.mux.HandleFunc("/api/", s.serveAPI)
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
	route.Hand(s.mux, apiRoutes, mountPrefix).ServeHTTP(w, r)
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

// applyConfig checks raw and makes the server ready.
func (s *server) applyConfig(raw []byte) error {
	var in struct {
		Layers   map[string]layerSetting `json:"layers"`
		CacheTTL *string                 `json:"cacheTTL"`
		// EntityTab is a pointer so that a tab without a match is an error.
		EntityTab *struct {
			Match *entitymatch.Match `json:"match"`
		} `json:"entityTab"`
	}
	if t := bytes.TrimSpace(raw); len(t) == 0 || t[0] != '{' {
		return errors.New("invalid config: a JSON object is required")
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		return fmt.Errorf("invalid config: %w", err)
	}
	if dec.More() {
		return errors.New("invalid config: trailing data")
	}
	st := &settings{layers: map[string]layerSetting{}, cacheTTL: defaultCacheTTL}
	if in.CacheTTL != nil {
		d, err := time.ParseDuration(*in.CacheTTL)
		if err != nil || d < 0 || d > maxCacheTTL {
			return fmt.Errorf("invalid config: cacheTTL %q: want a Go duration from 0s, keeping nothing, to 5m, such as 30s", *in.CacheTTL)
		}
		st.cacheTTL = d
	}
	tab := defaultTab
	if in.EntityTab != nil {
		if in.EntityTab.Match == nil {
			return errors.New("invalid config: entityTab: a match is required")
		}
		if err := cmp.Or(in.EntityTab.Match.Check(), in.EntityTab.Match.CheckKindRefs()); err != nil {
			return fmt.Errorf("invalid config: entityTab.match.%w", err)
		}
		tab = *in.EntityTab.Match
	}
	st.tab = newTabAnswers(tab)
	names := make([]string, 0, len(in.Layers))
	for n := range in.Layers {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		l := in.Layers[n]
		switch {
		case !layerNameRE.MatchString(n):
			return fmt.Errorf("invalid config: layers: %q is not a layer, <plugin>/<id>, such as %s/holidays", n, s.name)
		case l.Default != "" && l.Default != "on" && l.Default != "off":
			return fmt.Errorf("invalid config: layers.%s.default: want on or off, got %q", n, l.Default)
		case l.Color != "" && !slices.Contains(colors, l.Color):
			return fmt.Errorf("invalid config: layers.%s.color: want one of %s, got %q", n, strings.Join(colors, ", "), l.Color)
		case len([]rune(l.Title)) > maxLayerTitle:
			return fmt.Errorf("invalid config: layers.%s.title: at most %d characters", n, maxLayerTitle)
		}
		st.layers[n] = l
	}
	s.settings.Store(st)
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
	s.health.SetConfigured(s.settings.Load() != nil)
	s.db.SetCondition(&s.health)
	s.health.Write(w)
}

func (s *server) handleManifest(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.manifest())
}

// manifest is the plugin manifest core fetches from /_kigumi/manifest.
func (s *server) manifest() map[string]any {
	return map[string]any{
		"apiVersion":  "kigumi/v1",
		"database":    true,
		"telemetry":   map[string]any{"metrics": map[string]any{"prefix": metrics.Prefix(defaultPluginName)}},
		"name":        s.name,
		"version":     buildinfo.Version(),
		"description": "Calendar: the catalog's schedules and the events of calendar sources, such as holidays and maintenance windows, in layers",
		"provides":    []string{sourceCapability, extensionCapability},
		"requires":    []string{"catalog.v1"},
		// What it may make the provider do when it calls for a person; core
		// withholds the contracts' other permissions.
		"delegation": map[string][]string{"catalog.v1": {permissions.CatalogEntityRead}},
		"optional":   []string{sourceCapability},
		"whenDown":   map[string]string{"catalog.v1": "hide", "calendar-source.v1": "hide"},
		"mount":      defaultMount,
		"public":     []string{"/assets/"}, // the tab, loaded by sandboxed frames
		"ui":         map[string]any{"entry": "/", "nav": map[string]any{"label": "Calendar", "icon": "calendar", "order": 35}},
		"api":        map[string]any{"openapi": "/openapi.yml"},
		"configSchema": map[string]any{
			"type":                 "object",
			"additionalProperties": false,
			"properties": map[string]any{
				"cacheTTL": map[string]any{"type": "string", "default": "30s", "description": "How long each person's answers from each source are kept, as a Go duration from 0s, keeping nothing, to 5m; a source may ask for less"},
				"entityTab": map[string]any{
					"description":          "The entities that get the Calendar tab, with the events about them; groups and schedules unless given",
					"type":                 "object",
					"additionalProperties": false,
					"required":             []string{"match"},
					"properties": map[string]any{
						"match": entitymatch.Schema("Entities that get the Calendar tab: kinds, types, annotations, and not, entities to leave out (needs a catalog that applies not)"),
					},
				},
				"layers": map[string]any{
					"description":   "Settings of layers, by name: <plugin>/<id>, such as calendar/holidays for the catalog's holiday schedules",
					"type":          "object",
					"propertyNames": map[string]any{"pattern": layerNameRE.String()},
					"additionalProperties": map[string]any{
						"description":          "A layer's settings",
						"type":                 "object",
						"additionalProperties": false,
						"properties": map[string]any{
							"disabled": map[string]any{"type": "boolean", "default": false, "description": "Leave the layer out of the calendar for everyone"},
							"default":  map[string]any{"type": "string", "enum": []string{"on", "off"}, "default": "on", "description": "Whether the layer shows for someone who has not turned it on or off"},
							"title":    map[string]any{"type": "string", "maxLength": maxLayerTitle, "description": "The name to show in place of the provider's"},
							"color":    map[string]any{"type": "string", "enum": colors, "description": "The color to draw it in, in place of the provider's"},
						},
					},
				},
			},
		},
	}
}

// apiRoutes names the API's requests for core's metrics, by the API
// document's paths.
var apiRoutes = openapiroute.MustPaths(openapiDoc)
