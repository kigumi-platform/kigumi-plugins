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
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/audit"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/buildinfo"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/catalog"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/health"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/identity"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/metrics"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/permissions"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/route"
	openapiroute "kigumi.sadman.xyz/kigumi-plugins/sdk/go/route/openapi"
)

const (
	maxBodyBytes = 1 << 20
	maxChecks    = 1000
	// maxAuthorize is the most the checks of one call may take, the least
	// permission.v1 has a provider read.
	maxAuthorize = 8 << 20
)

// policyReadPerm is the permission to read the loaded policies, named for
// the plugin.
func (s *server) policyReadPerm() string { return s.name + ".policy.read" }

// running is one applied configuration: its loader and the goroutine polling it.
type running struct {
	cfg    *config
	loader *loader
}

type server struct {
	health   health.Conditions // its answer to GET /_kigumi/health
	metrics  *rbacMetrics      // see metrics.go
	name     string
	token    [sha256.Size]byte // sha256 of the bearer token, compared in constant time
	verifier *verifier
	core     *coreClient // for the catalog source and declared permissions; nil = not available
	decl     declaredCache
	// granting is what the declared permissions imply, inverted (see
	// granting.go); nil until core's list is first read.
	granting         atomic.Pointer[granting]
	grantingRevision atomic.Pointer[string] // names what granting has
	api              *http.ServeMux
	// newTicker is replaceable so tests can drive polling without sleeping.
	newTicker func(time.Duration) (<-chan time.Time, func())

	// kick reloads at once, as when the catalog says a policy changed.
	kick chan struct{}
	// status reports whether each policy entity is in force; nil without
	// core (see status.go).
	status   *catalog.StatusReporter
	statusMu sync.Mutex
	reported map[string]bool // the refs reported on

	// audit records in core's audit trail which policies decide; nil
	// without core. lastPolicy is the digest last reported, lastInForce
	// whether it was in force (see audit.go).
	audit       *audit.Recorder
	policyMu    sync.Mutex
	lastPolicy  string
	lastInForce bool

	mu     sync.Mutex
	cur    *running
	cancel context.CancelFunc // stops the current poll loop
	wg     sync.WaitGroup
}

// newServer builds a server for plugin name. core is core's address, whose
// identity keys client fetches (nil = default with a 2 s timeout).
func newServer(name, token, core string, client *http.Client) *server {
	s := &server{
		name:      name,
		token:     sha256.Sum256([]byte(token)),
		verifier:  &verifier{identity.NewVerifier(core, name, client)},
		newTicker: realTicker,
		kick:      make(chan struct{}, 1),
	}
	s.health.ReadyWhen(health.Configured, "PoliciesLoaded") // decides nothing without policies
	s.api = http.NewServeMux()
	s.api.HandleFunc("GET /_kigumi/manifest", s.handleManifest)
	s.api.HandleFunc("GET /_kigumi/health", s.handleHealth)
	s.initMetrics()
	s.api.HandleFunc("PUT /_kigumi/config", health.TakeConfig(s.handleConfig))
	s.api.HandleFunc("POST /_kigumi/cap/permission.v1/authorize", s.handleAuthorize)
	s.api.HandleFunc("GET /_kigumi/cap/entity-validator.v1/kinds", s.handleValidatedKinds)
	s.api.HandleFunc("POST /_kigumi/cap/entity-validator.v1/validate", s.handleValidate)
	s.api.HandleFunc("/_kigumi/", func(w http.ResponseWriter, r *http.Request) {
		writeError(w, http.StatusNotFound, "not_found", "no such endpoint")
	})
	return s
}

func realTicker(d time.Duration) (<-chan time.Time, func()) {
	t := time.NewTicker(d)
	return t.C, t.Stop
}

// catalogChanged reloads soon after the catalog changed one of the kinds
// rbac reads, in a namespace it reads, when the config reads the catalog;
// changes in a burst make one reload.
func (s *server) catalogChanged(c catalog.Change) {
	run := s.current()
	if run == nil || run.cfg.CatalogNamespaces == nil {
		return
	}
	if ns := run.cfg.CatalogNamespaces; c.Namespace != "" && len(ns) > 0 && !slices.Contains(ns, c.Namespace) {
		return
	}
	select {
	case s.kick <- struct{}{}:
	default:
	}
}

// Close stops the poll loop.
func (s *server) Close() {
	s.mu.Lock()
	if s.cancel != nil {
		s.cancel()
	}
	s.mu.Unlock()
	s.wg.Wait()
}

// current returns the applied configuration, or nil before the first push.
func (s *server) current() *running {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cur
}

// policies returns one snapshot of the active policies (set nil before the
// first successful load) and the config they belong to; run is nil before the
// first config push.
func (s *server) policies() (snapshot, *running) {
	r := s.current()
	if r == nil {
		return snapshot{}, nil
	}
	return r.loader.View(), r
}

// ServeHTTP checks the bearer token on every request before routing.
func (s *server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !s.tokenOK(r) {
		w.Header().Set("WWW-Authenticate", "Bearer")
		writeError(w, http.StatusUnauthorized, "unauthorized", "missing or invalid plugin token")
		return
	}
	switch {
	case strings.HasPrefix(r.URL.Path, "/_kigumi/"):
		route.Named(s.api).ServeHTTP(w, r)
	case strings.HasPrefix(r.URL.Path, "/api/"):
		route.Page(w, r, mountPrefix(r), apiRoutes)
		s.serveAPI(w, r)
	default:
		route.Page(w, r, mountPrefix(r), apiRoutes)
		s.serveUI(w, r)
	}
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

// applyConfig validates raw and starts a loader for it, stopping the previous
// one. Until the new loader has a snapshot the plugin is not ready. An invalid
// config changes nothing.
func (s *server) applyConfig(raw []byte) error {
	c, err := parseConfig(raw)
	if err != nil {
		return err
	}
	// The first load happens before the swap, so a good new config never opens
	// a window where authorize sees no snapshot. Problems are logged by the
	// loader; a config without a snapshot is swapped in anyway so health tells
	// the truth.
	l := newLoader(c.Dirs...)
	l.core = s.core
	l.metrics = s.metrics
	l.onBuilt = s.reportBuilt
	l.onDocs = s.reportPolicy
	if c.CatalogNamespaces != nil {
		if s.core == nil {
			return errors.New("invalid config: a catalog source needs KIGUMI_CORE")
		}
		l.catalog = &catalogFetcher{core: s.core, namespaces: c.CatalogNamespaces}
	}
	ctx, cancel := context.WithCancel(context.Background())
	l.Reload(ctx)
	s.mu.Lock()
	if s.cancel != nil {
		s.cancel()
	}
	s.cur, s.cancel = &running{cfg: c, loader: l}, cancel
	ticks, stop := s.newTicker(c.PollInterval)
	s.wg.Add(1)
	s.mu.Unlock()

	go func() {
		defer s.wg.Done()
		defer stop()
		l.Run(ctx, ticks, s.kick)
	}()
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
	ps, run := s.policies()
	s.health.SetConfigured(run != nil)
	switch {
	case run == nil:
		s.health.Remove("PoliciesLoaded")
		s.health.Remove("PoliciesValid")
	case ps.set == nil:
		s.health.Set("PoliciesLoaded", false, "NotLoaded", fmt.Sprintf("No policies loaded yet: %d problems", len(ps.problems)))
		s.health.Remove("PoliciesValid")
	default:
		s.health.Set("PoliciesLoaded", true, "Loaded", "")
		if len(ps.problems) > 0 {
			// A reload with problems is refused: the policies before it
			// stay in force.
			s.health.Set("PoliciesValid", false, "ReloadRefused", fmt.Sprintf("The latest policies have %d problems, so the previous ones stay in effect", len(ps.problems)))
		} else {
			s.health.Set("PoliciesValid", true, "Valid", "")
		}
	}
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
		"description": "Role-based permissions: roles, role bindings and allow/deny policies with CEL conditions",
		"provides":    []string{"permission.v1", "entity-validator.v1"},
		"optional":    []string{"catalog.v1", "entity-status.v1"},
		"whenDown":    map[string]string{"catalog.v1": "refuse", "entity-status.v1": "hide"},
		// What it may make the provider do when it calls for a person; core
		// withholds the contracts' other permissions.
		"delegation": map[string][]string{"catalog.v1": {permissions.CatalogEntityRead}},
		"events":     map[string]any{"subscribes": []string{catalog.EntityChanged}},
		"mount":      fallbackPrefix,
		"permissions": []map[string]string{
			{"name": s.policyReadPerm(), "description": "Read the loaded roles, role bindings and policies, in the UI and API"},
		},
		"runtime": map[string]any{"localFs": true},
		"audit":   map[string]any{"types": s.auditTypes()},
		"ui":      map[string]any{"entry": "/", "nav": map[string]any{"label": "Permissions", "icon": "user-check", "order": 90}},
		"api":     map[string]any{"openapi": "/openapi.yml"},
		"configSchema": map[string]any{
			"type":                 "object",
			"additionalProperties": false,
			"required":             []string{"sources"},
			"properties": map[string]any{
				"sources": map[string]any{
					"type":        "array",
					"minItems":    1,
					"description": "Where policy documents are read from: files directories and at most one catalog source",
					"items": map[string]any{
						"type":                 "object",
						"additionalProperties": false,
						"minProperties":        1,
						"maxProperties":        1,
						"properties": map[string]any{
							"catalog": map[string]any{
								"description":          "Policies kept as catalog entities, at most one such source; list only namespaces that few trusted people can write",
								"type":                 "object",
								"additionalProperties": false,
								"required":             []string{"namespaces"},
								"properties": map[string]any{
									"namespaces": map[string]any{"type": "array", "minItems": 1, "items": map[string]any{"type": "string", "minLength": 1}, "description": "Catalog namespaces to read Role, RoleBinding and Policy entities from; no other namespace is requested. The catalog loads them with extraKindSchemas: this plugin's schemas/"},
								},
							},
							"files": map[string]any{
								"description":          "Policies kept as YAML files on the host",
								"type":                 "object",
								"additionalProperties": false,
								"required":             []string{"dir"},
								"properties": map[string]any{
									"dir": map[string]any{"type": "string", "minLength": 1, "description": "Directory with Role, RoleBinding and Policy YAML files, read recursively; relative to the plugin's working directory"},
								},
							},
						},
					},
				},
				"pollInterval": map[string]any{"type": "string", "default": "10s", "description": "How often to check for changed files, as a Go duration of at least 1s"},
				"resourceGrants": map[string]any{
					"description":          "Access entities may grant themselves through metadata.access; off by default",
					"type":                 "object",
					"additionalProperties": false,
					"properties": map[string]any{
						"allowedPermissions": map[string]any{
							"type":        "array",
							"items":       map[string]any{"type": "string"},
							"default":     []string{},
							"description": "Permission patterns a resource may grant itself through metadata.access; empty disables resource-side grants",
						},
					},
				},
			},
		},
	}
}

// ---- authorize ----

type authorizeRequest struct {
	Checks []struct {
		Permission string `json:"permission"`
		Resource   *struct {
			Type       string         `json:"type"`
			Ref        string         `json:"ref"`
			Attributes map[string]any `json:"attributes"`
		} `json:"resource"`
		Context map[string]any `json:"context"`
	} `json:"checks"`
}

type authorizeAnswer struct {
	Results   []authorizeResult `json:"results"`
	Revision  string            `json:"revision,omitempty"`
	Reads     []string          `json:"reads,omitzero"`
	ReadsRef  []string          `json:"readsRef,omitzero"`
	NamedRefs []string          `json:"namedRefs,omitempty"`
}

type authorizeResult struct {
	Allow  bool   `json:"allow"`
	Reason string `json:"reason"`
}

// identityFrom verifies the request's identity token and writes the error
// response itself when it cannot. ok is false after a response was written.
func (s *server) identityFrom(w http.ResponseWriter, r *http.Request) (id Identity, ok bool) {
	tok := r.Header.Get(identity.Header)
	if tok == "" {
		writeError(w, http.StatusBadRequest, errNoIdentity, "a permission check needs X-Kigumi-Identity")
		return id, false
	}
	id, err := s.verifier.Verify(r.Context(), tok)
	switch {
	case err == nil:
		return id, true
	case errors.Is(err, identity.ErrUnavailable):
		writeError(w, http.StatusServiceUnavailable, errIdentityDown, "cannot fetch core's identity keys")
	default:
		writeError(w, http.StatusUnauthorized, errBadIdentity, "the identity token is not valid")
	}
	return id, false
}

func (s *server) handleAuthorize(w http.ResponseWriter, r *http.Request) {
	id, ok := s.identityFrom(w, r)
	if !ok {
		return
	}
	var req authorizeRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxAuthorize))
	if err := dec.Decode(&req); err != nil {
		if big := (*http.MaxBytesError)(nil); errors.As(err, &big) {
			writeError(w, http.StatusRequestEntityTooLarge, "too_large", "checks are at most 8 MB in one call")
			return
		}
		writeError(w, http.StatusBadRequest, "bad_request", "malformed request body")
		return
	}
	if dec.More() {
		writeError(w, http.StatusBadRequest, "bad_request", "malformed request body: trailing data")
		return
	}
	if n := len(req.Checks); n < 1 || n > maxChecks {
		writeError(w, http.StatusBadRequest, "bad_request", "checks must have 1 to 1000 items")
		return
	}
	checks := make([]Check, len(req.Checks))
	for i, c := range req.Checks {
		if !ValidPermission(c.Permission) {
			writeError(w, http.StatusBadRequest, "bad_request", "checks["+strconv.Itoa(i)+"]: invalid permission name")
			return
		}
		checks[i].Permission, checks[i].Context, checks[i].GrantedBy = c.Permission, c.Context, s.grantedBy(c.Permission)
		if c.Resource != nil {
			if c.Resource.Type == "" || c.Resource.Ref == "" {
				writeError(w, http.StatusBadRequest, "bad_request", "checks["+strconv.Itoa(i)+"]: resource needs type and ref")
				return
			}
			checks[i].Resource = &Resource{Type: c.Resource.Type, Ref: c.Resource.Ref, Attributes: c.Resource.Attributes}
		}
	}
	snap, run := s.policies()
	ps := snap.set
	if ps == nil {
		writeError(w, http.StatusServiceUnavailable, "policies_unavailable", "policies are not loaded")
		return
	}
	start := time.Now()
	if !trustRoot(r) {
		for i, c := range checks {
			if p := checkContext(c.Context); p != "" {
				writeError(w, http.StatusBadRequest, "bad_context", fmt.Sprintf("checks[%d].%s", i, p))
				return
			}
		}
		if err := s.resolveEntities(r.Context(), checks); err != nil {
			slog.WarnContext(r.Context(), "cannot read the entities checks are about", "err", err)
			writeError(w, http.StatusServiceUnavailable, "catalog_unavailable", "the catalog entities the checks are about cannot be read")
			return
		}
	}
	results := make([]authorizeResult, len(checks))
	allowed := 0
	plans := map[string]*plan{} // by permission: a call is for one person
	plugin, isPlugin := strings.CutPrefix(id.Sub, "plugin:default/")
	for i, c := range checks {
		p := plans[c.Permission]
		if p == nil {
			p = ps.plan(id, c.Permission, c.GrantedBy, run.cfg.AllowedGrantPermissions)
			plans[c.Permission] = p
		}
		d := p.decide(c)
		results[i] = authorizeResult{d.Allow, d.Reason}
		if d.Allow {
			allowed++
		}
		if isPlugin {
			s.metrics.plugins.WithLabelValues(plugin, c.Permission, map[bool]string{true: "allow", false: "deny"}[d.Allow]).Inc()
		}
	}
	metrics.Observe(r.Context(), s.metrics.authorize, time.Since(start).Seconds())
	s.metrics.decisions.WithLabelValues("allow").Add(float64(allowed))
	s.metrics.decisions.WithLabelValues("deny").Add(float64(len(checks) - allowed))
	out := authorizeAnswer{Results: results}
	if trustRoot(r) {
		// Only the trust root sends the entities it asks about, so only it
		// can tell when one of them changed.
		out.Reads = ps.reads.list()
		out.ReadsRef, out.NamedRefs = ps.reads.refList()
		timed := false
		for _, p := range plans {
			timed = timed || p.timed
		}
		if granting := s.grantingRevision.Load(); !timed && granting != nil {
			out.Revision = revisionOf(snap.revision, *granting, run.cfg.AllowedGrantPermissions)
		}
	}
	writeJSON(w, http.StatusOK, out)
}

// apiRoutes names the API's requests for core's metrics, by the API
// document's paths.
var apiRoutes = openapiroute.MustPaths(openapiDoc)
