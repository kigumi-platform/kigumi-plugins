package main

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/logs"
)

const (
	// metadataTTL and jwksTTL bound how long discovery and keys are cached.
	metadataTTL = time.Hour
	jwksTTL     = time.Hour
	// jwksMinRefetch limits refetches for unknown key ids, so tokens with
	// made-up kids cannot make the plugin hammer the provider.
	jwksMinRefetch = 10 * time.Second
	// clockSkew is the leeway on exp, iat and nbf.
	clockSkew       = time.Minute
	maxResponseBody = 1 << 20
)

// metadata is the part of the OpenID Provider Metadata this plugin uses.
type metadata struct {
	Issuer                      string   `json:"issuer"`
	AuthorizationEndpoint       string   `json:"authorization_endpoint"`
	TokenEndpoint               string   `json:"token_endpoint"`
	JWKSURI                     string   `json:"jwks_uri"`
	EndSessionEndpoint          string   `json:"end_session_endpoint"`
	TokenEndpointAuthMethods    []string `json:"token_endpoint_auth_methods_supported"`
	CodeChallengeMethods        []string `json:"code_challenge_methods_supported"`
	IDTokenSigningAlgsSupported []string `json:"id_token_signing_alg_values_supported"`
}

// provider talks to one OpenID provider: discovery, keys and the token
// endpoint. Discovery and keys are fetched when first needed and cached, so
// the plugin starts and authenticates sessions while the provider is down.
type provider struct {
	issuer string
	client *http.Client
	now    func() time.Time
	// minRefetch is jwksMinRefetch, shorter in tests.
	minRefetch time.Duration

	mu        sync.Mutex
	meta      *metadata
	metaAt    time.Time
	keys      []publicKey
	keysAt    time.Time
	keysTried time.Time // last JWKS fetch attempt

	// discovered is how the latest discovery went, read by the health
	// answer without mu, which a fetch holds; nil before the first.
	discovered atomic.Pointer[discovery]
	probedAt   atomic.Int64 // unix seconds of the last probe, see probe
}

// probeEvery is how often probe asks a provider whose discovery failed.
const probeEvery = 30 * time.Second

// probe asks the provider for its discovery document again, in the
// background, when the latest discovery failed and no probe ran in the
// last probeEvery: so ProviderDiscovered turns True once the provider is
// back, without waiting for a sign-in or the cache's hour.
func (p *provider) probe() {
	d := p.discovered.Load()
	now := p.now().Unix()
	last := p.probedAt.Load()
	if d == nil || d.err == "" || now-last < int64(probeEvery/time.Second) || !p.probedAt.CompareAndSwap(last, now) {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		m, err := p.fetchMetadata(ctx)
		if err != nil {
			p.discovered.Store(&discovery{err: err.Error(), kept: p.cachedMetadata() != nil})
			return
		}
		p.mu.Lock()
		p.meta, p.metaAt = m, p.now()
		p.mu.Unlock()
		p.discovered.Store(&discovery{})
	}()
}

// discovery is how a discovery fetch went: err is "" when it worked; kept
// is whether an earlier document is still in use after one that failed.
type discovery struct {
	err  string
	kept bool
}

func newProvider(issuer string, now func() time.Time) *provider {
	return &provider{
		issuer:     issuer,
		client:     &http.Client{Timeout: 10 * time.Second, Transport: logs.Transport(nil)},
		now:        now,
		minRefetch: jwksMinRefetch,
	}
}

// getJSON fetches url and decodes a JSON object into v.
func (p *provider) getJSON(ctx context.Context, u string, v any) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	resp, err := p.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBody))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("GET %s: HTTP %d", u, resp.StatusCode)
	}
	if v != nil {
		if err := json.Unmarshal(body, v); err != nil {
			return nil, fmt.Errorf("GET %s: %w", u, err)
		}
	}
	return body, nil
}

// metadata returns the provider's discovery document, cached for an hour.
// When a refresh fails the previous document is kept.
func (p *provider) metadata(ctx context.Context) (*metadata, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.meta != nil && p.now().Sub(p.metaAt) < metadataTTL {
		return p.meta, nil
	}
	m, err := p.fetchMetadata(ctx)
	if err != nil {
		p.probedAt.Store(p.now().Unix()) // a try: the next probe waits probeEvery
		p.discovered.Store(&discovery{err: err.Error(), kept: p.meta != nil})
		if p.meta != nil {
			slog.WarnContext(ctx, "oidc discovery refresh failed; keeping the previous document", "err", err)
			p.metaAt = p.now()
			return p.meta, nil
		}
		return nil, err
	}
	p.meta, p.metaAt = m, p.now()
	p.discovered.Store(&discovery{})
	return m, nil
}

// cachedMetadata returns the discovery document if one was fetched, without
// any network call.
func (p *provider) cachedMetadata() *metadata {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.meta
}

func (p *provider) fetchMetadata(ctx context.Context) (*metadata, error) {
	var m metadata
	u := strings.TrimSuffix(p.issuer, "/") + "/.well-known/openid-configuration"
	if _, err := p.getJSON(ctx, u, &m); err != nil {
		return nil, fmt.Errorf("oidc discovery: %w", err)
	}
	// OpenID Connect Discovery 1.0 section 4.3: the issuer must be the one
	// asked for. A trailing slash is the usual configuration slip, so it is
	// ignored here; ID tokens are then checked against m.Issuer exactly.
	if strings.TrimSuffix(m.Issuer, "/") != strings.TrimSuffix(p.issuer, "/") {
		return nil, fmt.Errorf("oidc discovery: issuer %q does not match the configured %q", m.Issuer, p.issuer)
	}
	for name, v := range map[string]string{"authorization_endpoint": m.AuthorizationEndpoint, "token_endpoint": m.TokenEndpoint, "jwks_uri": m.JWKSURI} {
		if err := checkEndpoint(v); err != nil {
			return nil, fmt.Errorf("oidc discovery: %s: %w", name, err)
		}
	}
	if m.EndSessionEndpoint != "" && checkEndpoint(m.EndSessionEndpoint) != nil {
		m.EndSessionEndpoint = "" // unusable: log out locally only
	}
	if len(m.CodeChallengeMethods) > 0 && !slices.Contains(m.CodeChallengeMethods, "S256") {
		return nil, errors.New("oidc discovery: the provider does not support PKCE with S256")
	}
	return &m, nil
}

// checkEndpoint accepts https URLs, and http only on a loopback host, so
// codes and tokens never cross a network in the clear.
func checkEndpoint(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.Fragment != "" || u.User != nil {
		return fmt.Errorf("%q is not an absolute URL", raw)
	}
	switch {
	case u.Scheme == "https":
		return nil
	case u.Scheme == "http" && isLoopback(u.Hostname()):
		return nil
	}
	return fmt.Errorf("%q must use https (http is allowed for loopback hosts only)", raw)
}

func isLoopback(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// verifyKeys returns the cached keys that could have signed j, fetching the
// JWKS when the cache is empty or old, or when no cached key has j's kid (the
// provider rotated its keys). Refetches for unknown kids are rate limited.
func (p *provider) verifyKeys(ctx context.Context, m *metadata, j *parsedJWS) ([]publicKey, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	now := p.now()
	match := func() []publicKey {
		var out []publicKey
		for _, k := range p.keys {
			if j.keyMatches(k) {
				out = append(out, k)
			}
		}
		return out
	}
	stale := p.keys == nil || now.Sub(p.keysAt) >= jwksTTL
	if !stale {
		if ks := match(); len(ks) > 0 {
			return ks, nil
		}
		if now.Sub(p.keysTried) < p.minRefetch {
			return nil, errors.New("no key matches the token's kid")
		}
	}
	p.keysTried = now
	var keys []publicKey
	body, err := p.getJSON(ctx, m.JWKSURI, nil)
	if err == nil {
		keys, err = parseJWKS(body)
	}
	if err != nil {
		if p.keys == nil {
			return nil, err
		}
		slog.WarnContext(ctx, "oidc jwks refresh failed; keeping the previous keys", "err", err)
	} else {
		p.keys, p.keysAt = keys, now
	}
	if ks := match(); len(ks) > 0 {
		return ks, nil
	}
	return nil, errors.New("no key matches the token's kid")
}

// tokenResponse is the token endpoint's answer.
type tokenResponse struct {
	IDToken      string `json:"id_token"`
	RefreshToken string `json:"refresh_token"`
	Error        string `json:"error"`
}

// errInvalidGrant is the token endpoint refusing a code or refresh token:
// for a refresh token, the provider no longer vouches for the user (they
// were removed or disabled, or the grant lapsed or was revoked).
var errInvalidGrant = errors.New("token endpoint: invalid_grant")

// exchange redeems an authorization code at the token endpoint and returns
// the ID token and, when the provider gives one, a refresh token.
func (p *provider) exchange(ctx context.Context, m *metadata, cfg *config, code, redirectURI, verifier string) (tokenResponse, error) {
	tr, err := p.tokenRequest(ctx, m, cfg, url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {code},
		"redirect_uri":  {redirectURI},
		"code_verifier": {verifier},
	})
	if err == nil && tr.IDToken == "" {
		err = errors.New("token endpoint: no id_token in the response")
	}
	return tr, err
}

// refresh redeems a refresh token. The ID token in the answer is optional
// (OpenID Connect Core 1.0 section 12.2); the refresh token is the one to
// keep from then on when the provider rotates it.
func (p *provider) refresh(ctx context.Context, m *metadata, cfg *config, refreshToken string) (tokenResponse, error) {
	return p.tokenRequest(ctx, m, cfg, url.Values{
		"grant_type":    {"refresh_token"},
		"refresh_token": {refreshToken},
	})
}

// tokenRequest posts form to the token endpoint with client
// authentication: client_secret_basic, or client_secret_post when the
// provider supports only that; a public client (no secret) sends its
// client_id alone.
func (p *provider) tokenRequest(ctx context.Context, m *metadata, cfg *config, form url.Values) (tokenResponse, error) {
	basic := false
	switch {
	case cfg.clientSecret == "":
		form.Set("client_id", cfg.ClientID)
	case len(m.TokenEndpointAuthMethods) == 0 || slices.Contains(m.TokenEndpointAuthMethods, "client_secret_basic"):
		basic = true
	case slices.Contains(m.TokenEndpointAuthMethods, "client_secret_post"):
		form.Set("client_id", cfg.ClientID)
		form.Set("client_secret", cfg.clientSecret)
	default:
		return tokenResponse{}, errors.New("the provider supports neither client_secret_basic nor client_secret_post")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, m.TokenEndpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return tokenResponse{}, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	if basic {
		// RFC 6749 section 2.3.1: both parts are form-encoded first.
		req.SetBasicAuth(url.QueryEscape(cfg.ClientID), url.QueryEscape(cfg.clientSecret))
	}
	resp, err := p.client.Do(req)
	if err != nil {
		return tokenResponse{}, fmt.Errorf("token endpoint: %w", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBody))
	if err != nil {
		return tokenResponse{}, fmt.Errorf("token endpoint: %w", err)
	}
	var tr tokenResponse
	jsonErr := json.Unmarshal(body, &tr)
	switch {
	case resp.StatusCode == http.StatusBadRequest && tr.Error == "invalid_grant":
		return tokenResponse{}, errInvalidGrant
	case resp.StatusCode != http.StatusOK:
		// Only the error code is reported; the body may echo request data.
		return tokenResponse{}, fmt.Errorf("token endpoint: HTTP %d %s", resp.StatusCode, safeCode(tr.Error))
	case jsonErr != nil:
		return tokenResponse{}, errors.New("token endpoint: the response is not JSON")
	}
	return tr, nil
}

// idClaims are the validated claims of an ID token.
type idClaims struct {
	all map[string]any
}

// audience is the aud claim, a string or an array of strings.
type audience []string

func (a *audience) UnmarshalJSON(b []byte) error {
	var one string
	if json.Unmarshal(b, &one) == nil {
		*a = audience{one}
		return nil
	}
	var many []string
	if err := json.Unmarshal(b, &many); err != nil {
		return errors.New("aud is neither a string nor an array of strings")
	}
	*a = many
	return nil
}

// verifySigned checks that raw is a JWS signed by one of the provider's
// keys, with an algorithm the provider announces, and returns its payload.
func (p *provider) verifySigned(ctx context.Context, m *metadata, raw string) ([]byte, error) {
	j, err := parseJWS(raw)
	if err != nil {
		return nil, err
	}
	if len(m.IDTokenSigningAlgsSupported) > 0 && !slices.Contains(m.IDTokenSigningAlgsSupported, j.header.Alg) {
		return nil, fmt.Errorf("token algorithm %q is not one the provider announced", j.header.Alg)
	}
	keys, err := p.verifyKeys(ctx, m, j)
	if err != nil {
		return nil, err
	}
	for _, k := range keys {
		if j.verify(k) == nil {
			return j.payload, nil
		}
	}
	return nil, errors.New("bad token signature")
}

// stdClaims are the registered claims both ID tokens and logout tokens carry.
type stdClaims struct {
	Iss   string   `json:"iss"`
	Aud   audience `json:"aud"`
	Azp   string   `json:"azp"`
	Exp   *float64 `json:"exp"`
	Iat   *float64 `json:"iat"`
	Nbf   *float64 `json:"nbf"`
	Nonce any      `json:"nonce"`
}

// check checks iss, aud (and azp), iat and nbf with clockSkew of leeway,
// and exp when present or required.
func (c *stdClaims) check(m *metadata, clientID string, now time.Time, expRequired bool) error {
	if c.Iss != m.Issuer {
		return fmt.Errorf("token issuer %q is not %q", c.Iss, m.Issuer)
	}
	if !slices.Contains(c.Aud, clientID) {
		return errors.New("token audience does not include this client")
	}
	if (len(c.Aud) > 1 || c.Azp != "") && c.Azp != clientID {
		return errors.New("token azp is not this client")
	}
	if c.Exp == nil && expRequired || c.Exp != nil && !now.Before(unixTime(*c.Exp).Add(clockSkew)) {
		return errors.New("token expired")
	}
	if c.Iat == nil {
		return errors.New("token has no iat")
	}
	if unixTime(*c.Iat).After(now.Add(clockSkew)) {
		return errors.New("token issued in the future")
	}
	if c.Nbf != nil && unixTime(*c.Nbf).After(now.Add(clockSkew)) {
		return errors.New("token not valid yet")
	}
	return nil
}

// verifyIDToken checks an ID token as OpenID Connect Core 1.0 section 3.1.3.7
// asks: signature by one of the provider's keys, iss, aud (and azp), exp, iat,
// nbf with clockSkew of leeway, and the nonce sent with the request.
func (p *provider) verifyIDToken(ctx context.Context, m *metadata, clientID, raw, nonce string) (*idClaims, error) {
	payload, err := p.verifySigned(ctx, m, raw)
	if err != nil {
		return nil, err
	}
	var std stdClaims
	if err := json.Unmarshal(payload, &std); err != nil {
		return nil, fmt.Errorf("token claims: %w", err)
	}
	var all map[string]any
	if err := json.Unmarshal(payload, &all); err != nil {
		return nil, fmt.Errorf("token claims: %w", err)
	}
	if err := std.check(m, clientID, p.now(), true); err != nil {
		return nil, err
	}
	got, _ := std.Nonce.(string)
	if nonce == "" || subtle.ConstantTimeCompare([]byte(got), []byte(nonce)) != 1 {
		return nil, errors.New("token nonce does not match")
	}
	return &idClaims{all: all}, nil
}

// verifyRefreshedIDToken checks an ID token from a refresh as
// verifyIDToken does, without a nonce (OpenID Connect Core 1.0 section
// 12.2), and that it is about sub, the user the refresh token was for.
func (p *provider) verifyRefreshedIDToken(ctx context.Context, m *metadata, clientID, raw, sub string) (*idClaims, error) {
	payload, err := p.verifySigned(ctx, m, raw)
	if err != nil {
		return nil, err
	}
	var std stdClaims
	if err := json.Unmarshal(payload, &std); err != nil {
		return nil, fmt.Errorf("token claims: %w", err)
	}
	var all map[string]any
	if err := json.Unmarshal(payload, &all); err != nil {
		return nil, fmt.Errorf("token claims: %w", err)
	}
	if err := std.check(m, clientID, p.now(), true); err != nil {
		return nil, err
	}
	if got, _ := all["sub"].(string); got != sub {
		return nil, errors.New("refreshed token is about another subject")
	}
	return &idClaims{all: all}, nil
}

// backchannelEvent is the events member that makes a JWT a logout token.
const backchannelEvent = "http://schemas.openid.net/event/backchannel-logout"

// maxLogoutTokenAge bounds how old a logout token without exp may be, and so
// how long its jti is remembered.
const maxLogoutTokenAge = 10 * time.Minute

// logoutClaims are the claims of a verified logout token that name the
// sign-ins it ends.
type logoutClaims struct {
	Sub, Sid, Jti string
	until         time.Time // when the token stops being accepted
}

// verifyLogoutToken checks a logout token as OpenID Connect Back-Channel
// Logout 1.0 section 2.6 asks: as an ID token for signature, iss, aud and
// iat; an events claim with the back-channel logout event; sub or sid; a
// jti; and no nonce, so an ID token cannot pass for one.
func (p *provider) verifyLogoutToken(ctx context.Context, m *metadata, clientID, raw string) (*logoutClaims, error) {
	payload, err := p.verifySigned(ctx, m, raw)
	if err != nil {
		return nil, err
	}
	var c struct {
		stdClaims
		Sub    string                     `json:"sub"`
		Sid    string                     `json:"sid"`
		Jti    string                     `json:"jti"`
		Events map[string]json.RawMessage `json:"events"`
	}
	if err := json.Unmarshal(payload, &c); err != nil {
		return nil, fmt.Errorf("token claims: %w", err)
	}
	now := p.now()
	if err := c.check(m, clientID, now, false); err != nil {
		return nil, err
	}
	ev, ok := c.Events[backchannelEvent]
	switch {
	case !ok || len(ev) == 0 || ev[0] != '{':
		return nil, errors.New("not a logout token: no back-channel logout event")
	case c.Nonce != nil:
		return nil, errors.New("not a logout token: it has a nonce")
	case c.Sub == "" && c.Sid == "":
		return nil, errors.New("logout token names neither sub nor sid")
	case c.Jti == "":
		return nil, errors.New("logout token has no jti")
	}
	until := unixTime(*c.Iat).Add(maxLogoutTokenAge)
	if c.Exp != nil && unixTime(*c.Exp).Before(until) {
		until = unixTime(*c.Exp)
	}
	if !now.Before(until.Add(clockSkew)) {
		return nil, errors.New("logout token too old")
	}
	return &logoutClaims{Sub: c.Sub, Sid: c.Sid, Jti: c.Jti, until: until.Add(clockSkew)}, nil
}

func unixTime(f float64) time.Time { return time.Unix(int64(f), 0) }

// time returns a NumericDate claim, such as auth_time.
func (c *idClaims) time(name string) (time.Time, bool) {
	f, ok := c.all[name].(float64)
	if !ok {
		return time.Time{}, false
	}
	return unixTime(f), true
}

// str returns a string claim, or "".
func (c *idClaims) str(name string) string {
	s, _ := c.all[name].(string)
	return s
}
