package main

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/logs"
)

// How an outgoing webhook's endpoint knows the request is kigumi's, besides the
// Standard Webhooks signature: spec.auth, one type and its block, as
// Kubernetes writes unions, and spec.tls for a private CA or a client
// certificate (mTLS). Every secret is the owner's (teamsecret). The
// endpoint's owner owns its credential: a subscription or a group the
// Outgoing webhook is shared with never names one.

// Auth types.
const (
	authBearer = "bearer"
	authBasic  = "basic"
	authOAuth2 = "oauth2"
)

type authSpec struct {
	Type   string      `json:"type"`
	Bearer *bearerAuth `json:"bearer,omitempty"`
	Basic  *basicAuth  `json:"basic,omitempty"`
	OAuth2 *oauth2Auth `json:"oauth2,omitempty"`
}

// bearerAuth sends Authorization: <Scheme> <the secret>.
type bearerAuth struct {
	Secret string `json:"secret"`
	Scheme string `json:"scheme,omitempty"`
}

// basicAuth sends HTTP Basic: the secret holds user:password.
type basicAuth struct {
	Secret string `json:"secret"`
}

// oauth2Auth gets a token with the client credentials grant (RFC 6749
// 4.4), keeps it until shortly before it expires, and sends it as Bearer.
type oauth2Auth struct {
	TokenURL     string   `json:"tokenUrl"`
	ClientID     string   `json:"clientId"`
	ClientSecret string   `json:"clientSecret"` // a secret's name
	Scopes       []string `json:"scopes,omitempty"`
	Audience     string   `json:"audience,omitempty"`
}

// tlsSpec is an outgoing webhook's TLS: certificate authorities to trust besides
// the system's, and a client certificate to present.
type tlsSpec struct {
	CASecret         string `json:"caSecret,omitempty"`
	ClientCertSecret string `json:"clientCertSecret,omitempty"`
	ClientKeySecret  string `json:"clientKeySecret,omitempty"`
}

var (
	schemeRE = regexp.MustCompile("^[A-Za-z][A-Za-z0-9!#$%&'*+.^_`|~-]{0,31}$")
	scopeRE  = regexp.MustCompile(`^[\x21\x23-\x5B\x5D-\x7E]{1,128}$`) // RFC 6749 scope-token
	clientRE = regexp.MustCompile(`^[\x20-\x7E]{1,256}$`)
)

// check answers what is wrong with a, as readWebhook refuses it.
func (a *authSpec) check() error {
	blocks := map[string]bool{authBearer: a.Bearer != nil, authBasic: a.Basic != nil, authOAuth2: a.OAuth2 != nil}
	if _, ok := blocks[a.Type]; !ok {
		return fmt.Errorf("spec.auth.type %q: bearer, basic or oauth2", a.Type)
	}
	for t, set := range blocks {
		if set != (t == a.Type) {
			return fmt.Errorf("spec.auth: type %s takes the %s block, and no other", a.Type, a.Type)
		}
	}
	switch a.Type {
	case authBearer:
		if !secretNameRE.MatchString(a.Bearer.Secret) {
			return fmt.Errorf("spec.auth.bearer.secret %q: letters, digits, '.', '_' and '-'", a.Bearer.Secret)
		}
		if a.Bearer.Scheme != "" && !schemeRE.MatchString(a.Bearer.Scheme) {
			return fmt.Errorf("spec.auth.bearer.scheme %q is not an auth scheme, such as Bearer or Token", a.Bearer.Scheme)
		}
	case authBasic:
		if !secretNameRE.MatchString(a.Basic.Secret) {
			return fmt.Errorf("spec.auth.basic.secret %q: letters, digits, '.', '_' and '-'", a.Basic.Secret)
		}
	case authOAuth2:
		o := a.OAuth2
		u, err := url.Parse(o.TokenURL)
		switch {
		case err != nil || u.Host == "" || (u.Scheme != "https" && !(u.Scheme == "http" && loopbackHost(u.Hostname()))):
			return fmt.Errorf("spec.auth.oauth2.tokenUrl %q: https, or http only to kigumi's host", o.TokenURL)
		case u.User != nil || u.RawQuery != "" || u.Fragment != "":
			return errors.New("spec.auth.oauth2.tokenUrl: no credentials, query or fragment")
		case !clientRE.MatchString(o.ClientID):
			return errors.New("spec.auth.oauth2.clientId: 1 to 256 printable characters")
		case !secretNameRE.MatchString(o.ClientSecret):
			return fmt.Errorf("spec.auth.oauth2.clientSecret %q: letters, digits, '.', '_' and '-'", o.ClientSecret)
		case len(o.Scopes) > 20:
			return errors.New("spec.auth.oauth2.scopes: at most 20")
		case len(o.Audience) > 256 || strings.ContainsAny(o.Audience, "\r\n"):
			return errors.New("spec.auth.oauth2.audience: one line, at most 256 characters")
		}
		for i, sc := range o.Scopes {
			if !scopeRE.MatchString(sc) {
				return fmt.Errorf("spec.auth.oauth2.scopes[%d] %q is not a scope", i, sc)
			}
		}
	}
	return nil
}

func (t *tlsSpec) check() error {
	for f, name := range map[string]string{"caSecret": t.CASecret, "clientCertSecret": t.ClientCertSecret, "clientKeySecret": t.ClientKeySecret} {
		if name != "" && !secretNameRE.MatchString(name) {
			return fmt.Errorf("spec.tls.%s %q: letters, digits, '.', '_' and '-'", f, name)
		}
	}
	if (t.ClientCertSecret == "") != (t.ClientKeySecret == "") {
		return errors.New("spec.tls: clientCertSecret and clientKeySecret go together")
	}
	return nil
}

// namedSecrets are the secrets h's auth and TLS name, by field.
func (h *webhook) namedSecrets() [][2]string {
	var out [][2]string
	if a := h.Auth; a != nil {
		switch {
		case a.Bearer != nil:
			out = append(out, [2]string{"spec.auth.bearer.secret", a.Bearer.Secret})
		case a.Basic != nil:
			out = append(out, [2]string{"spec.auth.basic.secret", a.Basic.Secret})
		case a.OAuth2 != nil:
			out = append(out, [2]string{"spec.auth.oauth2.clientSecret", a.OAuth2.ClientSecret})
		}
	}
	if t := h.TLS; t != nil {
		for _, f := range [][2]string{{"spec.tls.caSecret", t.CASecret}, {"spec.tls.clientCertSecret", t.ClientCertSecret}, {"spec.tls.clientKeySecret", t.ClientKeySecret}} {
			if f[1] != "" {
				out = append(out, f)
			}
		}
	}
	return out
}

// authorize sets req's Authorization as h's auth says; a result when it
// can't, which says why without the secret.
func (s *server) authorize(ctx context.Context, c *config, h *webhook, req *http.Request) *result {
	a := h.Auth
	if a == nil {
		return nil
	}
	missing := func(field, name string, err error) *result {
		r := later(0, retryLater, field+": "+err.Error()).because("SecretMissing", "Secret "+name+" ("+field+") cannot be read; it is tried again")
		return &r
	}
	switch a.Type {
	case authBearer:
		tok, err := c.secret(h, a.Bearer.Secret)
		if err != nil {
			return missing("auth.bearer.secret", a.Bearer.Secret, err)
		}
		req.Header.Set("Authorization", cmpOr(a.Bearer.Scheme, "Bearer")+" "+strings.TrimSpace(tok))
	case authBasic:
		v, err := c.secret(h, a.Basic.Secret)
		if err != nil {
			return missing("auth.basic.secret", a.Basic.Secret, err)
		}
		user, pass, ok := strings.Cut(strings.TrimSpace(v), ":")
		if !ok || user == "" {
			r := result{message: "auth.basic.secret: not user:password"}.because("Rejected", "Secret "+a.Basic.Secret+" (auth.basic.secret) isn't user:password; not sent")
			return &r
		}
		req.SetBasicAuth(user, pass)
	case authOAuth2:
		tok, err := s.tokens.get(ctx, s, c, h)
		if err != nil {
			var se *secretError
			if errors.As(err, &se) {
				return missing("auth.oauth2.clientSecret", a.OAuth2.ClientSecret, se.err)
			}
			r := later(0, retryLater, "oauth2: "+err.Error()).because("AuthFailed", "Couldn't get a token from the outgoing webhook's tokenUrl; it is tried again")
			return &r
		}
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	return nil
}

type secretError struct{ err error }

func (e *secretError) Error() string { return e.err.Error() }

// tokenCache keeps each outgoing webhook's OAuth2 token until shortly before it
// expires. A token is kept for one set of credentials: a rotated client
// secret, or a changed tokenUrl, gets a new one.
type tokenCache struct {
	mu sync.Mutex
	m  map[string]cachedToken // by outgoing webhook ref
}

type cachedToken struct {
	key, token string
	until      time.Time
}

const (
	tokenSkew       = 30 * time.Second
	defaultTokenTTL = 5 * time.Minute
	maxTokenAnswer  = 64 << 10
)

func (tc *tokenCache) get(ctx context.Context, s *server, c *config, h *webhook) (string, error) {
	o := h.Auth.OAuth2
	secret, err := c.secret(h, o.ClientSecret)
	if err != nil {
		return "", &secretError{err}
	}
	secret = strings.TrimSpace(secret)
	sum := sha256.Sum256([]byte(o.TokenURL + "\x00" + o.ClientID + "\x00" + secret + "\x00" + strings.Join(o.Scopes, " ") + "\x00" + o.Audience))
	key := hex.EncodeToString(sum[:])
	now := s.now()
	tc.mu.Lock()
	if t, ok := tc.m[h.Ref]; ok && t.key == key && now.Before(t.until) {
		tc.mu.Unlock()
		return t.token, nil
	}
	tc.mu.Unlock()

	u, _ := url.Parse(o.TokenURL)
	ok, private := c.allowed(u)
	if !ok {
		return "", errors.New(redactURL(o.TokenURL) + " (tokenUrl) is not in allowedUrls")
	}
	form := url.Values{"grant_type": {"client_credentials"}}
	if len(o.Scopes) > 0 {
		form.Set("scope", strings.Join(o.Scopes, " "))
	}
	if o.Audience != "" {
		form.Set("audience", o.Audience)
	}
	ctx, cancel := context.WithTimeout(context.WithValue(ctx, privateKey{}, private), c.Timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, o.TokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	req.SetBasicAuth(url.QueryEscape(o.ClientID), url.QueryEscape(secret)) // client_secret_basic, RFC 6749 2.3.1
	client, err := s.clientFor(c, h)
	if err != nil {
		return "", err
	}
	resp, err := client.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return "", fmt.Errorf("%s is unreachable: %v", redactURL(o.TokenURL), err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, maxTokenAnswer))
	if resp.StatusCode/100 != 2 {
		var e struct {
			Error string `json:"error"`
		}
		_ = json.Unmarshal(b, &e)
		return "", fmt.Errorf("the token endpoint returned HTTP %d %s", resp.StatusCode, clip(e.Error, 64))
	}
	var t struct {
		AccessToken string          `json:"access_token"`
		TokenType   string          `json:"token_type"`
		ExpiresIn   json.RawMessage `json:"expires_in"`
	}
	if err := json.Unmarshal(b, &t); err != nil || t.AccessToken == "" || strings.ContainsAny(t.AccessToken, "\r\n ") {
		return "", errors.New("the token endpoint answered no access_token")
	}
	if t.TokenType != "" && !strings.EqualFold(t.TokenType, "bearer") {
		return "", fmt.Errorf("the token endpoint answered token_type %q, not Bearer", clip(t.TokenType, 32))
	}
	ttl := defaultTokenTTL
	if n, err := strconv.Atoi(strings.Trim(string(t.ExpiresIn), `"`)); err == nil && n > 0 {
		ttl = time.Duration(n) * time.Second
	}
	until := now.Add(max(ttl-tokenSkew, ttl/2))
	tc.mu.Lock()
	if tc.m == nil {
		tc.m = map[string]cachedToken{}
	}
	tc.m[h.Ref] = cachedToken{key, t.AccessToken, until}
	tc.mu.Unlock()
	return t.AccessToken, nil
}

// tlsClients keeps a client for each outgoing webhook with spec.tls, made again
// when its secrets change, so they rotate in place.
type tlsClients struct {
	mu sync.Mutex
	m  map[string]tlsClient
}

type tlsClient struct {
	key    string
	client *http.Client
}

// clientFor is the client to send to h with: the plugin's, or one with
// h's TLS. Both dial through the same guard on private addresses.
func (s *server) clientFor(c *config, h *webhook) (*http.Client, error) {
	t := h.TLS
	if t == nil {
		return s.client, nil
	}
	read := func(field, name string) ([]byte, error) {
		if name == "" {
			return nil, nil
		}
		v, err := c.secret(h, name)
		if err != nil {
			return nil, &secretError{fmt.Errorf("%s: %w", field, err)}
		}
		return []byte(v), nil
	}
	ca, err := read("tls.caSecret", t.CASecret)
	if err != nil {
		return nil, err
	}
	cert, err := read("tls.clientCertSecret", t.ClientCertSecret)
	if err != nil {
		return nil, err
	}
	key, err := read("tls.clientKeySecret", t.ClientKeySecret)
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256([]byte(base64.StdEncoding.EncodeToString(ca) + "|" + base64.StdEncoding.EncodeToString(cert) + "|" + base64.StdEncoding.EncodeToString(key)))
	k := hex.EncodeToString(sum[:])
	s.tlsClients.mu.Lock()
	defer s.tlsClients.mu.Unlock()
	if tc, ok := s.tlsClients.m[h.Ref]; ok && tc.key == k {
		return tc.client, nil
	}
	cfg := &tls.Config{MinVersion: tls.VersionTLS12}
	if ca != nil {
		pool, err := x509.SystemCertPool()
		if err != nil || pool == nil {
			pool = x509.NewCertPool()
		}
		if !pool.AppendCertsFromPEM(ca) {
			return nil, errors.New("tls.caSecret holds no PEM certificate")
		}
		cfg.RootCAs = pool
	}
	if cert != nil {
		pair, err := tls.X509KeyPair(cert, key)
		if err != nil {
			return nil, errors.New("tls.clientCertSecret and tls.clientKeySecret aren't a PEM certificate and its key")
		}
		cfg.Certificates = []tls.Certificate{pair}
	}
	tr := s.transport.Clone()
	tr.TLSClientConfig = cfg
	client := &http.Client{Transport: logs.Transport(tr), CheckRedirect: s.client.CheckRedirect}
	if s.tlsClients.m == nil {
		s.tlsClients.m = map[string]tlsClient{}
	}
	if old, ok := s.tlsClients.m[h.Ref]; ok {
		old.client.CloseIdleConnections()
	}
	s.tlsClients.m[h.Ref] = tlsClient{k, client}
	return client, nil
}

// loopbackHost reports whether host is this machine's.
func loopbackHost(host string) bool {
	return host == "localhost" || strings.HasPrefix(host, "127.") || host == "::1"
}
