package main

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/buildinfo"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/health"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/identity"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/metrics"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/picker"
)

// defaultPluginName is the plugin's name unless core configures another
// (KIGUMI_PLUGIN_NAME), which lets one binary run as several plugins.
const defaultPluginName = "picker-static"

const (
	maxBodyBytes = 8 << 20
)

type server struct {
	health  health.Conditions // its answer to GET /_kigumi/health
	name    string            // the configured plugin name
	token   [sha256.Size]byte // sha256 of the bearer token, compared in constant time
	mux     *http.ServeMux
	pickers atomic.Pointer[pickers] // nil until configured
	// verify reads the identity of the user a call is for.
	verify func(r *http.Request, token string) (identity.Identity, error)
}

func newServer(name, token, core string) *server {
	s := &server{name: name, token: sha256.Sum256([]byte(token))}
	v := identity.NewVerifier(core, name, &http.Client{Timeout: 5 * time.Second})
	s.verify = func(r *http.Request, tok string) (identity.Identity, error) { return v.Verify(r.Context(), tok) }
	s.mux = http.NewServeMux()
	s.mux.HandleFunc("GET /_kigumi/manifest", s.handleManifest)
	s.mux.HandleFunc("GET /_kigumi/health", s.handleHealth)
	s.mux.Handle("GET /_kigumi/metrics", metrics.Handler())
	s.mux.HandleFunc("PUT /_kigumi/config", health.TakeConfig(s.handleConfig))
	const base = "/_kigumi/cap/" + picker.Capability + "/pickers"
	s.mux.HandleFunc("GET "+base, s.handleListing)
	s.mux.HandleFunc("GET "+base+"/{id}", s.handleSuggest)
	s.mux.HandleFunc("GET "+base+"/{id}/values", s.handleLookup)
	return s
}

// ServeHTTP checks the bearer token on every request before routing.
func (s *server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !s.tokenOK(r) {
		w.Header().Set("WWW-Authenticate", "Bearer")
		writeJSON(w, http.StatusUnauthorized, map[string]any{"error": map[string]string{"code": "unauthorized", "message": "missing or invalid plugin token"}})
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

// applyConfig reads raw and, when it is good, serves its pickers from now
// on; a bad one leaves the pickers as they were.
func (s *server) applyConfig(raw []byte) error {
	p, err := parseConfig(raw)
	if err != nil {
		return err
	}
	s.pickers.Store(p)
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
	s.health.SetConfigured(s.pickers.Load() != nil)
	s.health.Write(w)
}

func (s *server) handleManifest(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.manifest())
}

// manifest is the plugin manifest core fetches from /_kigumi/manifest.
func (s *server) manifest() map[string]any {
	return map[string]any{
		"apiVersion":   "kigumi/v1",
		"telemetry":    map[string]any{"metrics": map[string]any{}}, // the SDK's shared metrics only
		"name":         s.name,
		"version":      buildinfo.Version(),
		"description":  "Pickers of fixed lists written in its configuration, such as cloud regions or machine sizes",
		"provides":     []string{picker.Capability},
		"configSchema": configSchema,
	}
}
