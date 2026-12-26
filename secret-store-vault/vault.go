package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/logs"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/secretstore"
)

const (
	callTime = 8 * time.Second
	// maxAnswer bounds what is read of an answer: a folder's names, mostly.
	maxAnswer = 16 << 20
	// calls is how many run at once on a connection.
	calls = 16
	// tokenSpare is how long before its end a token is no longer used.
	tokenSpare = 10 * time.Second
	// maxTokenAge has a token replaced though Vault gave it longer.
	maxTokenAge = 30 * time.Minute
)

// vaultError is Vault's answer that is no success. Its text is for logs,
// and leaves out what Vault wrote, which can repeat a path or a policy.
type vaultError struct {
	op     string
	status int
	// invalidToken is Vault saying that the token is over, rather than that
	// its policy allows no more.
	invalidToken bool
}

func (e *vaultError) Error() string { return fmt.Sprintf("vault answered %d to %s", e.status, e.op) }

var errClosed = errors.New("the connection's configuration was replaced")

// status is the status of a vaultError, 0 for any other error.
func status(err error) int {
	if e := (*vaultError)(nil); errors.As(err, &e) {
		return e.status
	}
	return 0
}

// vault calls one connection's Vault.
type vault struct {
	name      string
	address   string // without / at its end
	namespace string
	auth      authConfig
	http      *http.Client
	slots     chan struct{}
	metrics   *vaultMetrics
	now       func() time.Time

	mu     sync.Mutex
	tokens map[string]*token // by role
	// retired are tokens that were replaced and that requests in flight may
	// still use.
	retired map[string]bool
	closed  bool
}

// token is a role's sign-in. mu is held while it is replaced, so requests
// of one role sign in once.
type token struct {
	mu     sync.Mutex
	value  string
	since  time.Time
	until  time.Time
	shared bool // read from a file, whose writer renews and revokes it
}

func newVault(c *connectionConfig, m *vaultMetrics) (*vault, error) {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.MaxIdleConnsPerHost = calls
	tr.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12}
	if c.CAFile != "" {
		pem, err := os.ReadFile(c.CAFile)
		if err != nil {
			return nil, fmt.Errorf("caFile: %w", err)
		}
		pool, err := x509.SystemCertPool()
		if err != nil || pool == nil {
			pool = x509.NewCertPool()
		}
		if !pool.AppendCertsFromPEM(pem) {
			return nil, errors.New("caFile has no certificate")
		}
		tr.TLSClientConfig.RootCAs = pool
	}
	return &vault{name: c.Name, address: c.Address, namespace: c.Namespace, auth: c.Auth, metrics: m, now: time.Now,
		slots: make(chan struct{}, calls), tokens: map[string]*token{}, retired: map[string]bool{},
		// Not logs.Transport: its spans have the address, and so the names
		// of secrets. A redirect is refused, as Go would send the token
		// along to wherever it points.
		http: &http.Client{Timeout: callTime, Transport: tr, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}, nil
}

// escape is a path for a URL, each part on its own, so no name can add a
// part, a query or a way up.
func escape(p string) string {
	parts := strings.Split(p, "/")
	for i, s := range parts {
		parts[i] = url.PathEscape(s)
	}
	return strings.Join(parts, "/")
}

// send makes one call. op names it in metrics and logs, never the path.
func (v *vault) send(ctx context.Context, op, method, path, tok string, in, out any) (err error) {
	select {
	case v.slots <- struct{}{}:
		defer func() { <-v.slots }()
	case <-ctx.Done():
		return ctx.Err()
	}
	ctx, end := logs.Internal(ctx, "vault "+op, map[string]string{"kigumi.secret_store.connection": v.name})
	start := time.Now()
	defer func() {
		// Not there or not allowed are answers, not failures of the call.
		var failed error
		if s := status(err); err != nil && (s == 0 || s >= 500 || s == http.StatusTooManyRequests) {
			failed = err
		}
		v.metrics.observe(v.name, op, err, time.Since(start))
		end(failed)
	}()
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	r, err := http.NewRequestWithContext(ctx, method, v.address+"/v1/"+path, body)
	if err != nil {
		return errors.New("the request can't be made") // its text has the path
	}
	r.Header.Set("X-Vault-Request", "true")
	r.Header.Set("User-Agent", "kigumi")
	if v.namespace != "" {
		r.Header.Set("X-Vault-Namespace", v.namespace)
	}
	if tok != "" {
		r.Header.Set("X-Vault-Token", tok)
	}
	if in != nil {
		r.Header.Set("Content-Type", "application/json")
	}
	resp, err := v.http.Do(r)
	if err != nil {
		if e := (*url.Error)(nil); errors.As(err, &e) {
			err = e.Err // without the address, which has the path
		}
		return fmt.Errorf("vault can't be reached: %w", err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxAnswer+1))
	switch {
	case err != nil:
		return errors.New("vault's answer broke off")
	case len(b) > maxAnswer:
		return errors.New("vault's answer is too large")
	case resp.StatusCode == http.StatusTooManyRequests:
		after, _ := strconv.Atoi(resp.Header.Get("Retry-After"))
		return &secretstore.LimitedError{After: time.Duration(min(max(after, 1), 300)) * time.Second}
	case resp.StatusCode == http.StatusNotFound && !nothingThere(b):
		return errors.New("vault has nothing at this address: the mount is gone, or something else answered")
	case resp.StatusCode < 200 || resp.StatusCode > 299:
		return &vaultError{op: op, status: resp.StatusCode, invalidToken: bytes.Contains(b, []byte("invalid token"))}
	}
	if out != nil {
		if err := json.Unmarshal(b, out); err != nil {
			return errors.New("vault's answer isn't what its API describes")
		}
	}
	return nil
}

// nothingThere reports whether a 404 is the engine's: no errors, or the
// metadata of a version that was deleted. Vault gives a reason when it has
// no such mount, and a proxy answers something else.
func nothingThere(body []byte) bool {
	var a struct {
		Errors *[]string      `json:"errors"`
		Data   map[string]any `json:"data"`
	}
	return json.Unmarshal(body, &a) == nil && (a.Errors != nil && len(*a.Errors) == 0 || a.Data != nil)
}

// call makes a call as role, signing in when there is no token. A token
// that Vault ended early is replaced once.
func (v *vault) call(ctx context.Context, role, op, method, path string, in, out any) error {
	tok, since, err := v.token(ctx, role, "")
	if err != nil {
		return err
	}
	err = v.send(ctx, op, method, path, tok, in, out)
	e := (*vaultError)(nil)
	if !errors.As(err, &e) || e.status != http.StatusForbidden {
		return err
	}
	if !e.invalidToken {
		// Some versions say only that permission is denied, also of a token
		// that is over. One given a moment ago is not.
		if v.now().Sub(since) < 30*time.Second || status(v.send(ctx, "lookup-self", http.MethodGet, "auth/token/lookup-self", tok, nil, nil)) != http.StatusForbidden {
			return err
		}
	}
	if tok, _, err = v.token(ctx, role, tok); err != nil {
		return err
	}
	return v.send(ctx, op, method, path, tok, in, out)
}

// token is the role's token and since when it is. over is one that Vault no
// longer takes.
func (v *vault) token(ctx context.Context, role, over string) (string, time.Time, error) {
	v.mu.Lock()
	if v.closed {
		v.mu.Unlock()
		return "", time.Time{}, errClosed
	}
	t := v.tokens[role]
	if t == nil {
		t = &token{}
		v.tokens[role] = t
	}
	v.mu.Unlock()

	t.mu.Lock()
	defer t.mu.Unlock()
	v.mu.Lock()
	closed := v.closed // while this waited: a new token would outlive it
	v.mu.Unlock()
	if closed {
		return "", time.Time{}, errClosed
	}
	now := v.now()
	if v.auth.Method == authToken {
		b, err := readSmall(v.auth.TokenFile)
		if err != nil {
			slog.WarnContext(ctx, "cannot read the Vault token file", "connection", v.name, "err", err)
			return "", now, secretstore.NotReady(secretstore.SignInRefused, "kigumi has no token for the connection %s. Ask an administrator to check auth.tokenFile.", v.name)
		}
		if b != t.value {
			t.value, t.since, t.shared = b, now, true
		}
		return t.value, t.since, nil
	}
	if t.value != "" && t.value != over && now.Before(t.until) {
		return t.value, t.since, nil
	}
	old := t.value
	value, lease, err := v.signIn(ctx, role)
	if err != nil {
		return "", now, err
	}
	// Two thirds of its time, so it never ends under a request, and a role
	// changed in Vault takes within maxTokenAge.
	life := min(lease*2/3, lease-tokenSpare, maxTokenAge)
	t.value, t.since, t.until = value, now, now.Add(max(life, 0))
	if old != "" { // also one that seemed over: Vault may only have refused it
		v.retire(old)
	}
	return value, now, nil
}

func (v *vault) signIn(ctx context.Context, role string) (string, time.Duration, error) {
	jwt, err := readSmall(v.auth.TokenFile)
	if err != nil {
		slog.WarnContext(ctx, "cannot read the token to sign in to Vault with", "connection", v.name, "err", err)
		return "", 0, secretstore.NotReady(secretstore.SignInRefused, "kigumi has no identity to sign in with on the connection %s. Ask an administrator to check auth.tokenFile.", v.name)
	}
	var out struct {
		Auth struct {
			Token string `json:"client_token"`
			Lease int64  `json:"lease_duration"`
		} `json:"auth"`
	}
	err = v.send(ctx, "login", http.MethodPost, "auth/"+escape(v.auth.Path)+"/login", "", map[string]string{"role": role, "jwt": jwt}, &out)
	if s := status(err); s >= 400 && s < 500 && s != http.StatusPreconditionFailed {
		slog.WarnContext(ctx, "Vault refused a sign-in", "connection", v.name, "role", role, "status", s)
		return "", 0, secretstore.NotReady(secretstore.SignInRefused, "%s refused kigumi's sign-in with the role %s. Ask an administrator to check that the role exists and takes kigumi.", v.name, role)
	}
	if err != nil {
		return "", 0, err
	}
	if out.Auth.Token == "" {
		return "", 0, errors.New("vault's sign-in answered no token")
	}
	lease := time.Duration(out.Auth.Lease) * time.Second
	if lease <= 0 { // a token without an end
		lease = 24 * time.Hour
	}
	return out.Auth.Token, lease, nil
}

// retire revokes a token once the requests that use it have ended.
func (v *vault) retire(tok string) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.retired[tok] = true
	time.AfterFunc(callTime, func() {
		v.mu.Lock()
		mine := v.retired[tok] // else close has it
		delete(v.retired, tok)
		v.mu.Unlock()
		if mine {
			v.revoke(context.Background(), tok)
		}
	})
}

func (v *vault) revoke(ctx context.Context, tok string) {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	if err := v.send(ctx, "revoke-self", http.MethodPost, "auth/token/revoke-self", tok, nil, nil); err != nil {
		// It ends by itself, soon.
		slog.Debug("cannot revoke a Vault token", "connection", v.name, "err", err)
	}
}

// close ends the connection's tokens.
func (v *vault) close(ctx context.Context) {
	v.mu.Lock()
	v.closed = true
	tokens := v.tokens
	v.tokens = map[string]*token{}
	retired := v.retired
	v.retired = map[string]bool{}
	v.mu.Unlock()
	var wg sync.WaitGroup
	for tok := range retired {
		wg.Go(func() { v.revoke(ctx, tok) })
	}
	for _, t := range tokens {
		wg.Go(func() {
			t.mu.Lock()
			defer t.mu.Unlock()
			if t.value != "" && !t.shared {
				v.revoke(ctx, t.value)
			}
		})
	}
	wg.Wait()
	v.http.CloseIdleConnections()
}

// health asks whether Vault can be used at all, without signing in.
func (v *vault) health(ctx context.Context) error {
	err := v.send(ctx, "health", http.MethodGet, "sys/health?standbyok=true&perfstandbyok=true", "", nil, nil)
	switch status(err) {
	case http.StatusServiceUnavailable:
		return errors.New("Vault is sealed")
	case http.StatusNotImplemented:
		return errors.New("Vault isn't set up yet")
	}
	return err
}

// capabilities are what role can do on each path, as Vault says itself.
func (v *vault) capabilities(ctx context.Context, role string, paths []string) (map[string][]string, error) {
	var out struct {
		Data map[string]json.RawMessage `json:"data"`
	}
	if err := v.call(ctx, role, "capabilities", http.MethodPost, "sys/capabilities-self", map[string]any{"paths": paths}, &out); err != nil {
		return nil, err
	}
	caps := make(map[string][]string, len(paths))
	for _, p := range paths {
		var c []string
		if json.Unmarshal(out.Data[p], &c) != nil || len(c) == 0 {
			return nil, errors.New("vault didn't answer for every path asked about")
		}
		caps[p] = c
	}
	return caps, nil
}

// readSmall reads a file of one token, without the space around it.
func readSmall(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, 64<<10))
	if err != nil {
		return "", err
	}
	s := strings.TrimSpace(string(b))
	if s == "" || strings.ContainsAny(s, "\r\n") {
		return "", errors.New("the file isn't one token")
	}
	return s, nil
}

func loopback(host string) bool {
	ip := net.ParseIP(host)
	return host == "localhost" || ip != nil && ip.IsLoopback()
}
