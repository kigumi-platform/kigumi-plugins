package toolprojects

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/logs"
)

const (
	callTimeout = 30 * time.Second
	maxAnswer   = 64 << 20
	maxError    = 64 << 10
)

// Error is a tool refusing or failing a call; Status is 0 when it could not
// be reached. Its text is for admins, without the address.
type Error struct {
	Status int
	Err    error // what the tool says of it, or nil
}

func (e *Error) Error() string {
	switch e.Status {
	case 0:
		return "it can't be reached: " + e.Err.Error()
	case http.StatusUnauthorized:
		return "it refused the token: the token is wrong, expired or revoked"
	case http.StatusForbidden:
		return "the token has no permission to read the project"
	}
	if e.Err != nil {
		return fmt.Sprintf("it answered %d: %s", e.Status, e.Err)
	}
	return fmt.Sprintf("it answered %d", e.Status)
}

func (e *Error) Unwrap() error { return e.Err }

// Status is what the tool answered when err is its, -1 for another error.
func Status(err error) int {
	if e := (*Error)(nil); errors.As(err, &e) {
		return e.Status
	}
	return -1
}

// Client calls one server's API, only to read.
type Client struct {
	Base string // without a trailing slash

	token string // the file with the token, read on every call
	http  *http.Client
}

// Client makes a client for c, which Check passed. It trusts the
// authorities in caFile besides the system's.
func (c *ServerConfig) Client(secretsDir string) (*Client, error) {
	return NewClient(c.URL, filepath.Join(secretsDir, c.Read.TokenFile()), c.CAFile)
}

// NewClient makes a client for the server at base, with the token in a file.
func NewClient(base, tokenFile, caFile string) (*Client, error) {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	if caFile != "" {
		pem, err := os.ReadFile(caFile)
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
		tr.TLSClientConfig = &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}
	}
	return &Client{Base: strings.TrimRight(base, "/"), token: tokenFile,
		http: &http.Client{Timeout: callTimeout, Transport: logs.Transport(tr),
			// The token goes to the address configured, never where it points.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}, nil
}

// Get reads path. auth puts the token in the request's header. When the
// server answered anything but 200, the error is an *Error without Err, and
// the answer's first part comes with it.
func (c *Client) Get(ctx context.Context, path string, q url.Values, auth func(h http.Header, token string)) ([]byte, http.Header, error) {
	raw, err := os.ReadFile(c.token)
	if err != nil {
		return nil, nil, fmt.Errorf("the token file %s can't be read", filepath.Base(c.token))
	}
	token := strings.TrimSpace(string(raw))
	if token == "" {
		return nil, nil, fmt.Errorf("the token file %s is empty", filepath.Base(c.token))
	}
	u := c.Base + path
	if len(q) > 0 {
		u += "?" + q.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, nil, err
	}
	auth(req.Header, token)
	req.Header.Set("Accept", "application/json")
	res, err := c.http.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err // without the address
		}
		return nil, nil, &Error{Err: err}
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(res.Body, maxError))
		return b, res.Header, &Error{Status: res.StatusCode}
	}
	b, err := io.ReadAll(io.LimitReader(res.Body, maxAnswer+1))
	switch {
	case err != nil:
		return nil, res.Header, &Error{Err: err}
	case len(b) > maxAnswer:
		return nil, res.Header, fmt.Errorf("its answer is over %d MiB", maxAnswer>>20)
	}
	return b, res.Header, nil
}

// Clip cuts s to at most n bytes, between characters.
func Clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return strings.ToValidUTF8(s[:n], "") + "…"
}
