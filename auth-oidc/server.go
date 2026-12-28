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
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/prometheus/client_golang/prometheus"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/authz"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/buildinfo"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/health"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/logs"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/metrics"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/oidc"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/route"
	openapiroute "kigumi.sadman.xyz/kigumi-plugins/sdk/go/route/openapi"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/shortlived"
	records "kigumi.sadman.xyz/kigumi-plugins/sdk/go/store"

	"kigumi.sadman.xyz/kigumi/spec"
)

// defaultPluginName is the plugin's name unless core configures another
// (KIGUMI_PLUGIN_NAME), which lets one binary run as several plugins.
const defaultPluginName = "auth-oidc"

const (
	// revalidate is how often core asks whether a session still stands, so
	// a sign-in the provider ended through back-channel logout ends in core
	// within it even when telling core failed.
	revalidate = "1m"
	// coreTimeout bounds each call to core.
	coreTimeout = 5 * time.Second
	defaultTTL  = 12 * time.Hour
	// defaultIdentityRefresh is how often, with lookup, an open session's
	// user is taken anew from the provider.
	defaultIdentityRefresh = time.Hour
	defaultLabel           = "Sign in with SSO"
	defaultIcon            = "key"
	defaultUsernameClaim   = "preferred_username"
	defaultPrefix          = "/oidc"
	maxBodyBytes           = 1 << 20
	maxSecretBytes         = 4 << 10
)

var defaultScopes = []string{"openid", "profile", "email"}

type config struct {
	Issuer        string
	ClientID      string
	Scopes        []string
	Label         string
	Icon          string
	UsernameClaim string
	// UsernameDomains, when set, are the domains a username claim such as
	// email must be in; the domain is taken off the user name. With
	// usernameClaim email they default to EmailDomains.
	UsernameDomains []string
	// Allow maps claims to the values one of which each must have to sign
	// in, such as hd or tid; EmailDomains are the domains of the verified
	// email address that may sign in. Either may be empty, for none.
	Allow        map[string][]string
	EmailDomains []string
	// GroupsClaim, when set, is the claim with the groups the provider puts
	// the user in. GroupsAs says what kigumi makes of them: "mapped" (the
	// default) hands them over as the provider's group ids, which become
	// groups where catalog Group entities map them; "names" hands over the
	// ones that are kigumi group names as groups.
	GroupsClaim           string
	GroupsAs              string
	RedirectURL           string // "" derives it from KIGUMI_BASE_URL and the mount
	PostLogoutRedirectURL string // "" means KIGUMI_BASE_URL + "/"
	SessionTTL            time.Duration
	// Lookup keeps each user's refresh token (scope offline_access) to tell
	// core who a user is now, so their API tokens stop once the provider
	// no longer vouches for them.
	Lookup bool
	// IdentityRefresh is, with Lookup, how old what the plugin knows of a
	// user may be before a session check takes it anew from the provider:
	// so an open session loses a group the provider took away, and ends
	// once the provider no longer vouches for the user. 0 for never.
	IdentityRefresh time.Duration
	// KeyFile holds the key refresh tokens are encrypted with, and
	// PreviousKeyFiles the ones used before it.
	KeyFile          string
	PreviousKeyFiles []string

	// clientSecret is read from clientSecretFile. It is never logged and
	// never leaves the plugin except to the token endpoint.
	clientSecret string
}

var scopeRE = regexp.MustCompile(`^[\x21\x23-\x5b\x5d-\x7e]+$`) // RFC 6749 scope-token

// parseConfig validates a config document and reads the client secret file.
// baseURL is KIGUMI_BASE_URL, needed when redirectURL is not set.
func parseConfig(raw []byte, baseURL string) (*config, error) {
	var in struct {
		Issuer           *string             `json:"issuer"`
		ClientID         *string             `json:"clientId"`
		ClientSecretFile *string             `json:"clientSecretFile"`
		Scopes           []string            `json:"scopes"`
		Label            *string             `json:"label"`
		Icon             *string             `json:"icon"`
		UsernameClaim    *string             `json:"usernameClaim"`
		UsernameDomains  []string            `json:"usernameDomains"`
		Allow            map[string][]string `json:"allow"`
		EmailDomains     []string            `json:"emailDomains"`
		Groups           *struct {
			Claim string `json:"claim"`
			As    string `json:"as"`
		} `json:"groups"`
		RedirectURL           *string  `json:"redirectURL"`
		PostLogoutRedirectURL *string  `json:"postLogoutRedirectURL"`
		SessionTTL            *string  `json:"sessionTTL"`
		Lookup                *bool    `json:"lookup"`
		IdentityRefresh       *string  `json:"identityRefresh"`
		KeyFile               string   `json:"keyFile"`
		PreviousKeyFiles      []string `json:"previousKeyFiles"`
	}
	if !isJSONObject(raw) {
		return nil, errors.New("invalid config: a JSON object is required")
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		return nil, fmt.Errorf("invalid config: %w", err)
	}
	if dec.More() {
		return nil, errors.New("invalid config: trailing data")
	}
	c := &config{Scopes: defaultScopes, Label: defaultLabel, Icon: defaultIcon, UsernameClaim: defaultUsernameClaim, SessionTTL: defaultTTL}

	if in.Issuer == nil || *in.Issuer == "" {
		return nil, errors.New("invalid config: issuer is required")
	}
	if err := oidc.CheckEndpoint(*in.Issuer); err != nil {
		return nil, fmt.Errorf("invalid issuer: %w", err)
	}
	if u, _ := url.Parse(*in.Issuer); u.RawQuery != "" {
		return nil, errors.New("invalid issuer: no query allowed")
	}
	c.Issuer = *in.Issuer
	if in.ClientID == nil || *in.ClientID == "" {
		return nil, errors.New("invalid config: clientId is required")
	}
	c.ClientID = *in.ClientID
	if in.Scopes != nil {
		if !slices.Contains(in.Scopes, "openid") {
			return nil, errors.New("invalid scopes: openid is required")
		}
		for _, s := range in.Scopes {
			if !scopeRE.MatchString(s) {
				return nil, fmt.Errorf("invalid scope %q", s)
			}
		}
		c.Scopes = in.Scopes
	}
	if in.Label != nil {
		if n := utf8.RuneCountInString(*in.Label); n < 1 || n > 64 {
			return nil, errors.New("invalid label: want 1 to 64 characters")
		}
		c.Label = *in.Label
	}
	if in.Icon != nil {
		if !slices.Contains(spec.Icons, *in.Icon) {
			return nil, errors.New("invalid icon: want a name from the shell's sprite")
		}
		c.Icon = *in.Icon
	}
	if in.UsernameClaim != nil {
		if *in.UsernameClaim == "" {
			return nil, errors.New("invalid usernameClaim: must not be empty")
		}
		c.UsernameClaim = *in.UsernameClaim
	}
	if len(in.Allow) > 20 {
		return nil, errors.New("invalid allow: at most 20 claims")
	}
	for claim, values := range in.Allow {
		if claim == "" || len(values) == 0 || len(values) > 50 || slices.Contains(values, "") {
			return nil, fmt.Errorf("invalid allow.%s: want 1 to 50 values, none empty", claim)
		}
	}
	c.Allow = in.Allow
	if len(in.EmailDomains) > 50 {
		return nil, errors.New("invalid emailDomains: at most 50")
	}
	for _, d := range in.EmailDomains {
		d = strings.ToLower(d)
		if !domainRE.MatchString(d) {
			return nil, fmt.Errorf("invalid emailDomains entry %q: want a domain name, such as corp.example", d)
		}
		c.EmailDomains = append(c.EmailDomains, d)
	}
	if g := in.Groups; g != nil {
		switch {
		case g.Claim == "":
			return nil, errors.New("invalid groups.claim: must not be empty")
		case g.As == "":
			g.As = "mapped"
		case g.As != "mapped" && g.As != "names":
			return nil, fmt.Errorf("invalid groups.as %q: want mapped or names", g.As)
		}
		c.GroupsClaim, c.GroupsAs = g.Claim, g.As
	}
	if len(in.UsernameDomains) > 50 {
		return nil, errors.New("invalid usernameDomains: at most 50")
	}
	for _, d := range in.UsernameDomains {
		d = strings.ToLower(d)
		if !domainRE.MatchString(d) {
			return nil, fmt.Errorf("invalid usernameDomains entry %q: want a domain name, such as corp.example", d)
		}
		c.UsernameDomains = append(c.UsernameDomains, d)
	}
	if c.UsernameClaim == "email" && len(c.UsernameDomains) == 0 {
		c.UsernameDomains = c.EmailDomains
	}
	if c.UsernameClaim == "email" && len(c.UsernameDomains) == 0 {
		return nil, errors.New("invalid config: usernameClaim email needs emailDomains (or usernameDomains), the domains whose addresses become user names: carol@corp.example is carol")
	}
	for _, u := range []struct {
		key string
		in  *string
		dst *string
	}{{"redirectURL", in.RedirectURL, &c.RedirectURL}, {"postLogoutRedirectURL", in.PostLogoutRedirectURL, &c.PostLogoutRedirectURL}} {
		if u.in == nil {
			continue
		}
		if p, err := url.Parse(*u.in); err != nil || (p.Scheme != "http" && p.Scheme != "https") || p.Host == "" || p.Fragment != "" {
			return nil, fmt.Errorf("invalid %s %q: want an absolute http or https URL", u.key, *u.in)
		}
		*u.dst = *u.in
	}
	if c.RedirectURL == "" && !validBaseURL(baseURL) {
		return nil, errors.New("invalid config: set redirectURL, or run under core, which sets KIGUMI_BASE_URL")
	}
	if in.SessionTTL != nil {
		d, err := time.ParseDuration(*in.SessionTTL)
		if err != nil || d < time.Minute {
			return nil, fmt.Errorf("invalid sessionTTL %q: want a Go duration of at least 1m, such as 12h", *in.SessionTTL)
		}
		c.SessionTTL = d
	}
	if in.Lookup != nil && *in.Lookup {
		c.Lookup = true
		c.IdentityRefresh = defaultIdentityRefresh
		if !slices.Contains(c.Scopes, offlineAccess) {
			c.Scopes = append(slices.Clone(c.Scopes), offlineAccess)
		}
	}
	if in.IdentityRefresh != nil {
		d, err := time.ParseDuration(*in.IdentityRefresh)
		if err != nil || d != 0 && d < time.Minute {
			return nil, fmt.Errorf("invalid identityRefresh %q: want a Go duration of at least 1m, such as 1h, or 0 for never", *in.IdentityRefresh)
		}
		if !c.Lookup {
			return nil, errors.New("invalid identityRefresh: it needs lookup: true, which keeps the refresh tokens it uses")
		}
		c.IdentityRefresh = d
	}
	if (in.KeyFile != "" || len(in.PreviousKeyFiles) > 0) && !c.Lookup {
		return nil, errors.New("invalid keyFile: it needs lookup: true, which keeps the refresh tokens it encrypts")
	}
	c.KeyFile, c.PreviousKeyFiles = in.KeyFile, in.PreviousKeyFiles
	// The file last, so a config with a bad value does not touch the disk.
	if in.ClientSecretFile != nil && *in.ClientSecretFile != "" {
		secret, err := readSecret(*in.ClientSecretFile)
		if err != nil {
			return nil, err
		}
		c.clientSecret = secret
	}
	return c, nil
}

// readSecret reads a client secret file, dropping one trailing newline. Errors
// name the file, never its content.
func readSecret(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", fmt.Errorf("invalid clientSecretFile: %w", err)
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, maxSecretBytes+1))
	if err != nil {
		return "", fmt.Errorf("invalid clientSecretFile: %w", err)
	}
	if len(b) > maxSecretBytes {
		return "", fmt.Errorf("invalid clientSecretFile %s: larger than %d bytes", path, maxSecretBytes)
	}
	s := strings.TrimSuffix(strings.TrimSuffix(string(b), "\n"), "\r")
	if s == "" {
		return "", fmt.Errorf("invalid clientSecretFile %s: empty", path)
	}
	return s, nil
}

func validBaseURL(s string) bool {
	u, err := url.Parse(s)
	return err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != ""
}

type server struct {
	health health.Conditions // its answer to GET /_kigumi/health
	// metrics and what it counts: see metrics.go.
	metrics              *metrics.Registry
	callbacks, refreshes *prometheus.CounterVec

	name    string            // the configured plugin name
	token   [sha256.Size]byte // sha256 of the bearer token, compared in constant time
	db      *records.DB
	dataDir string
	baseURL string // KIGUMI_BASE_URL, without a trailing slash
	now     func() time.Time
	// client is used for every call to the provider; tests replace it.
	client *http.Client
	// core is KIGUMI_CORE, where sign-ins are handed over, and coreToken
	// the plugin token to call it with.
	core       string
	coreToken  string
	coreClient *http.Client
	signins    *signinStore
	grants     *grantStore
	subjects   *subjectStore
	flows      *flowStore
	perms      *authz.Client // see permissions
	permsOnce  sync.Once
	seen       *seenLogouts
	mux        *http.ServeMux
	// retryAt is when a session check may ask the provider again about a
	// user after it could not be asked, by user. Each replica finds out by
	// itself.
	retryMu sync.Mutex
	retryAt map[string]time.Time

	mu  sync.RWMutex
	cfg *config   // nil until configured
	idp *provider // for cfg.Issuer
}

// newServer keeps its records in db. dataDir, which may be empty, holds the
// key for refresh tokens unless keyFile names another.
func newServer(token string, db *records.DB, dataDir, baseURL string) *server {
	s := &server{name: defaultPluginName, db: db, dataDir: dataDir,
		token:   sha256.Sum256([]byte(token)),
		baseURL: strings.TrimRight(baseURL, "/"),
		now:     time.Now,
		client:  &http.Client{Timeout: 10 * time.Second, Transport: logs.Transport(nil)},

		coreToken:  token,
		coreClient: &http.Client{Timeout: coreTimeout, Transport: logs.Transport(nil)},
	}
	s.setKeyCondition(nil)
	now := func() time.Time { return s.now() }
	s.signins = &signinStore{db: db, now: now}
	s.grants = &grantStore{db: db, now: now, shared: shortlived.NewSharedKey(db, "grants")}
	s.subjects = &subjectStore{db: db, now: now}
	s.health.SetSeverity(grantsReadable, health.SeverityWarning)
	s.flows = &flowStore{kept: shortlived.New(db, "flow", maxFlows)}
	s.seen = &seenLogouts{kept: shortlived.New(db, "logout", maxSeenLogouts)}
	s.mux = http.NewServeMux()
	s.mux.HandleFunc("GET /_kigumi/manifest", s.handleManifest)
	s.mux.HandleFunc("GET /_kigumi/health", s.handleHealth)
	s.initMetrics()
	s.mux.HandleFunc("PUT /_kigumi/config", health.TakeConfig(s.handleConfig))
	s.mux.HandleFunc("POST /_kigumi/cap/auth.v1/authenticate", s.handleAuthenticate)
	s.mux.HandleFunc("POST /_kigumi/cap/auth.v1/session", s.handleSession)
	s.mux.HandleFunc("POST /_kigumi/cap/auth.v1/logout", s.handleLogoutCall)
	s.mux.HandleFunc("POST /_kigumi/cap/auth.v1/user", s.handleUser)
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
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(v)
}

func isJSONObject(b []byte) bool {
	b = bytes.TrimSpace(b)
	return len(b) > 0 && b[0] == '{'
}

// applyConfig validates raw and, if valid, makes the server ready. A new
// issuer gets a fresh provider (and so fresh discovery and keys).
func (s *server) applyConfig(raw []byte) error {
	c, err := parseConfig(raw, s.baseURL)
	if err != nil {
		return err
	}
	var keys []sealKey
	if c.Lookup {
		if keys, err = loadSealKeys(s.dataDir, c.KeyFile, c.PreviousKeyFiles); err != nil {
			return err
		}
	}
	s.grants.setKeys(keys)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.idp == nil || s.idp.issuer != c.Issuer {
		s.idp = newProvider(c.Issuer, func() time.Time { return s.now() })
		s.idp.client = s.client
	}
	s.cfg = c
	// Core pushes config again when the plugins change, such as when a
	// permission plugin is added.
	s.permissions().Reset()
	return nil
}

// current returns the applied config and its provider, or nil before configuration.
func (s *server) current() (*config, *provider) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.cfg, s.idp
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

// handleHealth is ready once configured, with its records there and the key
// the other replicas have. It does not wait for the provider: sessions keep
// working while that is down, and the sign-in page says so.
func (s *server) handleHealth(w http.ResponseWriter, r *http.Request) {
	cfg, idp := s.current()
	s.health.SetConfigured(cfg != nil)
	s.db.SetCondition(&s.health)
	s.setKeyCondition(cfg)
	// Discovery happens at the first sign-in and is kept an hour. It is for
	// admins: the sign-in page says when the provider is away.
	var d *discovery
	if idp != nil {
		idp.probe()
		d = idp.discovered.Load()
	}
	switch {
	case cfg == nil:
		s.health.Remove("ProviderDiscovered")
	case d == nil:
		s.health.SetStatus("ProviderDiscovered", health.Unknown, "NotYetNeeded", "The identity provider is asked at the first sign-in")
	case d.err == "":
		s.health.Set("ProviderDiscovered", true, "Discovered", "")
	case d.kept:
		s.health.Set("ProviderDiscovered", false, "RefreshFailed", "Refreshing the identity provider's discovery failed, so the previous one stays in use: "+d.err)
	default:
		s.health.Set("ProviderDiscovered", false, "DiscoveryFailed", "Sign-ins fail: "+d.err)
	}
	s.health.Write(w)
}

// handleManifest serves the manifest. auth.label follows the applied config,
// which in managed mode is KIGUMI_CONFIG, applied before the server listens.
func (s *server) handleManifest(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.manifest())
}

// manifest is the plugin manifest core fetches from /_kigumi/manifest.
func (s *server) manifest() map[string]any {
	label, icon := defaultLabel, defaultIcon
	if cfg, _ := s.current(); cfg != nil {
		label, icon = cfg.Label, cfg.Icon
	}
	str := func(desc string) map[string]any { return map[string]any{"type": "string", "description": desc} }
	return map[string]any{
		"apiVersion":  "kigumi/v1",
		"database":    true,
		"telemetry":   map[string]any{"metrics": map[string]any{"prefix": metrics.Prefix(defaultPluginName)}},
		"name":        s.name,
		"version":     buildinfo.Version(),
		"description": "Single sign-on with an OpenID Connect provider (authorization code flow with PKCE)",
		"title":       "Single sign-on",
		"provides":    []string{"auth.v1"},
		"mount":       defaultPrefix,
		// The client secret and the key for refresh tokens are files on the host.
		"runtime": map[string]any{"localFs": true},
		"ui":      map[string]any{"entry": "/login"},
		"api":     map[string]any{"openapi": "/openapi.yml"},
		"permissions": []map[string]any{
			{"name": s.managePermission(), "description": "Release a user name, so another account at the sign-in provider can take it"},
		},
		// Core keeps the sessions; the plugin signs users in, hears of
		// sign-outs to end them at the provider, and answers session checks.
		"auth": map[string]any{"label": label, "icon": icon, "anonymous": false, "sessions": "core", "revalidate": revalidate, "logout": true, "lookup": true, "reauth": true, "bearerPrefixes": []string{}},
		"configSchema": map[string]any{
			"type":                 "object",
			"additionalProperties": false,
			"required":             []string{"issuer", "clientId"},
			"properties": map[string]any{
				"issuer":           str("OpenID provider issuer URL; discovery is <issuer>/.well-known/openid-configuration"),
				"clientId":         str("OAuth client id registered at the provider"),
				"clientSecretFile": str("Path of a file holding the client secret; omit for a public client"),
				"scopes":           map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "default": defaultScopes, "description": "Scopes to request; must include openid"},
				"label":            map[string]any{"type": "string", "minLength": 1, "maxLength": 64, "default": defaultLabel, "description": "Text of this login's button on the sign-in chooser"},
				"icon":             map[string]any{"type": "string", "enum": spec.Icons, "default": defaultIcon, "description": "Icon of this login on the sign-in chooser"},
				"usernameClaim":    map[string]any{"type": "string", "minLength": 1, "default": defaultUsernameClaim, "description": "ID token claim used as the kigumi user name"},
				"usernameDomains":  map[string]any{"type": "array", "maxItems": 50, "items": map[string]any{"type": "string"}, "description": "Domains the username claim must be in, taken off the user name: carol@corp.example is carol. With usernameClaim email, default emailDomains"},
				"allow": map[string]any{"type": "object", "maxProperties": 20, "description": "Claims a user must have to sign in: claim name to allowed values, any one of which must match, such as hd: [corp.example] for Google or tid: [<tenant id>] for Entra",
					"additionalProperties": map[string]any{"type": "array", "minItems": 1, "maxItems": 50, "items": map[string]any{"type": "string", "minLength": 1}}},
				"emailDomains": map[string]any{"type": "array", "maxItems": 50, "items": map[string]any{"type": "string"}, "description": "Domains of the verified email address (email_verified) that may sign in"},
				"groups": map[string]any{"type": "object", "additionalProperties": false, "required": []string{"claim"},
					"description": "Hand over the groups the provider puts the user in. Off by default",
					"properties": map[string]any{
						"claim": map[string]any{"type": "string", "minLength": 1, "description": "ID token claim with the groups, such as groups"},
						"as": map[string]any{"type": "string", "enum": []string{"mapped", "names"}, "default": "mapped",
							"description": "mapped: as the provider's group ids, groups where catalog Group entities map them (kigumi/idp-group.<plugin>); names: the ones that are kigumi group names, as groups"},
					}},
				"redirectURL":           str("Callback URL registered at the provider; default <KIGUMI_BASE_URL><mount>/callback"),
				"postLogoutRedirectURL": str("Where the provider sends the browser after logout; default <KIGUMI_BASE_URL>/"),
				"sessionTTL":            map[string]any{"type": "string", "default": "12h", "description": "Longest a session lasts, as a Go duration, e.g. 12h; core's auth.sessions policy may end it sooner"},
				"lookup":                map[string]any{"type": "boolean", "default": false, "description": "Keep each user's refresh token (adds scope offline_access) to tell kigumi who a user is now, so their API tokens stop once the provider no longer vouches for them, and open sessions follow the provider (identityRefresh)"},
				"identityRefresh":       map[string]any{"type": "string", "default": "1h", "description": "With lookup, how old what kigumi knows of a signed-in user may be before it is taken anew from the provider, as a Go duration of at least 1m, or 0 for never: an open session loses groups the provider took away, takes new ones, and ends once the provider no longer vouches for the user"},
				"keyFile":               str("With lookup, path of a file with the key refresh tokens are encrypted with, at least 32 bytes. Default: grants.key in the data directory, made on first use. Replicas need the same one"),
				"previousKeyFiles":      map[string]any{"type": "array", "maxItems": 10, "items": map[string]any{"type": "string"}, "default": []string{}, "description": "Files of keys used before keyFile, so refresh tokens encrypted with them can still be read; each moves to keyFile when it is next used"},
			},
		},
	}
}

// ---- auth.v1 ----

type identity struct {
	Sub       string   `json:"sub"`
	Name      string   `json:"name,omitempty"`
	Email     string   `json:"email,omitempty"`
	Timezone  string   `json:"timezone,omitempty"`
	Groups    []string `json:"groups,omitempty"`
	IdPGroups []string `json:"idpGroups,omitempty"`
	// IdPSubject is the provider's sub, for core's sign-in observers.
	IdPSubject string `json:"idpSubject,omitempty"`
}

// idpSubject is sub as handed over: none when core would refuse it.
func idpSubject(sub string) string {
	if len(sub) > 256 || strings.ContainsFunc(sub, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
		return ""
	}
	return sub
}

// notConfigured answers 503 until the plugin has its configuration.
func notConfigured(w http.ResponseWriter) {
	writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": map[string]string{"code": "not_configured", "message": "the plugin has not received its configuration yet"}})
}

func badRequest(w http.ResponseWriter, msg string) {
	writeJSON(w, http.StatusBadRequest, map[string]any{"error": map[string]string{"code": "bad_request", "message": msg}})
}

// handleAuthenticate recognises no request: core keeps the sessions this
// plugin signs users in to, and bearer tokens from the provider are not
// accepted (API clients use another provider).
func (s *server) handleAuthenticate(w http.ResponseWriter, r *http.Request) {
	if cfg, _ := s.current(); cfg == nil {
		notConfigured(w)
		return
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, maxBodyBytes))
	var req map[string]any
	if err != nil || !isJSONObject(raw) || json.Unmarshal(raw, &req) != nil {
		badRequest(w, "body must be a JSON object")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"identity": nil})
}

// sessionCall is the body of core's session check and logout calls.
type sessionCall struct {
	Sub        string `json:"sub"`
	ExternalID string `json:"externalId"`
}

func readSessionCall(w http.ResponseWriter, r *http.Request) (sessionCall, bool) {
	var in sessionCall
	raw, err := io.ReadAll(io.LimitReader(r.Body, maxBodyBytes))
	if err != nil || !isJSONObject(raw) || json.Unmarshal(raw, &in) != nil || in.Sub == "" {
		badRequest(w, `body must be a JSON object with "sub" and "externalId"`)
		return in, false
	}
	return in, true
}

// handleSession answers core's session check: a session stands while its
// sign-in does here, which back-channel logout and expiry end.
func (s *server) handleSession(w http.ResponseWriter, r *http.Request) {
	if cfg, _ := s.current(); cfg == nil {
		notConfigured(w)
		return
	}
	in, ok := readSessionCall(w, r)
	if !ok {
		return
	}
	var id *identity
	si, ok, err := s.signins.get(r.Context(), in.ExternalID)
	if err != nil {
		writeStoreError(w, r, err)
		return
	}
	if ok && in.Sub == "user:default/"+si.User {
		si, ok = s.followProvider(r.Context(), in.ExternalID, si)
		if ok {
			id = &identity{Sub: si.User, Name: si.Name, Email: si.Email, Timezone: si.Timezone, Groups: si.Groups, IdPGroups: si.IdPGroups, IdPSubject: idpSubject(si.Subject)}
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"identity": id})
}

// handleLogoutCall hears from core that a user signed out: it drops the
// sign-in and, when the provider announces an end_session_endpoint, answers
// it (RP-initiated logout) for core to send the browser to, so the session
// at the provider ends too.
func (s *server) handleLogoutCall(w http.ResponseWriter, r *http.Request) {
	cfg, idp := s.current()
	if cfg == nil {
		notConfigured(w)
		return
	}
	in, ok := readSessionCall(w, r)
	if !ok {
		return
	}
	si, had, err := s.signins.remove(r.Context(), in.ExternalID)
	if err != nil {
		writeStoreError(w, r, err)
		return
	}
	if !had || in.Sub != "user:default/"+si.User {
		writeJSON(w, http.StatusOK, map[string]any{"redirect": nil})
		return
	}
	slog.InfoContext(r.Context(), "signed out", "user", si.User)
	m := idp.cachedMetadata()
	if m == nil {
		m, _ = idp.metadata(r.Context())
	}
	if m == nil || m.EndSessionEndpoint == "" {
		writeJSON(w, http.StatusOK, map[string]any{"redirect": nil})
		return
	}
	u, err := url.Parse(m.EndSessionEndpoint)
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"redirect": nil})
		return
	}
	q := u.Query()
	q.Set("id_token_hint", si.IDToken)
	q.Set("client_id", cfg.ClientID)
	post := cfg.PostLogoutRedirectURL
	if post == "" && s.baseURL != "" {
		post = s.baseURL + "/"
	}
	if post != "" {
		q.Set("post_logout_redirect_uri", post)
	}
	u.RawQuery = q.Encode()
	writeJSON(w, http.StatusOK, map[string]any{"redirect": u.String()})
}

// apiRoutes names the API's requests for core's metrics, by the API
// document's paths.
var apiRoutes = openapiroute.MustPaths(openapiDoc)
