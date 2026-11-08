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
	"time"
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
}

func newProvider(issuer string, now func() time.Time) *provider {
	return &provider{
		issuer:     issuer,
		client:     &http.Client{Timeout: 10 * time.Second},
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
		if p.meta != nil {
			slog.WarnContext(ctx, "oidc discovery refresh failed; keeping the previous document", "err", err)
			p.metaAt = p.now()
			return p.meta, nil
		}
		return nil, err
	}
	p.meta, p.metaAt = m, p.now()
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

// tokenResponse is the token endpoint's answer; only id_token is used.
type tokenResponse struct {
	IDToken string `json:"id_token"`
	Error   string `json:"error"`
}

// exchange redeems an authorization code at the token endpoint and returns
// the ID token. Client authentication is client_secret_basic, or
// client_secret_post when the provider supports only that; a public client
// (no secret) sends its client_id alone.
func (p *provider) exchange(ctx context.Context, m *metadata, cfg *config, code, redirectURI, verifier string) (string, error) {
	form := url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {code},
		"redirect_uri":  {redirectURI},
		"code_verifier": {verifier},
	}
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
		return "", errors.New("the provider supports neither client_secret_basic nor client_secret_post")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, m.TokenEndpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	if basic {
		// RFC 6749 section 2.3.1: both parts are form-encoded first.
		req.SetBasicAuth(url.QueryEscape(cfg.ClientID), url.QueryEscape(cfg.clientSecret))
	}
	resp, err := p.client.Do(req)
	if err != nil {
		return "", fmt.Errorf("token endpoint: %w", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBody))
	if err != nil {
		return "", fmt.Errorf("token endpoint: %w", err)
	}
	var tr tokenResponse
	jsonErr := json.Unmarshal(body, &tr)
	if resp.StatusCode != http.StatusOK {
		// Only the error code is reported; the body may echo request data.
		return "", fmt.Errorf("token endpoint: HTTP %d %s", resp.StatusCode, safeCode(tr.Error))
	}
	if jsonErr != nil || tr.IDToken == "" {
		return "", errors.New("token endpoint: no id_token in the response")
	}
	return tr.IDToken, nil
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

// verifyIDToken checks an ID token as OpenID Connect Core 1.0 section 3.1.3.7
// asks: signature by one of the provider's keys, iss, aud (and azp), exp, iat,
// nbf with clockSkew of leeway, and the nonce sent with the request.
func (p *provider) verifyIDToken(ctx context.Context, m *metadata, clientID, raw, nonce string) (*idClaims, error) {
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
	verified := false
	for _, k := range keys {
		if j.verify(k) == nil {
			verified = true
			break
		}
	}
	if !verified {
		return nil, errors.New("bad token signature")
	}

	var std struct {
		Iss   string   `json:"iss"`
		Aud   audience `json:"aud"`
		Azp   string   `json:"azp"`
		Exp   *float64 `json:"exp"`
		Iat   *float64 `json:"iat"`
		Nbf   *float64 `json:"nbf"`
		Nonce string   `json:"nonce"`
	}
	if err := json.Unmarshal(j.payload, &std); err != nil {
		return nil, fmt.Errorf("token claims: %w", err)
	}
	var all map[string]any
	if err := json.Unmarshal(j.payload, &all); err != nil {
		return nil, fmt.Errorf("token claims: %w", err)
	}
	if std.Iss != m.Issuer {
		return nil, fmt.Errorf("token issuer %q is not %q", std.Iss, m.Issuer)
	}
	if !slices.Contains(std.Aud, clientID) {
		return nil, errors.New("token audience does not include this client")
	}
	if (len(std.Aud) > 1 || std.Azp != "") && std.Azp != clientID {
		return nil, errors.New("token azp is not this client")
	}
	now := p.now()
	if std.Exp == nil || !now.Before(unixTime(*std.Exp).Add(clockSkew)) {
		return nil, errors.New("token expired")
	}
	if std.Iat == nil || unixTime(*std.Iat).After(now.Add(clockSkew)) {
		return nil, errors.New("token issued in the future")
	}
	if std.Nbf != nil && unixTime(*std.Nbf).After(now.Add(clockSkew)) {
		return nil, errors.New("token not valid yet")
	}
	if nonce == "" || subtle.ConstantTimeCompare([]byte(std.Nonce), []byte(nonce)) != 1 {
		return nil, errors.New("token nonce does not match")
	}
	return &idClaims{all: all}, nil
}

func unixTime(f float64) time.Time { return time.Unix(int64(f), 0) }

// str returns a string claim, or "".
func (c *idClaims) str(name string) string {
	s, _ := c.all[name].(string)
	return s
}
