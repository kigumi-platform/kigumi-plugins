package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/glob"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/logs"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/oidc"
)

// Workload identity federation (token-exchange.v1): a machine, such as a CI
// job, exchanges a token its platform signed for a short-lived token of a
// service account, with no stored secret. The operator lists the issuers
// accepted here (federation.issuers), each with the audience its tokens
// must name and claims every token of it must have; the team that owns a
// ServiceAccount lists in its spec.federation which tokens of those
// issuers may act as it.

const (
	defaultFederationLifetime = 60  // minutes
	maxFederationLifetime     = 720 // minutes, twelve hours
	defaultFederationInForce  = 100
	maxFederationInForce      = 1000
	defaultFederationHistory  = 7 // days
	maxFederationIssuers      = 16
	// clockSkew is the leeway on a subject token's exp, nbf and iat.
	clockSkew = time.Minute
	// maxSubjectLifetime refuses subject tokens that end further off than
	// this: platforms sign them for minutes, and a long one is a stolen
	// credential's best friend.
	maxSubjectLifetime = 24 * time.Hour
	// discoveryTTL is how long an issuer's discovery document is used.
	discoveryTTL = time.Hour
	// maxReplays bounds the subject tokens remembered against replay.
	maxReplays = 100000
)

var (
	claimNameRE   = regexp.MustCompile(`^[A-Za-z0-9_.:-]{1,64}$`)
	issuerLabelRE = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,31}$`)
)

// federationConfig is federation in the plugin's config.
type federationConfig struct {
	Issuers     []issuerConfig
	MaxLifetime time.Duration // the longest an exchanged token lasts
	MaxInForce  int           // exchanged tokens in force per account
	HistoryDays int           // an ended exchanged token is listed this long
}

// issuerConfig is one issuer accepted here.
type issuerConfig struct {
	Name     string // its label in metrics and logs
	Issuer   string // its tokens' iss, exactly
	Audience string // what their aud must hold
	JWKSURL  string // its keys; from discovery when empty
	// CAFile is a PEM bundle of the CAs its endpoints' certificates may
	// chain to, besides the system's, for an issuer behind a private CA
	// (self-managed GitLab or GitHub Enterprise, a Kubernetes cluster).
	CAFile string
	roots  *x509.CertPool // the system's and CAFile's; nil without CAFile
	// Claims every token of the issuer must have, whatever the rule: a
	// tenant lock, such as the organisation that owns the repository.
	Claims map[string][]string
	// RequireClaims are claims every rule must pin, with a pattern that is
	// not * alone, so no rule trusts every repository of the platform.
	RequireClaims []string
}

// parseFederation reads federation from the plugin's config.
func parseFederation(raw json.RawMessage) (federationConfig, error) {
	c := federationConfig{MaxLifetime: defaultFederationLifetime * time.Minute, MaxInForce: defaultFederationInForce, HistoryDays: defaultFederationHistory}
	if len(raw) == 0 || string(raw) == "null" {
		return c, nil
	}
	var in struct {
		Issuers []struct {
			Name          string          `json:"name"`
			Issuer        string          `json:"issuer"`
			Audience      string          `json:"audience"`
			JWKSURL       string          `json:"jwksUrl"`
			CAFile        string          `json:"caFile"`
			Claims        json.RawMessage `json:"claims"`
			RequireClaims []string        `json:"requireClaims"`
		} `json:"issuers"`
		MaxLifetimeMinutes *int `json:"maxLifetimeMinutes"`
		MaxInForce         *int `json:"maxInForce"`
		HistoryDays        *int `json:"historyDays"`
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		return c, fmt.Errorf("invalid federation: %w", err)
	}
	if in.MaxLifetimeMinutes != nil {
		c.MaxLifetime = time.Duration(*in.MaxLifetimeMinutes) * time.Minute
	}
	if in.MaxInForce != nil {
		c.MaxInForce = *in.MaxInForce
	}
	if in.HistoryDays != nil {
		c.HistoryDays = *in.HistoryDays
	}
	switch {
	case c.MaxLifetime < time.Minute || c.MaxLifetime > maxFederationLifetime*time.Minute:
		return c, fmt.Errorf("invalid federation.maxLifetimeMinutes %d: want 1 to %d", int(c.MaxLifetime/time.Minute), maxFederationLifetime)
	case c.MaxInForce < 1 || c.MaxInForce > maxFederationInForce:
		return c, fmt.Errorf("invalid federation.maxInForce %d: want 1 to %d", c.MaxInForce, maxFederationInForce)
	case c.HistoryDays < 1 || c.HistoryDays > maxLifetimeLimit:
		return c, fmt.Errorf("invalid federation.historyDays %d: want 1 to %d", c.HistoryDays, maxLifetimeLimit)
	case len(in.Issuers) > maxFederationIssuers:
		return c, fmt.Errorf("invalid federation.issuers: at most %d", maxFederationIssuers)
	}
	seen := map[string]bool{}
	for i, is := range in.Issuers {
		at := "federation.issuers[" + strconv.Itoa(i) + "]"
		if err := oidc.CheckEndpoint(is.Issuer); err != nil {
			return c, fmt.Errorf("invalid %s.issuer: %w", at, err)
		}
		if is.JWKSURL != "" {
			if err := oidc.CheckEndpoint(is.JWKSURL); err != nil {
				return c, fmt.Errorf("invalid %s.jwksUrl: %w", at, err)
			}
		}
		if strings.TrimSpace(is.Audience) == "" || len(is.Audience) > 512 {
			return c, fmt.Errorf("invalid %s.audience: required, the aud its tokens must name, such as this site's URL", at)
		}
		name := is.Name
		if name == "" {
			u, _ := url.Parse(is.Issuer)
			name = strings.ToLower(strings.NewReplacer(".", "-", ":", "-").Replace(u.Hostname()))
			if len(name) > 32 {
				name = name[:32]
			}
		}
		if !issuerLabelRE.MatchString(name) {
			return c, fmt.Errorf("invalid %s.name %q: lowercase letters, digits, - and _, up to 32", at, name)
		}
		if seen[is.Issuer] || seen["name:"+name] {
			return c, fmt.Errorf("invalid %s: issuer %s or name %s listed twice", at, is.Issuer, name)
		}
		seen[is.Issuer], seen["name:"+name] = true, true
		claims, err := parseClaims(is.Claims)
		if err != nil {
			return c, fmt.Errorf("invalid %s.claims: %w", at, err)
		}
		for _, n := range is.RequireClaims {
			if !claimNameRE.MatchString(n) {
				return c, fmt.Errorf("invalid %s.requireClaims: %q is not a claim name", at, n)
			}
		}
		var roots *x509.CertPool
		if is.CAFile != "" {
			if roots, err = loadRoots(is.CAFile); err != nil {
				return c, fmt.Errorf("invalid %s.caFile: %w", at, err)
			}
		}
		c.Issuers = append(c.Issuers, issuerConfig{Name: name, Issuer: is.Issuer, Audience: is.Audience, JWKSURL: is.JWKSURL, CAFile: is.CAFile, roots: roots, Claims: claims, RequireClaims: tidy(is.RequireClaims)})
	}
	return c, nil
}

// parseClaims reads claims as config and entities write them: each a
// pattern or a list of them.
func parseClaims(raw json.RawMessage) (map[string][]string, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	var in map[string]json.RawMessage
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, errors.New("want an object of claim names")
	}
	out := map[string][]string{}
	for n, v := range in {
		if !claimNameRE.MatchString(n) {
			return nil, fmt.Errorf("%q is not a claim name", n)
		}
		var one string
		var many []string
		switch {
		case json.Unmarshal(v, &one) == nil:
			many = []string{one}
		case json.Unmarshal(v, &many) == nil:
		default:
			return nil, fmt.Errorf("%s: want a pattern or a list of them", n)
		}
		if len(many) == 0 || len(many) > 32 || slices.Contains(many, "") {
			return nil, fmt.Errorf("%s: want 1 to 32 patterns, none empty", n)
		}
		out[n] = many
	}
	return out, nil
}

// issuerFor is the accepted issuer whose tokens say iss.
func (c federationConfig) issuerFor(iss string) (issuerConfig, bool) {
	for _, is := range c.Issuers {
		if is.Issuer == iss {
			return is, true
		}
	}
	return issuerConfig{}, false
}

// trustRule is one of a ServiceAccount's spec.federation rules.
type trustRule struct {
	Name               string          `json:"name"`
	Issuer             string          `json:"issuer"`
	RawClaims          json.RawMessage `json:"claims"`
	MaxLifetimeMinutes int             `json:"maxLifetimeMinutes"`
	Scopes             []string        `json:"scopes"`
	Permissions        []string        `json:"permissions"`

	claims map[string][]string
}

// label names the rule in logs and on token lists: its name, or its place.
func (r trustRule) label(i int) string {
	if r.Name != "" {
		return r.Name
	}
	return "rule " + strconv.Itoa(i+1)
}

// unpinned is the first of is's required claims r does not pin with a
// pattern other than * alone; "" when it pins them all.
func (r trustRule) unpinned(is issuerConfig) string {
	for _, n := range is.RequireClaims {
		ps := r.claims[n]
		if len(ps) == 0 || slices.ContainsFunc(ps, func(p string) bool { return strings.Trim(p, "*") == "" }) {
			return n
		}
	}
	return ""
}

// claimsMatch reports whether claims has every claim of want, each
// matching one of its patterns. A claim is matched as a string: a number
// or boolean as JSON writes it; another type never matches.
func claimsMatch(want map[string][]string, claims map[string]any) bool {
	for n, ps := range want {
		v, ok := claimString(claims[n])
		if !ok || !slices.ContainsFunc(ps, func(p string) bool { return glob.Match(p, v) }) {
			return false
		}
	}
	return true
}

func claimString(v any) (string, bool) {
	switch x := v.(type) {
	case string:
		return x, true
	case bool:
		return strconv.FormatBool(x), true
	case json.Number:
		return x.String(), true
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64), true
	}
	return "", false
}

// subject is a verified subject token: who signed it, its claims, and the
// key it is remembered under against replay.
type subject struct {
	issuer issuerConfig
	claims map[string]any
	exp    time.Time
	replay string
}

// refusal is why an exchange was refused: the result counted and logged.
// The caller is told only invalid_grant, or unavailable for a fault here.
type refusal struct {
	result string
	detail string
	fault  bool // the provider's or the issuer's, not the caller's: 503
}

func (r *refusal) Error() string { return r.result + ": " + r.detail }

func refuse(result, format string, a ...any) *refusal {
	return &refusal{result: result, detail: fmt.Sprintf(format, a...)}
}

// The results of an exchange, as counted.
const (
	exchangeOK           = "ok"
	exchangeBadToken     = "invalid_token"    // malformed, bad signature, wrong audience or times
	exchangeUntrusted    = "untrusted_issuer" // not an issuer listed here
	exchangeIssuerClaims = "issuer_claims"    // fails the issuer's pinned claims
	exchangeReplay       = "replay"           // exchanged before
	exchangeNoRule       = "no_rule"          // no rule of the account accepts it
	exchangeNoAccount    = "no_account"       // no such service account
	exchangeTooMany      = "too_many"         // the account has maxInForce exchanged tokens
	exchangeUnavailable  = "unavailable"      // the issuer's keys or the catalog cannot be read
	exchangeBadRequest   = "bad_request"
)

var exchangeResults = []string{exchangeOK, exchangeBadToken, exchangeUntrusted, exchangeIssuerClaims, exchangeReplay, exchangeNoRule, exchangeNoAccount, exchangeTooMany, exchangeUnavailable, exchangeBadRequest}

// issuers keeps each accepted issuer's discovery and keys, across config
// pushes while the issuer stays listed.
type issuers struct {
	client *http.Client
	now    func() time.Time

	mu sync.Mutex
	by map[string]*issuerKeys
}

type issuerKeys struct {
	keys   *oidc.KeySet
	client *http.Client   // the issuers' client, or one trusting the issuer's CAs too
	roots  *x509.CertPool // what client trusts besides the system's CAs

	mu     sync.Mutex
	jwks   string // from discovery
	jwksAt time.Time
}

func (is *issuers) get(c issuerConfig) *issuerKeys {
	is.mu.Lock()
	defer is.mu.Unlock()
	if is.by == nil {
		is.by = map[string]*issuerKeys{}
	}
	k := is.by[c.Issuer]
	// CAs read again (a config push, a rotated bundle) start afresh: the
	// keys were fetched trusting others.
	if k == nil || k.roots != c.roots {
		client := is.client
		if c.roots != nil {
			t := http.DefaultTransport.(*http.Transport).Clone()
			t.TLSClientConfig = &tls.Config{RootCAs: c.roots, MinVersion: tls.VersionTLS12}
			client = &http.Client{Timeout: is.client.Timeout, Transport: logs.Transport(t)}
		}
		k = &issuerKeys{keys: &oidc.KeySet{Client: client, Now: is.now}, client: client, roots: c.roots}
		is.by[c.Issuer] = k
	}
	return k
}

// loadRoots is the system's CAs and those of the PEM file at path.
func loadRoots(path string) (*x509.CertPool, error) {
	pem, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	roots, err := x509.SystemCertPool()
	if err != nil || roots == nil {
		roots = x509.NewCertPool()
	}
	if !roots.AppendCertsFromPEM(pem) {
		return nil, fmt.Errorf("%s holds no PEM certificate", path)
	}
	return roots, nil
}

// jwksURL is the issuer's keys' URL: configured, or from its discovery
// document, which must name the issuer itself.
func (is *issuers) jwksURL(ctx context.Context, c issuerConfig, k *issuerKeys) (string, error) {
	if c.JWKSURL != "" {
		return c.JWKSURL, nil
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.jwks != "" && is.now().Sub(k.jwksAt) < discoveryTTL {
		return k.jwks, nil
	}
	u, err := discover(ctx, k.client, c.Issuer)
	if err != nil {
		if k.jwks != "" {
			return k.jwks, nil // keep the last one while the issuer is down
		}
		return "", err
	}
	k.jwks, k.jwksAt = u, is.now()
	return u, nil
}

// discover reads iss's OpenID discovery document for its jwks_uri.
func discover(ctx context.Context, c *http.Client, iss string) (string, error) {
	u := strings.TrimSuffix(iss, "/") + "/.well-known/openid-configuration"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Accept", "application/json")
	resp, err := c.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("GET %s: HTTP %d", u, resp.StatusCode)
	}
	var m struct {
		Issuer  string `json:"issuer"`
		JWKSURI string `json:"jwks_uri"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&m); err != nil {
		return "", fmt.Errorf("GET %s: %w", u, err)
	}
	if m.Issuer != iss {
		return "", fmt.Errorf("discovery of %s names issuer %q", iss, m.Issuer)
	}
	if err := oidc.CheckEndpoint(m.JWKSURI); err != nil {
		return "", fmt.Errorf("discovery of %s: jwks_uri: %w", iss, err)
	}
	return m.JWKSURI, nil
}

// verifySubject checks raw: an accepted issuer signed it with a key it
// publishes, for this site's audience, in force now, with the claims the
// issuer pins.
func (s *server) verifySubject(ctx context.Context, cfg federationConfig, raw string) (subject, *refusal) {
	j, err := oidc.ParseJWS(raw)
	if err != nil {
		return subject{}, refuse(exchangeBadToken, "%v", err)
	}
	var claims map[string]any
	dec := json.NewDecoder(bytes.NewReader(j.Payload))
	dec.UseNumber()
	if err := dec.Decode(&claims); err != nil {
		return subject{}, refuse(exchangeBadToken, "payload is not a JSON object")
	}
	iss, _ := claims["iss"].(string)
	is, ok := cfg.issuerFor(iss)
	if !ok {
		return subject{}, refuse(exchangeUntrusted, "issuer %q is not accepted here", iss)
	}
	k := s.issuers.get(is)
	jwks, err := s.issuers.jwksURL(ctx, is, k)
	if err != nil {
		return subject{issuer: is}, &refusal{result: exchangeUnavailable, detail: err.Error(), fault: true}
	}
	if err := k.keys.Verify(ctx, jwks, j); err != nil {
		if errors.Is(err, oidc.ErrNoKey) || err.Error() == "bad token signature" {
			return subject{issuer: is}, refuse(exchangeBadToken, "%v", err)
		}
		return subject{issuer: is}, &refusal{result: exchangeUnavailable, detail: err.Error(), fault: true}
	}
	if !audienceHas(claims["aud"], is.Audience) {
		return subject{issuer: is}, refuse(exchangeBadToken, "aud does not name %s", is.Audience)
	}
	now := s.now()
	exp, ok := numericDate(claims["exp"])
	switch {
	case !ok:
		return subject{issuer: is}, refuse(exchangeBadToken, "no exp")
	case !now.Before(exp.Add(clockSkew)):
		return subject{issuer: is}, refuse(exchangeBadToken, "expired at %s", exp.UTC().Format(time.RFC3339))
	case exp.Sub(now) > maxSubjectLifetime:
		return subject{issuer: is}, refuse(exchangeBadToken, "ends more than %s from now", maxSubjectLifetime)
	}
	for _, n := range []string{"nbf", "iat"} {
		if t, ok := numericDate(claims[n]); ok && t.After(now.Add(clockSkew)) {
			return subject{issuer: is}, refuse(exchangeBadToken, "%s is in the future", n)
		}
	}
	if !claimsMatch(is.Claims, claims) {
		return subject{issuer: is}, refuse(exchangeIssuerClaims, "fails the claims every token of %s must have", is.Name)
	}
	replay, _ := claims["jti"].(string)
	if replay == "" || len(replay) > 256 {
		sum := sha256.Sum256([]byte(raw))
		replay = "sha256:" + hex.EncodeToString(sum[:])
	}
	return subject{issuer: is, claims: claims, exp: exp, replay: is.Issuer + " " + replay}, nil
}

// audienceHas reports whether aud, a string or a list of them, holds want.
func audienceHas(aud any, want string) bool {
	switch a := aud.(type) {
	case string:
		return a == want
	case []any:
		return slices.ContainsFunc(a, func(v any) bool { return v == want })
	}
	return false
}

// numericDate reads a JWT NumericDate, seconds since the epoch.
func numericDate(v any) (time.Time, bool) {
	n, ok := v.(json.Number)
	if !ok {
		return time.Time{}, false
	}
	f, err := n.Float64()
	if err != nil || f < 0 || f > 1e11 {
		return time.Time{}, false
	}
	return time.Unix(int64(f), 0), true
}

// replays remembers subject tokens exchanged, until they expire, so each
// is exchanged once. It is in memory: a restart forgets, which leaves a
// token that was exchanged usable again until it expires, minutes for the
// platforms this is for. Full, it refuses rather than forget early.
type replays struct {
	mu   sync.Mutex
	seen map[string]time.Time
}

var errReplaysFull = errors.New("too many exchanged tokens remembered")

// take marks key used until exp, and reports false when it was already.
func (r *replays) take(key string, exp, now time.Time) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.seen == nil {
		r.seen = map[string]time.Time{}
	}
	if until, ok := r.seen[key]; ok && now.Before(until) {
		return false, nil
	}
	if len(r.seen) >= maxReplays {
		for k, until := range r.seen {
			if !now.Before(until) {
				delete(r.seen, k)
			}
		}
		if len(r.seen) >= maxReplays {
			return false, errReplaysFull
		}
	}
	r.seen[key] = exp.Add(clockSkew)
	return true, nil
}

// giveBack forgets key, for an exchange refused after it was taken.
func (r *replays) giveBack(key string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.seen, key)
}
