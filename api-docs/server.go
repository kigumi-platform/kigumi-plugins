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
	"strings"
	"sync/atomic"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/buildinfo"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/health"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/metrics"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/route"
)

// defaultPluginName is the plugin's name unless core configures another
// (KIGUMI_PLUGIN_NAME), which lets one binary run as several plugins.
const defaultPluginName = "api-docs"

const (
	defaultPrefix = "/api-docs"
	maxBodyBytes  = 1 << 20
)

type server struct {
	health     health.Conditions // its answer to GET /_kigumi/health
	name       string            // the configured plugin name
	token      [sha256.Size]byte // sha256 of the bearer token, compared in constant time
	mux        *http.ServeMux
	configured atomic.Bool
}

func newServer(token string) *server {
	s := &server{name: defaultPluginName, token: sha256.Sum256([]byte(token))}
	s.mux = http.NewServeMux()
	s.mux.HandleFunc("GET /_kigumi/manifest", s.handleManifest)
	s.mux.HandleFunc("GET /_kigumi/health", s.handleHealth)
	s.mux.Handle("GET /_kigumi/metrics", metrics.Handler())
	s.mux.HandleFunc("PUT /_kigumi/config", health.TakeConfig(s.handleConfig))
	s.mux.HandleFunc("/", s.serveUI)
	return s
}

// ServeHTTP checks the bearer token on every request before routing.
func (s *server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !s.tokenOK(r) {
		w.Header().Set("WWW-Authenticate", "Bearer")
		writeJSON(w, http.StatusUnauthorized, map[string]any{"error": map[string]string{"code": "unauthorized", "message": "missing or invalid plugin token"}})
		return
	}
	route.Hand(s.mux, nil, mountPrefix).ServeHTTP(w, r)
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

// applyConfig checks raw, which has no keys yet, and makes the server ready.
func (s *server) applyConfig(raw []byte) error {
	var in struct{}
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
	s.configured.Store(true)
	return nil
}

func (s *server) handleConfig(w http.ResponseWriter, r *http.Request) {
	raw, err := io.ReadAll(io.LimitReader(r.Body, maxBodyBytes))
	if err == nil {
		err = s.applyConfig(raw)
	}
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": map[string]string{"code": "invalid_config", "message": err.Error()}})
		return
	}
	w.WriteHeader(http.StatusNoContent)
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
	return map[string]any{
		"apiVersion":  "kigumi/v1",
		"telemetry":   map[string]any{"metrics": map[string]any{}}, // the SDK's shared metrics only
		"name":        s.name,
		"title":       "API reference",
		"version":     buildinfo.Version(),
		"description": "Documentation of kigumi's own APIs: core, the plugins and the capability contracts",
		"mount":       defaultPrefix,
		// Under help and not in the sidebar, which is for the company's own
		// services: people looked there for their APIs.
		"ui": map[string]any{"entry": "/", "menu": []map[string]any{{"label": "API reference", "path": "/", "section": "help", "icon": "code", "order": 20}}},
		"configSchema": map[string]any{
			"type":                 "object",
			"additionalProperties": false,
		},
	}
}
