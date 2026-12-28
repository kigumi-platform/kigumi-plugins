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
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/buildinfo"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/catalog"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/health"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/logs"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/metrics"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/permissions"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/route"
)

// defaultPluginName is the plugin's name unless core configures another
// (KIGUMI_PLUGIN_NAME).
const defaultPluginName = "catalog-validation"

const (
	validatorCapability = "entity-validator.v1"
	maxBodyBytes        = 1 << 20
	maxValidateBody     = 32 << 20
	maxKindsAnswer      = 50 // what entity-validator.v1 takes
	maxGlobal           = 50
)

var namespaceRE = regexp.MustCompile(`^[a-z0-9]([a-z0-9._-]{0,62}[a-z0-9])?$`)

// config is the platform's: the namespaces whose rules apply to every
// namespace. The rules themselves are catalog entities.
type config struct {
	GlobalNamespaces []string
}

type server struct {
	configured atomic.Bool       // it took a config from core
	health     health.Conditions // its answer to GET /_kigumi/health
	metrics    *cvMetrics        // see metrics.go
	name       string            // the configured plugin name
	token      [sha256.Size]byte // sha256 of the bearer token, compared in constant time
	catalog    *catalog.Client   // to read rules and Environments; Core is set from KIGUMI_CORE
	api        *http.ServeMux
	now        func() time.Time
	rules      *catalog.Cache[*ruleSet]
	envs       *catalog.Cache[envSet]
	// hierarchy is the catalog's, read while a rule calls within; last is
	// its last answer, asked again with its ETag.
	hierarchy *catalog.Cache[*catalog.Hierarchy]
	last      *catalog.Hierarchy

	mu  sync.Mutex
	cfg *config
}

func newServer(token string) *server {
	s := &server{name: defaultPluginName, token: sha256.Sum256([]byte(token)), now: time.Now, cfg: &config{},
		catalog: &catalog.Client{Token: token, HTTP: &http.Client{Timeout: 10 * time.Second, Transport: logs.Transport(nil)}}}
	now := func() time.Time { return s.now() }
	s.rules = &catalog.Cache[*ruleSet]{What: "validation rules", TTL: rulesTTL, Now: now, Fetch: s.fetchRules}
	s.envs = &catalog.Cache[envSet]{What: "Environments", TTL: rulesTTL, Now: now, Fetch: s.fetchEnvironments}
	s.hierarchy = &catalog.Cache[*catalog.Hierarchy]{What: "the hierarchy", TTL: rulesTTL, Now: now, Fetch: s.fetchHierarchy}
	s.api = http.NewServeMux()
	s.api.HandleFunc("GET /_kigumi/manifest", s.handleManifest)
	s.api.HandleFunc("GET /_kigumi/health", s.handleHealth)
	s.initMetrics()
	s.api.HandleFunc("PUT /_kigumi/config", health.TakeConfig(s.handleConfig))
	s.api.HandleFunc("GET /_kigumi/cap/entity-validator.v1/kinds", s.handleValidatedKinds)
	s.api.HandleFunc("POST /_kigumi/cap/entity-validator.v1/validate", s.handleValidate)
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
		GlobalNamespaces []string `json:"globalNamespaces"`
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		return nil, fmt.Errorf("invalid config: %w", err)
	}
	if dec.More() {
		return nil, errors.New("invalid config: trailing data")
	}
	if len(in.GlobalNamespaces) > maxGlobal {
		return nil, fmt.Errorf("invalid config: globalNamespaces: at most %d", maxGlobal)
	}
	for i, ns := range in.GlobalNamespaces {
		if !namespaceRE.MatchString(ns) {
			return nil, fmt.Errorf("invalid config: globalNamespaces[%d]: %q is not a namespace", i, ns)
		}
		// Everyone writes entities to default, so a rule there would bind the
		// whole catalog: global namespaces are for those who run kigumi only.
		if ns == "default" {
			return nil, fmt.Errorf("invalid config: globalNamespaces[%d]: default cannot be global: anyone who may add an entity there could set rules for every namespace; use a namespace only those who run kigumi may write to, such as kigumi-system", i)
		}
	}
	return &config{GlobalNamespaces: in.GlobalNamespaces}, nil
}

// applyConfig validates raw and makes it current; an invalid one changes
// nothing.
func (s *server) applyConfig(raw []byte) error {
	c, err := parseConfig(raw)
	if err != nil {
		return err
	}
	s.mu.Lock()
	s.cfg = c
	s.mu.Unlock()
	slog.Info("configured", "globalNamespaces", c.GlobalNamespaces)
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
		"description": "Checks catalog entities against the ValidationRule entities the platform and teams write, as CEL",
		"title":       "Catalog validation",
		"provides":    []string{validatorCapability},
		"requires":    []string{"catalog.v1"},
		"whenDown":    map[string]string{"catalog.v1": "stale"},
		// What it may make the provider do when it calls for a person; core
		// withholds the contracts' other permissions.
		"delegation": map[string][]string{"catalog.v1": {permissions.CatalogEntityRead}},
		"events":     map[string]any{"subscribes": []string{catalog.EntityChanged}},
		"configSchema": map[string]any{
			"type":                 "object",
			"additionalProperties": false,
			"properties": map[string]any{
				"globalNamespaces": map[string]any{"type": "array", "maxItems": maxGlobal, "items": map[string]any{"type": "string", "pattern": namespaceRE.String()},
					"description": "Namespaces whose rules apply to every namespace, such as kigumi-system; let only the platform's owners write there. A rule anywhere else applies to its own namespace only"},
			},
		},
	}
}

// ---- entity-validator.v1 ----

// loadRules answers the catalog's rules, or writes why they cannot be
// applied yet: until the catalog has once listed every one, some may be
// missing, and checking without them would pass what they fail.
func (s *server) loadRules(w http.ResponseWriter, r *http.Request) (*ruleSet, bool) {
	rs, complete := s.rules.Load(r.Context())
	if !complete {
		w.Header().Set("Retry-After", strconv.Itoa(int(catalog.DefaultRetry.Seconds())))
		writeError(w, http.StatusServiceUnavailable, "unavailable", "the catalog has not listed every validation rule yet")
		return nil, false
	}
	return rs, true
}

// handleValidatedKinds answers the kinds the rules check, the rules' own,
// and, while a rule calls tier, Environments, so a proposed one counts.
func (s *server) handleValidatedKinds(w http.ResponseWriter, r *http.Request) {
	rs, ok := s.loadRules(w, r)
	if !ok {
		return
	}
	kinds := []string{ruleKind}
	if rs.usesTier {
		kinds = append(kinds, "environment")
	}
	for _, k := range rs.kinds {
		if !slices.Contains(kinds, k) {
			kinds = append(kinds, k)
		}
	}
	if len(kinds) > maxKindsAnswer {
		slog.Warn("the rules check more kinds than entity-validator.v1 takes; the rest are not checked", "kinds", len(kinds), "checked", kinds[:maxKindsAnswer])
		kinds = kinds[:maxKindsAnswer]
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": kinds})
}

func (s *server) handleValidate(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Mode     string            `json:"mode"`
		Entities []json.RawMessage `json:"entities"`
		// Ancestors are what each entity is inside, by ref; nil from a
		// catalog older than within.
		Ancestors *map[string][]string `json:"ancestors"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxValidateBody)).Decode(&in); err != nil || (in.Mode != "load" && in.Mode != "check") {
		writeError(w, http.StatusBadRequest, "bad_request", `want {"mode": "load" or "check", "entities": [...]}`)
		return
	}
	ents := make([]*entity, 0, len(in.Entities))
	for i, b := range in.Entities {
		e, err := readEntity(b)
		if err != nil {
			writeError(w, http.StatusBadRequest, "bad_request", fmt.Sprintf("entities[%d]: %v", i, err))
			return
		}
		if in.Ancestors != nil {
			e.sel.Ancestors, e.sel.AncestorsKnown = (*in.Ancestors)[e.ref()], true
		}
		ents = append(ents, e)
	}
	rs, ok := s.loadRules(w, r)
	if !ok {
		return
	}
	start := time.Now()
	v := &validation{rules: rs, cfg: s.config(), check: in.Mode == "check", batch: envSet{}, metrics: s.metrics, inBatch: map[string]bool{}}
	if in.Ancestors != nil {
		v.sent = map[string][]string{}
		for ref, as := range *in.Ancestors {
			v.sent[strings.ToLower(ref)] = as
		}
	}
	inChange := map[string]bool{}
	// A change's rules apply to it as they would once merged, and each
	// one says what it would newly fail in the catalog.
	var proposed map[string]*rule
	for _, e := range ents {
		inChange[e.ref()] = true
		v.inBatch[strings.ToLower(e.ref())] = true
		switch e.kindRef() {
		case "environment":
			v.batch[e.ref()] = envOf(e)
		case ruleKind:
			if v.check {
				r, _ := readRule(e) // a rule that cannot be applied says why on itself
				if proposed == nil {
					proposed = map[string]*rule{}
				}
				proposed[e.ref()] = r
			}
		}
	}
	if proposed != nil {
		v.rules = rs.with(proposed)
	}
	if rs.usesTier || v.rules.usesTier {
		v.envs, v.envsComplete = s.envs.Load(r.Context())
	}
	if rs.usesWithin || v.rules.usesWithin {
		v.hierarchy, _ = s.hierarchy.Load(r.Context())
	}
	items := []map[string]any{}
	var found []problem
	for _, e := range ents {
		ps := v.problems(e)
		if pr := proposed[e.ref()]; pr != nil {
			if p := s.impact(r.Context(), v, rs.get(pr.ref), pr, inChange); p != nil {
				ps = append(ps, *p)[:min(len(ps)+1, maxProblems)]
			}
		}
		if len(ps) > 0 {
			items = append(items, map[string]any{"ref": e.ref(), "problems": ps})
			found = append(found, ps...)
		}
	}
	s.metrics.validated(r.Context(), in.Mode, start, len(ents), found)
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}
