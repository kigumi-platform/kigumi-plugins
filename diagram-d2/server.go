package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os/exec"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/buildinfo"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/health"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/metrics"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/route"
)

// defaultPluginName is the plugin's name unless core configures another
// (KIGUMI_PLUGIN_NAME), which lets one binary run as several plugins.
const defaultPluginName = "diagram-d2"

const (
	maxBodyBytes   = 1 << 20
	maxSourceBytes = 256 << 10 // as diagram.v1 allows
	maxSVGBytes    = 8 << 20
	defaultTimeout = 15 * time.Second
)

var languageRE = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`)

type config struct {
	Timeout time.Duration // the longest one diagram may take to draw
}

type server struct {
	configured atomic.Bool       // it took a config from core
	health     health.Conditions // its answer to GET /_kigumi/health
	metrics    *d2Metrics        // see metrics.go

	name  string            // the configured plugin name
	token [sha256.Size]byte // sha256 of the bearer token, compared in constant time
	exe   string            // this program, run with --render for each diagram
	api   *http.ServeMux
	slots chan struct{} // one per diagram being drawn at once

	mu  sync.Mutex
	cfg *config
}

func newServer(token, exe string) *server {
	s := &server{
		name:  defaultPluginName,
		token: sha256.Sum256([]byte(token)),
		exe:   exe,
		slots: make(chan struct{}, max(1, runtime.NumCPU()/2)),
		cfg:   &config{Timeout: defaultTimeout}, // it needs no config to work
	}
	s.api = http.NewServeMux()
	s.api.HandleFunc("GET /_kigumi/manifest", s.handleManifest)
	s.api.HandleFunc("GET /_kigumi/health", s.handleHealth)
	s.initMetrics()
	s.api.HandleFunc("PUT /_kigumi/config", health.TakeConfig(s.handleConfig))
	s.api.HandleFunc("GET /_kigumi/cap/diagram.v1/languages", s.handleLanguages)
	s.api.HandleFunc("POST /_kigumi/cap/diagram.v1/render", s.handleRender)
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

func parseConfig(raw []byte) (*config, error) {
	var in struct {
		Timeout *string `json:"timeout"`
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		return nil, fmt.Errorf("invalid config: %w", err)
	}
	if dec.More() {
		return nil, errors.New("invalid config: trailing data")
	}
	c := &config{Timeout: defaultTimeout}
	if in.Timeout != nil {
		d, err := time.ParseDuration(*in.Timeout)
		if err != nil || d < time.Second || d > 5*time.Minute {
			return nil, fmt.Errorf("invalid timeout %q: want a duration from 1s to 5m, such as 15s", *in.Timeout)
		}
		c.Timeout = d
	}
	return c, nil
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
	s.configured.Store(true)
	w.WriteHeader(http.StatusNoContent)
}

// ---- diagram.v1 ----

func (s *server) handleLanguages(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"items": []map[string]string{{"name": "d2", "label": "D2"}}})
}

// renderRequest is a render call's body, and what the server hands the
// --render child on its stdin.
type renderRequest struct {
	Language string `json:"language"`
	Source   string `json:"source"`
	Theme    string `json:"theme,omitempty"`
}

// Exit codes of --render, besides 0 for drawn: why a diagram was not drawn.
// Its message is on stderr.
const (
	exitBadSource = 3
	exitFailed    = 4
)

func (s *server) handleRender(w http.ResponseWriter, r *http.Request) {
	var req renderRequest
	dec := json.NewDecoder(io.LimitReader(r.Body, maxBodyBytes))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid body: "+err.Error())
		return
	}
	switch {
	case !languageRE.MatchString(req.Language):
		writeError(w, http.StatusBadRequest, "bad_request", "language is required, such as d2")
		return
	case req.Language != "d2":
		writeError(w, http.StatusNotFound, "language_not_found", fmt.Sprintf("this plugin draws d2, not %s", req.Language))
		return
	case len(req.Source) > maxSourceBytes:
		writeError(w, http.StatusRequestEntityTooLarge, "too_complex", fmt.Sprintf("the diagram is over %d KiB", maxSourceBytes>>10))
		return
	}
	switch req.Theme {
	case "":
		req.Theme = "light"
	case "light", "dark":
	default:
		writeError(w, http.StatusBadRequest, "bad_request", "theme is light or dark")
		return
	}

	timeout := s.config().Timeout
	ctx, cancel := context.WithTimeout(r.Context(), timeout)
	defer cancel()
	select {
	case s.slots <- struct{}{}:
		s.metrics.busy.Set(float64(len(s.slots)))
		defer func() {
			<-s.slots
			s.metrics.busy.Set(float64(len(s.slots)))
		}()
	case <-ctx.Done():
		s.metrics.rendered(r.Context(), renderBusy, time.Now())
		writeError(w, http.StatusServiceUnavailable, "busy", "too many diagrams are being drawn; try again")
		return
	}
	start := time.Now()
	svg, status, code, msg, result := s.renderChild(ctx, req, timeout)
	s.metrics.rendered(r.Context(), result, start)
	if status != http.StatusOK {
		writeError(w, status, code, msg)
		return
	}
	w.Header().Set("Content-Type", "image/svg+xml")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Write(svg)
}

// renderChild draws req in a child process, so a diagram that never
// finishes laying out (D2's layouts cannot be interrupted) or that crashes
// takes only itself down: it is killed at the deadline.
func (s *server) renderChild(ctx context.Context, req renderRequest, timeout time.Duration) (svg []byte, status int, code, msg, result string) {
	in, _ := json.Marshal(req)
	cmd := exec.CommandContext(ctx, s.exe, "--render")
	cmd.Stdin = bytes.NewReader(in)
	cmd.Env = []string{"GOMEMLIMIT=512MiB"} // nothing of the server's, its token least of all
	var out limitedBuffer
	out.max = maxSVGBytes
	var errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	cmd.WaitDelay = time.Second
	err := cmd.Run()
	why := strings.TrimSpace(errOut.String())
	var exit *exec.ExitError
	switch {
	case ctx.Err() != nil:
		return nil, http.StatusUnprocessableEntity, "too_complex", fmt.Sprintf("the diagram took longer than %s to draw", timeout), renderTimeout
	case out.over:
		return nil, http.StatusUnprocessableEntity, "too_complex", fmt.Sprintf("the diagram is over %d MiB as SVG", maxSVGBytes>>20), renderTooLarge
	case errors.As(err, &exit) && exit.ExitCode() == exitBadSource:
		return nil, http.StatusBadRequest, "bad_source", why, renderBadSource
	case err != nil:
		slog.Error("drawing a diagram failed", "err", err, "stderr", why)
		return nil, http.StatusUnprocessableEntity, "too_complex", "the diagram could not be drawn", renderFailed
	}
	return out.Bytes(), http.StatusOK, "", "", renderSuccess
}

// limitedBuffer keeps up to max bytes and notes whether more came.
type limitedBuffer struct {
	bytes.Buffer
	max  int
	over bool
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	if b.Len()+len(p) > b.max {
		b.over = true
		return 0, errors.New("output too big")
	}
	return b.Buffer.Write(p)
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
		"telemetry":   map[string]any{"metrics": map[string]any{"prefix": metrics.Prefix(defaultPluginName)}},
		"name":        s.name,
		"version":     buildinfo.Version(),
		"description": "Draws D2 diagrams as SVG in kigumi's colours, for the docs plugin",
		"title":       "D2 diagrams",
		"provides":    []string{"diagram.v1"},
		"configSchema": map[string]any{
			"type":                 "object",
			"additionalProperties": false,
			"properties": map[string]any{
				"timeout": map[string]any{"type": "string", "default": "15s",
					"description": "The longest one diagram may take to draw, as a Go duration from 1s to 5m; a slower one is not drawn and its page says why"},
			},
		},
	}
}
