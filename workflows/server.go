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
	"regexp"
	"strings"
	"sync/atomic"
	"time"
)

const (
	pluginVersion = "0.1.0"
	defaultPrefix = "/workflows"
	maxBodyBytes  = 1 << 20
	callTimeout   = 15 * time.Second
)

// typeRE is what a configured category's type looks like.
var typeRE = regexp.MustCompile(`^[a-z0-9][a-z0-9_.-]{0,62}$`)

// category names a spec.type on the list. The config's order is the list's.
type category struct {
	Type  string `json:"type"`
	Title string `json:"title"`
}

type server struct {
	token      [sha256.Size]byte // sha256 of the bearer token, compared in constant time
	mux        *http.ServeMux
	configured atomic.Bool
	categories atomic.Pointer[[]category]

	// core is core's local URL for capability calls; coreToken our token.
	core      string
	coreToken string
	client    *http.Client
}

func newServer(token string) *server {
	s := &server{token: sha256.Sum256([]byte(token)), coreToken: token, client: &http.Client{Timeout: callTimeout}}
	s.mux = http.NewServeMux()
	s.mux.HandleFunc("GET /_kigumi/manifest", s.handleManifest)
	s.mux.HandleFunc("GET /_kigumi/health", s.handleHealth)
	s.mux.HandleFunc("PUT /_kigumi/config", s.handleConfig)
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

// applyConfig checks raw and makes the server ready.
func (s *server) applyConfig(raw []byte) error {
	var in struct {
		Categories []category `json:"categories"`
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
	seen := map[string]bool{}
	for i, c := range in.Categories {
		switch {
		case !typeRE.MatchString(c.Type):
			return fmt.Errorf("invalid config: categories[%d]: %q is not a type (lowercase letters, digits, '_', '.', '-', at most 63 characters)", i, c.Type)
		case strings.TrimSpace(c.Title) == "":
			return fmt.Errorf("invalid config: categories[%d]: a title is required", i)
		case seen[c.Type]:
			return fmt.Errorf("invalid config: categories[%d]: %s comes twice", i, c.Type)
		}
		seen[c.Type] = true
	}
	categories := append([]category{}, in.Categories...)
	s.categories.Store(&categories)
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

func (s *server) handleManifest(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"apiVersion":  "kigumi/v1",
		"name":        "workflows",
		"version":     pluginVersion,
		"description": "Start catalog Workflows: a form page by page, a review, then a run in their engine",
		"requires":    []string{"catalog.v1", "workflow.v1"},
		"mount":       defaultPrefix,
		"ui":          map[string]any{"entry": "/", "nav": map[string]any{"label": "Workflows", "icon": "rocket", "order": 30}},
		"configSchema": map[string]any{
			"type":                 "object",
			"additionalProperties": false,
			"properties": map[string]any{
				"categories": map[string]any{
					"type": "array",
					"items": map[string]any{
						"type":                 "object",
						"additionalProperties": false,
						"required":             []string{"type", "title"},
						"properties": map[string]any{
							"type":  map[string]any{"type": "string", "pattern": typeRE.String()},
							"title": map[string]any{"type": "string", "minLength": 1},
						},
					},
				},
			},
		},
	})
}
