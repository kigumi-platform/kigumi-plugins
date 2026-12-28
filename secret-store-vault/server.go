package main

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/buildinfo"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/health"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/logs"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/metrics"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/route"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/secretstore"
)

// defaultPluginName is the plugin's name unless core configures another
// (KIGUMI_PLUGIN_NAME).
const defaultPluginName = "secret-store-vault"

const (
	maxBodyBytes = 1 << 20
	coreTimeout  = 5 * time.Second
	healthEvery  = 15 * time.Second
	// drainTime is how long a replaced connection serves the requests that
	// have it: longer than any takes.
	drainTime = 35 * time.Second
)

type server struct {
	health   health.Conditions // its answer to GET /_kigumi/health
	name     string            // the configured plugin name
	token    [sha256.Size]byte // sha256 of the bearer token, compared in constant time
	mux      *http.ServeMux
	metrics  *vaultMetrics
	provider *secretstore.Provider
	recheck  chan struct{} // asks watchVaults to look now

	mu     sync.Mutex
	vaults []*vault // the connections', in the config's order
	old    []*vault // replaced, and not closed yet
}

func newServer(token, core string) *server {
	s := &server{name: defaultPluginName, token: sha256.Sum256([]byte(token)), metrics: newMetrics(), recheck: make(chan struct{}, 1),
		provider: secretstore.NewProvider(core, token, &http.Client{Timeout: coreTimeout, Transport: logs.Transport(nil)})}
	// Only its config gates traffic: a Vault that is away is answered for
	// each store.
	s.health.ReadyWhen(health.Configured)
	s.mux = http.NewServeMux()
	s.mux.HandleFunc("GET /_kigumi/manifest", s.handleManifest)
	s.mux.HandleFunc("GET /_kigumi/health", s.handleHealth)
	s.mux.Handle("GET /_kigumi/metrics", s.metrics.reg.Handler())
	s.mux.HandleFunc("PUT /_kigumi/config", health.TakeConfig(s.handleConfig))
	s.provider.Routes(s.mux)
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
	route.Named(s.mux).ServeHTTP(w, r)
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

// applyConfig checks raw and takes it whole, or keeps the last one.
func (s *server) applyConfig(raw []byte) error {
	c, err := parseConfig(raw)
	if err != nil {
		return err
	}
	var vaults []*vault
	var conns []secretstore.Connection
	for _, x := range c.Connections {
		v, err := newVault(x, s.metrics)
		if err != nil {
			return fmt.Errorf("invalid config: connections.%s: %w", x.Name, err)
		}
		vaults = append(vaults, v)
		conns = append(conns, x.connection(&backend{vault: v, conf: x}))
	}
	s.mu.Lock()
	old := s.vaults
	s.vaults = vaults
	s.old = append(s.old, old...)
	s.provider.Set(conns)
	s.mu.Unlock()
	for _, v := range old {
		s.health.Remove(condition(v.name))
	}
	for _, v := range vaults {
		s.health.SetStatus(condition(v.name), health.Unknown, "Checking", "Checking whether it can be reached")
	}
	select {
	case s.recheck <- struct{}{}:
	default:
	}
	// The old connections' tokens end once their requests have.
	if len(old) > 0 {
		time.AfterFunc(drainTime, func() {
			s.mu.Lock()
			s.old = slices.DeleteFunc(s.old, func(v *vault) bool { return slices.Contains(old, v) })
			s.mu.Unlock()
			closeAll(context.Background(), old)
		})
	}
	return nil
}

func closeAll(ctx context.Context, vaults []*vault) {
	var wg sync.WaitGroup
	for _, v := range vaults {
		wg.Go(func() { v.close(ctx) })
	}
	wg.Wait()
}

// close ends the plugin's tokens in Vault.
func (s *server) close(ctx context.Context) {
	s.mu.Lock()
	vaults := append(s.old, s.vaults...)
	s.vaults, s.old = nil, nil
	s.mu.Unlock()
	closeAll(ctx, vaults)
}

// condition names a connection's health condition: vault-eu is
// ConnectionVaultEu.
func condition(name string) string {
	var b strings.Builder
	b.WriteString("Connection")
	for _, p := range strings.Split(name, "-") {
		if p != "" {
			b.WriteString(strings.ToUpper(p[:1]) + p[1:])
		}
	}
	s := b.String()
	return s[:min(len(s), 64)]
}

// watchVaults keeps a health condition of each connection, for admins.
func (s *server) watchVaults(ctx context.Context) {
	tick := time.NewTicker(healthEvery)
	defer tick.Stop()
	for {
		s.checkVaults(ctx)
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		case <-s.recheck:
		}
	}
}

func (s *server) checkVaults(ctx context.Context) {
	s.mu.Lock()
	vaults := s.vaults
	s.mu.Unlock()
	var wg sync.WaitGroup
	for _, v := range vaults {
		wg.Go(func() {
			err := v.health(ctx)
			s.mu.Lock()
			defer s.mu.Unlock()
			if ctx.Err() != nil || len(s.vaults) == 0 || s.vaults[0] != vaults[0] {
				return // another config came: these are gone
			}
			was, _ := s.health.Get(condition(v.name))
			if err != nil {
				if was.Status != health.False {
					slog.WarnContext(ctx, "cannot use Vault", "connection", v.name, "err", err)
				}
				s.health.Set(condition(v.name), false, "Unreachable", "The connection "+v.name+" can't be used: "+err.Error())
				return
			}
			s.health.Set(condition(v.name), true, "Reachable", "The connection "+v.name+" answers")
		})
	}
	wg.Wait()
}

func (s *server) handleConfig(w http.ResponseWriter, r *http.Request) {
	raw, err := io.ReadAll(io.LimitReader(r.Body, maxBodyBytes+1))
	if err == nil && len(raw) > maxBodyBytes {
		err = errors.New("invalid config: too large")
	}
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
	s.mu.Lock()
	configured := len(s.vaults) > 0
	s.mu.Unlock()
	s.health.SetConfigured(configured)
	s.health.Write(w)
}

func (s *server) handleManifest(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.manifest())
}

// manifest is the plugin manifest core fetches from /_kigumi/manifest.
func (s *server) manifest() map[string]any {
	return map[string]any{
		"apiVersion":   "kigumi/v1",
		"telemetry":    map[string]any{"metrics": map[string]any{"prefix": metrics.Prefix(defaultPluginName)}},
		"name":         s.name,
		"version":      buildinfo.Version(),
		"title":        "Vault",
		"description":  "Shows which secrets teams have in Vault or OpenBao, and how they are. Never their values",
		"provides":     []string{secretstore.Capability},
		"requires":     []string{"catalog.v1"},
		"whenDown":     map[string]string{"catalog.v1": "refuse"},
		"configSchema": configSchema(),
	}
}
