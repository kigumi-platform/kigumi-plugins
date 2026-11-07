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
	"net/http"
	"strings"
	"sync/atomic"
)

const (
	pluginVersion = "0.1.0"
	defaultPrefix = "/catalog-api-docs"
	maxBodyBytes  = 1 << 20
	capability    = "catalog-entity-ui.v1"
)

// extensions is the catalog-entity-ui.v1 answer for API entities with an
// OpenAPI definition: the summary card, plain markup the page can draw with
// its kit (kit mode), and the Definition tab, Scalar's own document (frame).
var openAPIMatch = map[string]any{"kinds": []string{"api"}, "types": []string{"openapi"}}

var extensions = mustJSON(map[string]any{"items": []any{
	map[string]any{
		"id":        "summary",
		"title":     "API summary",
		"placement": "card",
		"module":    "/assets/summary.js",
		"element":   "catalog-api-docs-summary",
		"match":     openAPIMatch,
		"kit":       true,
	},
	map[string]any{
		"id":        "definition",
		"title":     "Definition",
		"placement": "tab",
		"module":    "/assets/definition.js",
		"element":   "catalog-api-docs-definition",
		"match":     openAPIMatch,
	},
}})

var extensionsTag = func() string {
	sum := sha256.Sum256(extensions)
	return `"` + hex.EncodeToString(sum[:8]) + `"`
}()

func mustJSON(v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return b
}

type server struct {
	token      [sha256.Size]byte // sha256 of the bearer token, compared in constant time
	mux        *http.ServeMux
	configured atomic.Bool

	// core is core's local URL for catalog.v1 calls; coreToken our token.
	core      string
	coreToken string
	client    *http.Client
}

func newServer(token string) *server {
	s := &server{token: sha256.Sum256([]byte(token)), coreToken: token, client: &http.Client{Timeout: catalogTimeout}}
	s.mux = http.NewServeMux()
	s.mux.HandleFunc("GET /_kigumi/manifest", s.handleManifest)
	s.mux.HandleFunc("GET /_kigumi/health", s.handleHealth)
	s.mux.HandleFunc("PUT /_kigumi/config", s.handleConfig)
	s.mux.HandleFunc("GET /_kigumi/cap/"+capability+"/extensions", s.handleExtensions)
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
		writeError(w, http.StatusBadRequest, "invalid_config", err.Error())
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *server) handleHealth(w http.ResponseWriter, r *http.Request) {
	if !s.configured.Load() {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"status": "not configured"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (s *server) handleExtensions(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Set("ETag", extensionsTag)
	if r.Header.Get("If-None-Match") == extensionsTag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	h.Set("Content-Type", "application/json")
	w.Write(extensions)
}

func (s *server) handleManifest(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"apiVersion":  "kigumi/v1",
		"name":        "catalog-api-docs",
		"version":     pluginVersion,
		"description": "API summary card and Definition tab on catalog API entities with an OpenAPI definition",
		"provides":    []string{capability},
		"requires":    []string{"catalog.v1"},
		"mount":       defaultPrefix,
		"public":      []string{"/assets/"}, // the element and Scalar, loaded by sandboxed frames
		"api":         map[string]any{"openapi": "/openapi.yml"},
		"configSchema": map[string]any{
			"type":                 "object",
			"additionalProperties": false,
		},
	})
}
