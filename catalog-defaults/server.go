package main

import (
	"bytes"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"regexp"
	"strings"
	"sync/atomic"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/buildinfo"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/health"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/metrics"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/route"
)

// defaultPluginName is the plugin's name unless core configures another
// (KIGUMI_PLUGIN_NAME).
const defaultPluginName = "catalog-defaults"

const (
	defaultsCapability = "entity-defaults.v1"
	maxBodyBytes       = 1 << 20
	maxDefaultsBody    = 32 << 20
	maxEntities        = 1000 // what entity-defaults.v1 sends at most
	maxGlobal          = 50   // the global namespaces entity-defaults.v1 sends at most
)

var namespaceRE = regexp.MustCompile(`^[a-z0-9]([a-z0-9._-]{0,62}[a-z0-9])?$`)

type server struct {
	configured atomic.Bool       // it took a config from core
	health     health.Conditions // its answer to GET /_kigumi/health
	metrics    *defaultsMetrics  // see metrics.go

	name  string            // the configured plugin name
	token [sha256.Size]byte // sha256 of the bearer token, compared in constant time
	api   *http.ServeMux
}

func newServer(token string) *server {
	s := &server{name: defaultPluginName, token: sha256.Sum256([]byte(token))}
	s.api = http.NewServeMux()
	s.api.HandleFunc("GET /_kigumi/manifest", s.handleManifest)
	s.api.HandleFunc("GET /_kigumi/health", s.handleHealth)
	s.initMetrics()
	s.api.HandleFunc("PUT /_kigumi/config", health.TakeConfig(s.handleConfig))
	s.api.HandleFunc("GET /_kigumi/cap/entity-defaults.v1/inputs", s.handleInputs)
	s.api.HandleFunc("POST /_kigumi/cap/entity-defaults.v1/defaults", s.handleDefaults)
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

// handleConfig takes core's push of the plugin's config, which is empty:
// the rules are catalog entities and the global namespaces the catalog's,
// which it sends with every request, so there is one list.
func (s *server) handleConfig(w http.ResponseWriter, r *http.Request) {
	raw, err := io.ReadAll(io.LimitReader(r.Body, maxBodyBytes))
	if err == nil {
		err = parseConfig(raw)
	}
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_config", err.Error())
		return
	}
	s.configured.Store(true)
	w.WriteHeader(http.StatusNoContent)
}

// parseConfig says why raw is not the empty config the plugin takes.
func parseConfig(raw []byte) error {
	var in struct{}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		return fmt.Errorf("invalid config: %w; catalog-defaults takes none, and globalNamespaces is the catalog's", err)
	}
	if dec.More() {
		return errors.New("invalid config: trailing data")
	}
	return nil
}

func (s *server) handleHealth(w http.ResponseWriter, r *http.Request) {
	s.health.SetConfigured(s.configured.Load())
	s.health.Write(w)
}

func (s *server) handleManifest(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.manifest())
}

// manifest is the plugin manifest core fetches from /_kigumi/manifest. It
// takes no config and requires nothing: the catalog calls the plugin, never the other way, so
// the catalog may list it among the providers it waits for.
func (s *server) manifest() map[string]any {
	return map[string]any{
		"apiVersion":  "kigumi/v1",
		"telemetry":   map[string]any{"metrics": map[string]any{"prefix": metrics.Prefix(defaultPluginName)}},
		"name":        s.name,
		"version":     buildinfo.Version(),
		"description": "Fills in catalog entity fields their authors left out, by the DefaultRule entities the platform and teams write",
		"title":       "Catalog defaults",
		"provides":    []string{defaultsCapability},
		// No options: one left from an older kigumi.yml, such as
		// globalNamespaces, which is now the catalog's, fails at start.
		"configSchema": map[string]any{"type": "object", "additionalProperties": false},
	}
}

// ---- entity-defaults.v1 ----

// handleInputs answers the kind of the rules, which the catalog then sends
// with every request, so a changed rule takes effect in the same load.
func (s *server) handleInputs(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"items": []string{ruleKind}})
}

func (s *server) handleDefaults(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Mode             string             `json:"mode"`
		Entities         []json.RawMessage  `json:"entities"`
		Inputs           *[]json.RawMessage `json:"inputs"`
		GlobalNamespaces *[]string          `json:"globalNamespaces"`
	}
	const want = `want {"mode": "load" or "check", "entities": [1 to 1000 entities], "inputs": [...], "globalNamespaces": [up to 50 namespaces]}`
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxDefaultsBody)).Decode(&in); err != nil ||
		(in.Mode != "load" && in.Mode != "check") || len(in.Entities) == 0 || len(in.Entities) > maxEntities || in.Inputs == nil ||
		in.GlobalNamespaces == nil || len(*in.GlobalNamespaces) > maxGlobal {
		writeError(w, http.StatusBadRequest, "bad_request", want)
		return
	}
	for i, ns := range *in.GlobalNamespaces {
		if !namespaceRE.MatchString(ns) {
			writeError(w, http.StatusBadRequest, "bad_request", fmt.Sprintf("globalNamespaces[%d]: %q is not a namespace", i, ns))
			return
		}
	}
	ents := make([]*entity, 0, len(in.Entities))
	for i, b := range in.Entities {
		e, err := readEntity(b)
		if err != nil {
			writeError(w, http.StatusBadRequest, "bad_request", fmt.Sprintf("entities[%d]: %v", i, err))
			return
		}
		ents = append(ents, e)
	}
	inputs := make([]*entity, 0, len(*in.Inputs))
	for i, b := range *in.Inputs {
		e, err := readEntity(b)
		if err != nil {
			writeError(w, http.StatusBadRequest, "bad_request", fmt.Sprintf("inputs[%d]: %v", i, err))
			return
		}
		inputs = append(inputs, e)
	}
	start := time.Now()
	d := newDefaulting(*in.GlobalNamespaces, inputs)
	items := d.fill(ents)
	problems := d.problems()
	s.metrics.answered(r.Context(), in.Mode, start, len(ents), items, problems, d)
	if in.Mode == "check" {
		slog.Debug("answered the defaults of proposed entities", "entities", len(ents), "rules", len(d.rules), "filled", len(items), "problems", len(problems))
	} else {
		slog.Debug("answered the defaults of loaded entities", "entities", len(ents), "rules", len(d.rules), "filled", len(items), "problems", len(problems))
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items, "problems": problems})
}
