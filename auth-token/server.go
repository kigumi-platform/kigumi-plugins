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
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/prometheus/client_golang/prometheus"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/audit"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/authz"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/buildinfo"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/health"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/identity"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/logs"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/metrics"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/permissions"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/route"
	openapiroute "kigumi.sadman.xyz/kigumi-plugins/sdk/go/route/openapi"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/shortlived"
	records "kigumi.sadman.xyz/kigumi-plugins/sdk/go/store"
)

// defaultPluginName is the plugin's name unless core configures another
// (KIGUMI_PLUGIN_NAME), which lets one binary run as several plugins.
const defaultPluginName = "auth-token"

const (
	defaultMount = "/tokens"
	maxBodyBytes = 64 << 10

	maxUserAgentLen = 256 // characters of a User-Agent kept

	defaultMaxLifetimeDays     = 90
	defaultDefaultLifetimeDays = 30
	defaultMaxPerUser          = 20
	defaultMaxIdleDays         = 45
	defaultHistoryDays         = 90
	maxLifetimeLimit           = 366 // a year, even across 29 February
	maxPerUserLimit            = 100
	maxExpiryWarnings          = 5

	day = 24 * time.Hour
)

type config struct {
	MaxLifetimeDays     int
	DefaultLifetimeDays int
	MaxPerUser          int
	MaxIdleDays         int // a token unused this long stops; 0 never
	HistoryDays         int // an ended token is listed this long
	KeyFile             string
	PreviousKeyFiles    []string
	Notify              notifyConfig
	CLILogin            cliLoginConfig
	Federation          federationConfig
}

// cliLoginConfig is how command-line tools may sign in (cli-login.v1).
type cliLoginConfig struct {
	Device          bool // the device flow, for machines without a browser
	MaxLifetimeDays int  // the longest their tokens last; at most maxLifetimeDays
}

// notifyConfig is what the plugin tells people through notify.v1. A leak
// is always told.
type notifyConfig struct {
	ExpiryWarningDays []int  // longest first
	Created           bool   // a service account's team, of a token made for it
	Revoked           bool   // an owner, of their token someone else revoked
	CLISignIn         bool   // an owner, of a command-line tool signed in as them
	LeakGroup         string // a group also told of leaks, such as security
}

type server struct {
	health health.Conditions // its answer to GET /_kigumi/health
	// metrics and auths: see metrics.go.
	metrics   *metrics.Registry
	auths     *prometheus.CounterVec
	exchanges *prometheus.CounterVec

	name     string // the configured plugin name
	dataDir  string
	token    [sha256.Size]byte // sha256 of the bearer token, compared in constant time
	db       *records.DB
	store    *store
	verifier *identity.Verifier
	authz    *authz.Client
	core     string // core's local URL
	client   *http.Client
	now      func() time.Time
	mux      *http.ServeMux
	audit    *audit.Recorder // records what it does in core's audit trail
	logins   *logins         // command-line sign-ins waiting for their person
	issuers  *issuers        // the keys of the issuers token exchange accepts
	// replays are the subject tokens exchanged, until they expire, so each
	// is exchanged once.
	replays *shortlived.Values

	// sending counts notifications on their way, so tests can wait.
	sending sync.WaitGroup
	sleep   func(time.Duration) // waits before trying a notification again

	mu      sync.RWMutex
	cfg     *config // nil until configured
	mounted string  // the plugin's mount, once core has said
}

// newServer keeps its tokens in db. dataDir, which may be empty, holds the
// token key unless keyFile names another. core is core's local URL, for its
// identity keys and permission checks.
func newServer(name, token string, db *records.DB, dataDir, core string) *server {
	core = strings.TrimRight(core, "/")
	client := &http.Client{Timeout: 5 * time.Second, Transport: logs.Transport(nil)}
	s := &server{
		name:     name,
		dataDir:  dataDir,
		token:    sha256.Sum256([]byte(token)),
		db:       db,
		store:    newStore(db),
		verifier: identity.NewVerifier(core, name, client),
		authz:    &authz.Client{Core: core, Token: token, HTTP: client},
		audit:    audit.New(core, token, audit.WithHTTP(client)),
		core:     core,
		client:   client,
		now:      time.Now,
		sleep:    time.Sleep,
	}
	s.logins = &logins{db: db, keys: s.store.hmacKeys}
	s.replays = shortlived.New(db, "exchanged", maxReplays)
	// Issuers are other services: allow them longer than core.
	s.issuers = &issuers{client: &http.Client{Timeout: 10 * time.Second, Transport: logs.Transport(nil)}, now: func() time.Time { return s.now() }}
	s.mux = http.NewServeMux()
	s.mux.HandleFunc("GET /_kigumi/manifest", s.handleManifest)
	s.mux.HandleFunc("GET /_kigumi/health", s.handleHealth)
	s.health.ReadyWhen(health.Configured, records.StoreReady, "KeyShared")
	s.health.SetSeverity(tokenKeys, health.SeverityWarning)
	s.initMetrics()
	s.mux.HandleFunc("PUT /_kigumi/config", health.TakeConfig(s.handleConfig))
	s.mux.HandleFunc("POST /_kigumi/cap/auth.v1/authenticate", s.handleAuthenticate)
	s.mux.HandleFunc("GET /_kigumi/cap/catalog-entity-ui.v1/extensions", handleExtensions)
	s.mux.HandleFunc("GET /_kigumi/cap/catalog-entity-ui.v1/presence", s.handlePresence)
	s.mux.HandleFunc("POST /_kigumi/cap/cli-login.v1/start", s.handleLoginStart)
	s.mux.HandleFunc("POST /_kigumi/cap/cli-login.v1/token", s.handleLoginToken)
	s.mux.HandleFunc("POST /_kigumi/cap/cli-login.v1/logout", s.handleLogout)
	s.mux.HandleFunc("POST "+exchangePath, s.handleExchange)
	s.mux.HandleFunc("GET /_kigumi/cap/entity-validator.v1/kinds", handleValidatedKinds)
	s.mux.HandleFunc("POST /_kigumi/cap/entity-validator.v1/validate", s.handleValidate)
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
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, code int, errCode, msg string) {
	writeJSON(w, code, map[string]any{"error": map[string]string{"code": errCode, "message": msg}})
}

// ---- config ----

func parseConfig(raw []byte) (*config, error) {
	var in struct {
		MaxLifetimeDays     *int     `json:"maxLifetimeDays"`
		DefaultLifetimeDays *int     `json:"defaultLifetimeDays"`
		MaxPerUser          *int     `json:"maxPerUser"`
		MaxIdleDays         *int     `json:"maxIdleDays"`
		HistoryDays         *int     `json:"historyDays"`
		KeyFile             string   `json:"keyFile"`
		PreviousKeyFiles    []string `json:"previousKeyFiles"`
		Notify              struct {
			ExpiryWarningDays *[]int `json:"expiryWarningDays"`
			Created           *bool  `json:"created"`
			Revoked           *bool  `json:"revoked"`
			CLISignIn         *bool  `json:"cliSignIn"`
			LeakGroup         string `json:"leakGroup"`
		} `json:"notify"`
		CLILogin struct {
			Device          *bool `json:"device"`
			MaxLifetimeDays *int  `json:"maxLifetimeDays"`
		} `json:"cliLogin"`
		Federation json.RawMessage `json:"federation"`
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		return nil, fmt.Errorf("invalid config: %w", err)
	}
	if dec.More() {
		return nil, errors.New("invalid config: trailing data")
	}
	c := &config{MaxLifetimeDays: defaultMaxLifetimeDays, DefaultLifetimeDays: defaultDefaultLifetimeDays, MaxPerUser: defaultMaxPerUser,
		MaxIdleDays: defaultMaxIdleDays, HistoryDays: defaultHistoryDays, KeyFile: in.KeyFile, PreviousKeyFiles: in.PreviousKeyFiles}
	c.Notify = notifyConfig{ExpiryWarningDays: []int{7, 1}, Created: true, Revoked: true, CLISignIn: true, LeakGroup: in.Notify.LeakGroup}
	if in.Notify.ExpiryWarningDays != nil {
		c.Notify.ExpiryWarningDays = slices.Clone(*in.Notify.ExpiryWarningDays)
	}
	if in.Notify.Created != nil {
		c.Notify.Created = *in.Notify.Created
	}
	if in.Notify.Revoked != nil {
		c.Notify.Revoked = *in.Notify.Revoked
	}
	if in.Notify.CLISignIn != nil {
		c.Notify.CLISignIn = *in.Notify.CLISignIn
	}
	c.CLILogin = cliLoginConfig{Device: true}
	if in.CLILogin.Device != nil {
		c.CLILogin.Device = *in.CLILogin.Device
	}
	if err := c.Notify.check(); err != nil {
		return nil, err
	}
	fed, err := parseFederation(in.Federation)
	if err != nil {
		return nil, err
	}
	c.Federation = fed
	if in.MaxIdleDays != nil {
		c.MaxIdleDays = *in.MaxIdleDays
	}
	if in.HistoryDays != nil {
		c.HistoryDays = *in.HistoryDays
	}
	if in.MaxLifetimeDays != nil {
		c.MaxLifetimeDays = *in.MaxLifetimeDays
	}
	if in.DefaultLifetimeDays != nil {
		c.DefaultLifetimeDays = *in.DefaultLifetimeDays
	} else {
		c.DefaultLifetimeDays = min(c.DefaultLifetimeDays, c.MaxLifetimeDays)
	}
	if in.MaxPerUser != nil {
		c.MaxPerUser = *in.MaxPerUser
	}
	c.CLILogin.MaxLifetimeDays = c.MaxLifetimeDays
	if in.CLILogin.MaxLifetimeDays != nil {
		c.CLILogin.MaxLifetimeDays = *in.CLILogin.MaxLifetimeDays
	}
	switch {
	case c.MaxLifetimeDays < 1 || c.MaxLifetimeDays > maxLifetimeLimit:
		return nil, fmt.Errorf("invalid maxLifetimeDays %d: want 1 to %d", c.MaxLifetimeDays, maxLifetimeLimit)
	case c.DefaultLifetimeDays < 1 || c.DefaultLifetimeDays > c.MaxLifetimeDays:
		return nil, fmt.Errorf("invalid defaultLifetimeDays %d: want 1 to maxLifetimeDays (%d)", c.DefaultLifetimeDays, c.MaxLifetimeDays)
	case c.MaxPerUser < 1 || c.MaxPerUser > maxPerUserLimit:
		return nil, fmt.Errorf("invalid maxPerUser %d: want 1 to %d", c.MaxPerUser, maxPerUserLimit)
	case c.MaxIdleDays < 0 || c.MaxIdleDays > maxLifetimeLimit:
		return nil, fmt.Errorf("invalid maxIdleDays %d: want 0 (never) to %d", c.MaxIdleDays, maxLifetimeLimit)
	case c.HistoryDays < 1 || c.HistoryDays > maxLifetimeLimit:
		return nil, fmt.Errorf("invalid historyDays %d: want 1 to %d", c.HistoryDays, maxLifetimeLimit)
	case c.CLILogin.MaxLifetimeDays < 1 || c.CLILogin.MaxLifetimeDays > c.MaxLifetimeDays:
		return nil, fmt.Errorf("invalid cliLogin.maxLifetimeDays %d: want 1 to maxLifetimeDays (%d)", c.CLILogin.MaxLifetimeDays, c.MaxLifetimeDays)
	}
	return c, nil
}

// check validates n and sorts its warning days, longest first.
func (n *notifyConfig) check() error {
	days := n.ExpiryWarningDays
	if len(days) > maxExpiryWarnings {
		return fmt.Errorf("invalid notify.expiryWarningDays: at most %d days", maxExpiryWarnings)
	}
	for _, d := range days {
		if d < 1 || d > maxLifetimeLimit {
			return fmt.Errorf("invalid notify.expiryWarningDays %d: want 1 to %d", d, maxLifetimeLimit)
		}
	}
	slices.Sort(days)
	if len(slices.Compact(slices.Clone(days))) != len(days) {
		return errors.New("invalid notify.expiryWarningDays: a day is listed twice")
	}
	slices.Reverse(days)
	if g := n.LeakGroup; g != "" && (!strings.HasPrefix(g, "group:") || len(g) > 255 || strings.ContainsFunc(g, unicode.IsSpace)) {
		return fmt.Errorf("invalid notify.leakGroup %q: want a group ref, such as group:default/security", g)
	}
	return nil
}

// applyConfig validates raw, loads the token keys and, if all is well,
// makes the server ready.
func (s *server) applyConfig(raw []byte) error {
	c, err := parseConfig(raw)
	if err != nil {
		return err
	}
	keys, err := loadKeys(s.dataDir, c)
	if err != nil {
		return err
	}
	s.store.setKeys(context.Background(), keys)
	s.store.setLimits(time.Duration(c.MaxIdleDays)*day, time.Duration(c.HistoryDays)*day)
	names := make([]string, len(c.Federation.Issuers))
	for i, is := range c.Federation.Issuers {
		names[i] = is.Name
	}
	s.store.setFederatedHistory(time.Duration(c.Federation.HistoryDays)*day, names)
	for _, is := range c.Federation.Issuers {
		for _, r := range exchangeResults {
			s.exchanges.WithLabelValues(is.Name, r)
		}
	}
	s.mu.Lock()
	s.cfg = c
	s.mu.Unlock()
	s.authz.Reset()
	return nil
}

// config returns the applied config, or nil before configuration.
func (s *server) config() *config {
	s.mu.RLock()
	defer s.mu.RUnlock()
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
	w.WriteHeader(http.StatusNoContent)
}

func (s *server) handleHealth(w http.ResponseWriter, r *http.Request) {
	s.health.SetConfigured(s.config() != nil)
	s.db.SetCondition(&s.health)
	s.store.shared.SetCondition(&s.health)
	s.health.Write(w)
}

func (s *server) handleManifest(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.manifest())
}

// managePermission lets a user see and revoke every user's tokens.
func (s *server) managePermission() string { return s.name + ".tokens.manage" }

// createPermission lets a user make tokens. Without a permission.v1
// provider everyone may.
func (s *server) createPermission() string { return s.name + ".tokens.create" }

// cliPermission lets a user approve command-line sign-ins (kigumi auth login).
// Without a permission.v1 provider everyone may.
func (s *server) cliPermission() string { return s.name + ".cli-tokens.create" }

// manifest is the plugin manifest core fetches from /_kigumi/manifest.
func (s *server) manifest() map[string]any {
	return map[string]any{
		"apiVersion":  "kigumi/v1",
		"database":    true,
		"telemetry":   map[string]any{"metrics": map[string]any{"prefix": metrics.Prefix(defaultPluginName)}},
		"name":        s.name,
		"version":     buildinfo.Version(),
		"description": "API tokens: tools call kigumi's API as the user who made the token, or pipelines as a service account, with what it may do; CI jobs exchange their platform's token for one",
		"title":       "API tokens",
		"provides":    []string{"auth.v1", "catalog-entity-ui.v1", "cli-login.v1", "token-exchange.v1", "entity-validator.v1"},
		"public":      []string{accountCardModule}, // the catalog card, loaded by sandboxed frames
		"optional":    []string{"permission.v1", "catalog.v1", "notify.v1"},
		"whenDown":    map[string]string{"permission.v1": "refuse", "catalog.v1": "refuse", "notify.v1": "hide"},
		// What it may make the provider do when it calls for a person; core
		// withholds the contracts' other permissions.
		"delegation": map[string][]string{"catalog.v1": {permissions.CatalogEntityRead}},
		// What it tells people about their tokens.
		"notifications": topics,
		"audit":         map[string]any{"types": s.auditTypes()},
		"mount":         defaultMount,
		"runtime":       map[string]any{"localFs": true},
		"ui": map[string]any{
			"entry": "/",
			"menu": []map[string]any{
				{"label": "API tokens", "path": "/", "icon": "key", "order": 50},
				// For every member of a team that owns an account, so all can
				// revoke its tokens; making them is what the permission gates.
				{"label": "Service account tokens", "path": "/accounts", "icon": "key", "order": 51},
				{"label": "API tokens", "path": "/all", "section": "admin", "icon": "key", "order": 50, "permission": s.managePermission()},
			},
		},
		"api": map[string]any{"openapi": "/openapi.yml"},
		// Asked about requests with an Authorization header; its pages are
		// for signed-in users, not a way to sign in.
		// It hands over service accounts too: their tokens act as the account.
		"auth": map[string]any{"label": "API tokens", "icon": "key", "login": false, "serviceAccounts": true, "bearerPrefixes": []string{tokenPrefix}},
		"permissions": []map[string]string{
			{"name": s.createPermission(), "description": "Make API tokens; without a permission plugin everyone may"},
			{"name": s.cliPermission(), "description": "Approve command-line sign-ins (kigumi auth login); without a permission plugin everyone may"},
			{"name": s.managePermission(), "description": "See and revoke every user's API tokens, and make tokens for any service account"},
			{"name": s.accountPermission(), "description": "Make tokens for the service accounts your groups own; without a permission plugin everyone in the owning group may"},
		},
		"configSchema": map[string]any{
			"type":                 "object",
			"additionalProperties": false,
			"properties": map[string]any{
				"maxLifetimeDays": map[string]any{"type": "integer", "minimum": 1, "maximum": maxLifetimeLimit, "default": defaultMaxLifetimeDays,
					"description": "The longest a token may last, in days; every token expires"},
				"defaultLifetimeDays": map[string]any{"type": "integer", "minimum": 1, "maximum": maxLifetimeLimit, "default": defaultDefaultLifetimeDays,
					"description": "How long a new token lasts unless its maker chooses otherwise, in days; at most maxLifetimeDays"},
				"maxPerUser": map[string]any{"type": "integer", "minimum": 1, "maximum": maxPerUserLimit, "default": defaultMaxPerUser,
					"description": "How many tokens in force one user may have"},
				"maxIdleDays": map[string]any{"type": "integer", "minimum": 0, "maximum": maxLifetimeLimit, "default": defaultMaxIdleDays,
					"description": "A token unused this many days, or never used this long after it was made, stops for good; 0 for never"},
				"historyDays": map[string]any{"type": "integer", "minimum": 1, "maximum": maxLifetimeLimit, "default": defaultHistoryDays,
					"description": "How many days an ended token (revoked, reported leaked, expired or unused) stays listed, with why and by whom, before it is deleted"},
				"keyFile": map[string]any{"type": "string",
					"description": "File holding the secret key tokens are hashed with (HMAC-SHA256), at least 32 bytes, such as a mounted secret; unset, a key the plugin makes in its data directory"},
				"previousKeyFiles": map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "default": []string{},
					"description": "Files of other keys to accept, such as the one before keyFile, so tokens made under them keep working; each is moved to keyFile when next used"},
				"cliLogin": map[string]any{"type": "object", "additionalProperties": false,
					"description": "How command-line tools, such as kigumi auth login, may sign in as people (cli-login.v1)",
					"properties": map[string]any{
						"device": map[string]any{"type": "boolean", "default": true,
							"description": "Allow the device flow, which signs in a machine without a browser with a code entered on another device; false leaves only the browser (loopback) flow"},
						"maxLifetimeDays": map[string]any{"type": "integer", "minimum": 1, "maximum": maxLifetimeLimit,
							"description": "The longest a command-line tool's token may last, in days; at most maxLifetimeDays, and maxLifetimeDays when unset"},
					}},
				"federation": map[string]any{"type": "object", "additionalProperties": false,
					"description": "Workload identity federation (token-exchange.v1): the issuers whose tokens CI jobs and other machines may exchange for a short-lived token of a service account, which a ServiceAccount's spec.federation rules must also accept",
					"properties": map[string]any{
						"issuers": map[string]any{"type": "array", "maxItems": maxFederationIssuers, "default": []any{},
							"description": "The issuers accepted; none, and nothing can be exchanged",
							"items": map[string]any{"type": "object", "additionalProperties": false, "required": []string{"issuer", "audience"},
								"properties": map[string]any{
									"issuer": map[string]any{"type": "string",
										"description": "The issuer as its tokens' iss says it, exactly, such as https://token.actions.githubusercontent.com; https, or http on a loopback host"},
									"audience": map[string]any{"type": "string",
										"description": "What its tokens' aud must hold, such as this site's URL; CI jobs ask their platform for a token for it"},
									"name": map[string]any{"type": "string", "pattern": issuerLabelRE.String(),
										"description": "Its name in metrics, logs and token lists; from the issuer's host when unset, such as token-actions-githubusercontent-com"},
									"jwksUrl": map[string]any{"type": "string",
										"description": "Where its keys are published; from its OpenID discovery document when unset"},
									"caFile": map[string]any{"type": "string",
										"description": "A PEM file of the CAs its discovery and keys endpoints' certificates may chain to, besides the system's: for an issuer behind a private CA, such as self-managed GitLab or a Kubernetes cluster. Read when the config is applied"},
									"claims": map[string]any{"type": "object",
										"additionalProperties": map[string]any{"oneOf": []any{map[string]any{"type": "string"}, map[string]any{"type": "array", "items": map[string]any{"type": "string"}}}},
										"description":          "Claims every token of the issuer must have, whatever the account's rule says, as patterns (* for any run) or lists of them: lock it to your organisation, such as repository_owner: acme"},
									"requireClaims": map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "default": []string{},
										"description": "Claims every trust rule for the issuer must pin with a pattern other than * alone, such as [repository]; a rule that does not accepts nothing"},
								}}},
						"maxLifetimeMinutes": map[string]any{"type": "integer", "minimum": 1, "maximum": maxFederationLifetime, "default": defaultFederationLifetime,
							"description": "The longest an exchanged token lasts, in minutes; a rule or the request may ask for less"},
						"maxInForce": map[string]any{"type": "integer", "minimum": 1, "maximum": maxFederationInForce, "default": defaultFederationInForce,
							"description": "How many exchanged tokens one service account may have in force; counted apart from maxPerUser"},
						"historyDays": map[string]any{"type": "integer", "minimum": 1, "maximum": maxLifetimeLimit, "default": defaultFederationHistory,
							"description": "How many days an ended exchanged token stays listed before it is deleted"},
					}},
				"notify": map[string]any{"type": "object", "additionalProperties": false,
					"description": "What owners are told through a notifications plugin (notify.v1); a token reported leaked is always told",
					"properties": map[string]any{
						"expiryWarningDays": map[string]any{"type": "array", "maxItems": maxExpiryWarnings, "uniqueItems": true, "default": []int{7, 1},
							"items":       map[string]any{"type": "integer", "minimum": 1, "maximum": maxLifetimeLimit},
							"description": "Tell owners this many days before a token expires or stops for going unused; [] for never"},
						"created": map[string]any{"type": "boolean", "default": true,
							"description": "Tell a service account's team when someone makes it a token"},
						"revoked": map[string]any{"type": "boolean", "default": true,
							"description": "Tell owners when someone else revokes their token"},
						"cliSignIn": map[string]any{"type": "boolean", "default": true,
							"description": "Tell people when a command-line tool, such as kigumi auth login, is signed in as them"},
						"leakGroup": map[string]any{"type": "string",
							"description": "A group also told when a token is reported leaked, such as group:default/security"},
					}},
			},
		},
	}
}

// ---- auth.v1 ----

type authIdentity struct {
	Sub string `json:"sub"`
	// Delegated has core give the request the owner as it knows them now,
	// with their current groups, and refuse it once the owner is gone or
	// has not signed in for long.
	Delegated bool `json:"delegated,omitempty"`
	// Credential is the token's id, so core rate-limits each token on its
	// own, apart from its owner's browser.
	Credential string `json:"credential"`
	// Scopes and Permissions narrow what the token may do; core enforces
	// them.
	Scopes      []string `json:"scopes,omitempty"`
	Permissions []string `json:"permissions,omitempty"`
}

// handleAuthenticate recognises requests with a bearer token of this
// plugin's that is in force, as the token's owner. Anything else is not
// this plugin's to answer: {"identity": null}.
func (s *server) handleAuthenticate(w http.ResponseWriter, r *http.Request) {
	if s.config() == nil {
		writeError(w, http.StatusServiceUnavailable, "not_configured", "the plugin has not received its configuration yet")
		return
	}
	var req struct {
		Headers struct {
			Authorization []string `json:"Authorization"`
		} `json:"headers"`
		Client struct {
			IP        string `json:"ip"`
			UserAgent string `json:"userAgent"`
		} `json:"client"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, maxBodyBytes)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	result := authNone
	defer func() { s.auths.WithLabelValues(result).Inc() }()
	for _, v := range req.Headers.Authorization {
		scheme, cred, ok := strings.Cut(v, " ")
		tok := strings.TrimSpace(cred)
		if !ok || !strings.EqualFold(scheme, "Bearer") || !wellFormed(tok) {
			continue
		}
		rec, err := s.store.use(r.Context(), tok, cleanClient(req.Client.IP, req.Client.UserAgent))
		switch {
		case errors.Is(err, errEnded):
			result = authEnded
			continue
		case errors.Is(err, errNotFound):
			if result == authNone {
				result = authUnknown
			}
			continue
		case err != nil:
			result = authFailed
			writeStoreError(w, r, err)
			return
		}
		result = authSuccess
		// A person's token acts as them as core knows them now; a service
		// account's as its entity says, which core reads itself.
		writeJSON(w, http.StatusOK, map[string]any{"identity": authIdentity{Sub: rec.Owner.Sub, Delegated: !isAccount(rec.Owner.Sub), Scopes: rec.Scopes, Permissions: rec.Permissions, Credential: rec.ID}})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"identity": nil})
}

// cleanClient answers where core says a request came from, leaving out an
// address that is not one and keeping a User-Agent short and printable.
func cleanClient(ip, ua string) client {
	addr, err := netip.ParseAddr(ip)
	if err != nil {
		return client{}
	}
	ua = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, ua)
	if r := []rune(ua); len(r) > maxUserAgentLen {
		ua = string(r[:maxUserAgentLen])
	}
	return client{IP: addr.Unmap().String(), UserAgent: ua}
}

// run writes last use down every interval until ctx ends, then a final time.
// One replica also tends the tokens.
func (s *server) run(ctx context.Context, interval time.Duration) {
	var jobs sync.WaitGroup
	jobs.Go(func() { s.store.shared.Run(ctx) })
	jobs.Go(func() { s.db.Lead(ctx, "tend", func(ctx context.Context) { s.tend(ctx, interval) }) })
	t := time.NewTicker(interval)
	defer t.Stop()
	flush := func(ctx context.Context) {
		if err := s.store.flush(ctx); err != nil {
			slog.WarnContext(ctx, "cannot save when tokens were last used", "err", err)
		}
	}
	for {
		s.checkKeys(ctx)
		select {
		case <-ctx.Done():
			jobs.Wait()
			last, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
			defer cancel()
			flush(last)
			return
		case <-t.C:
			flush(ctx)
		}
	}
}

// tend ends unused tokens and deletes tokens and command-line sign-ins that
// ended long ago every interval, ends removed service accounts' tokens every
// accountCheckEvery and tells owners of tokens that stop soon.
func (s *server) tend(ctx context.Context, interval time.Duration) {
	t := time.NewTicker(interval)
	defer t.Stop()
	accounts := time.NewTicker(accountCheckEvery)
	defer accounts.Stop()
	// The first check waits for core, which is still starting its plugins.
	expiry := time.NewTicker(firstExpiryCheck)
	defer expiry.Stop()
	missing := map[string]time.Time{}
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			unused, err := s.store.sweep(ctx)
			if err != nil {
				slog.WarnContext(ctx, "cannot end unused tokens; trying again in a minute", "err", err)
			}
			for _, rec := range unused {
				slog.InfoContext(ctx, "API token ended", "audit", true, "token", rec.ID, "name", rec.Name, "owner", rec.Owner.Sub, "reason", endUnused, "lastUsed", rec.LastUsed)
			}
			s.reportEnded(nil, unused, endUnused, "")
			if err := s.logins.sweep(ctx); err != nil {
				slog.WarnContext(ctx, "cannot delete old command-line sign-ins; trying again in a minute", "err", err)
			}
		case <-accounts.C:
			s.checkAccounts(ctx, missing)
		case <-expiry.C:
			expiry.Reset(expiryCheckEvery)
			s.warnExpiring(ctx)
		}
	}
}

// tokenKeys is the condition of tokens under a key this replica of the plugin
// does not have.
const tokenKeys = "TokenKeys"

// checkKeys says in the plugin's health when tokens in force are under a
// key that is not configured, as when replicas have different keys.
func (s *server) checkKeys(ctx context.Context) {
	if s.config() == nil {
		return
	}
	n, err := s.store.lost(ctx)
	switch {
	case err != nil: // StoreReady says so
	case n == 0:
		s.health.Set(tokenKeys, true, "KeysPresent", "")
	default:
		s.health.Set(tokenKeys, false, "KeyMissing", strconv.Itoa(n)+" API tokens were made with a key that is not configured, so they don't work. Give every replica the same keyFile, and keep the key before it in previousKeyFiles.")
	}
}

// apiRoutes names the API's requests for core's metrics, by the API
// document's paths.
var apiRoutes = openapiroute.MustPaths(openapiDoc)
