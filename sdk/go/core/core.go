// Package core calls core and, through it, other plugins' capabilities. It
// is the one way a plugin does: it sends the token and the person's
// identity, bounds the answer, tries again what is safe to try again, and
// tells apart what a plugin must not confuse:
//
//   - nothing provides the capability (ErrNotInstalled)
//   - its provider is down, slow or answers what cannot be read
//     (ErrUnavailable)
//   - the provider answered that there is no such thing, or that the person
//     may not (ErrNotFound, ErrForbidden)
//
// What the plugin then does for people is its manifest's whenDown.
//
//	c := &core.Client{URL: os.Getenv("KIGUMI_CORE"), Token: token, HTTP: client}
//	var e entity
//	err := c.JSON(ctx, core.Request{Path: core.Path("catalog.v1", "", "/entities/component/default/web"), Identity: raw}, &e)
//	switch {
//	case errors.Is(err, core.ErrNotFound):
//		...
//	case errors.Is(err, core.ErrUnavailable):
//		...
//	}
//
// A call made while answering a request ends in time for the plugin to
// answer itself (see logs.Middleware and logs.Transport).
package core

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/logs"
)

// The kinds of failure, for errors.Is.
var (
	// ErrNotInstalled is a capability no plugin provides.
	ErrNotInstalled = errors.New("not installed")
	// ErrUnavailable is core or the provider not answering, or answering
	// what cannot be read: nothing is known, so nothing may be taken as
	// missing.
	ErrUnavailable = errors.New("unavailable")
	// ErrNotFound is the provider answering that there is no such thing.
	ErrNotFound = errors.New("not found")
	// ErrForbidden is the caller not being allowed.
	ErrForbidden = errors.New("forbidden")
	// ErrTooLarge is an answer over Request.MaxAnswer; it is ErrUnavailable
	// too.
	ErrTooLarge = errors.New("the answer is too large")
)

// IdentityHeader carries the identity core signed for the person.
const IdentityHeader = "X-Kigumi-Identity"

// DefaultMaxAnswer is the largest answer read when a Request names no limit.
const DefaultMaxAnswer = 10 << 20

// retryAfter is how long to wait before the one more try of a safe call
// whose connection broke, as when its provider was just restarted.
const retryAfter = 100 * time.Millisecond

// Client calls core as the plugin. It is safe for concurrent use.
type Client struct {
	URL   string // KIGUMI_CORE without a trailing slash
	Token string // KIGUMI_TOKEN; "" calls as nobody
	// HTTP makes the calls; nil = one that sends the request's id and trace
	// on (logs.Transport) and waits as long as the context.
	HTTP *http.Client
}

var defaultHTTP = &http.Client{Transport: logs.Transport(nil)}

// Request is one call.
type Request struct {
	Method string // "" = GET
	Path   string // under core's address, with its query; see Path
	// Identity is the X-Kigumi-Identity of the person the call is for; ""
	// calls as the plugin.
	Identity string
	Header   http.Header
	// Body is sent as it is when a []byte or json.RawMessage, else as JSON;
	// nil sends none.
	Body any
	// MaxAnswer is the largest answer read; 0 = DefaultMaxAnswer. A larger
	// one is ErrUnavailable.
	MaxAnswer int64
	// Repeatable says a call that is no GET or HEAD may be made twice, as it
	// changes nothing.
	Repeatable bool
}

// Answer is what core or the provider answered, whatever its status.
type Answer struct {
	Status int
	Header http.Header
	Body   []byte
}

// Error is an answer that is no success.
type Error struct {
	Status  int
	Code    string // the error's code, such as provider_unavailable; may be ""
	Message string // its message; may be ""
}

func (e *Error) Error() string {
	s := "HTTP " + strconv.Itoa(e.Status)
	if e.Code != "" {
		s += " " + e.Code
	}
	if e.Message != "" {
		s += ": " + e.Message
	}
	return s
}

// Is tells which kind of failure it is.
func (e *Error) Is(target error) bool {
	switch target {
	case ErrNotInstalled:
		return e.Status == http.StatusNotFound && e.Code == "capability_not_found"
	case ErrNotFound:
		return e.Status == http.StatusNotFound && e.Code != "capability_not_found"
	case ErrForbidden:
		return e.Status == http.StatusForbidden
	case ErrUnavailable:
		return e.Status >= 500 || e.Status == http.StatusTooManyRequests
	}
	return false
}

// OK reports whether the answer is a success (2xx).
func (a *Answer) OK() bool { return a.Status >= 200 && a.Status <= 299 }

// Err is nil for a success, else an *Error.
func (a *Answer) Err() error {
	if a.OK() {
		return nil
	}
	return parseError(a.Status, a.Body)
}

func parseError(status int, body []byte) *Error {
	var e struct {
		Error struct{ Code, Message string } `json:"error"`
	}
	json.Unmarshal(body, &e)
	return &Error{Status: status, Code: e.Error.Code, Message: e.Error.Message}
}

// Decode reads a success into v; an answer that is no JSON of v's shape is
// ErrUnavailable.
func (a *Answer) Decode(v any) error {
	if err := a.Err(); err != nil {
		return err
	}
	if err := json.Unmarshal(a.Body, v); err != nil {
		return fmt.Errorf("%w: malformed answer: %v", ErrUnavailable, err)
	}
	return nil
}

// Path is the path of rest, such as /entities, of capability; provider names
// one of a capability with many, "" the one there is.
func Path(capability, provider, rest string) string {
	if provider != "" {
		capability += "@" + url.PathEscape(provider)
	}
	return "/_kigumi/cap/" + capability + rest
}

// Do makes a call and reads its answer, whatever its status. An error is
// ErrUnavailable, and also ctx's own when that ended it.
func (c *Client) Do(ctx context.Context, r Request) (*Answer, error) {
	resp, err := c.Open(ctx, r)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	limit := r.MaxAnswer
	if limit <= 0 {
		limit = DefaultMaxAnswer
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	switch {
	case err != nil:
		return nil, unavailable(err)
	case int64(len(body)) > limit:
		return nil, fmt.Errorf("%w: %w: over %d bytes", ErrUnavailable, ErrTooLarge, limit)
	}
	return &Answer{resp.StatusCode, resp.Header, body}, nil
}

// JSON makes a call and reads its answer into v, unless v is nil. An answer
// that is no success is an *Error.
func (c *Client) JSON(ctx context.Context, r Request, v any) error {
	a, err := c.Do(ctx, r)
	if err != nil {
		return err
	}
	if v == nil {
		return a.Err()
	}
	return a.Decode(v)
}

// Open makes a call whose answer the caller reads and closes, such as a log
// passed on as it comes. Do and JSON suit any other.
func (c *Client) Open(ctx context.Context, r Request) (*http.Response, error) {
	if c.URL == "" {
		return nil, fmt.Errorf("%w: KIGUMI_CORE is not set", ErrUnavailable)
	}
	method := r.Method
	if method == "" {
		method = http.MethodGet
	}
	var body []byte
	switch b := r.Body.(type) {
	case nil:
	case []byte:
		body = b
	case json.RawMessage:
		body = b
	default:
		var err error
		if body, err = json.Marshal(b); err != nil {
			return nil, err
		}
	}
	safe := r.Repeatable || method == http.MethodGet || method == http.MethodHead
	for try := 1; ; try++ {
		resp, err := c.once(ctx, method, r, body)
		if !safe || try > 1 || !broken(resp, err) {
			if err != nil {
				return nil, unavailable(err)
			}
			return resp, nil
		}
		if resp != nil {
			io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16))
			resp.Body.Close()
		}
		select {
		case <-ctx.Done():
			return nil, unavailable(ctx.Err())
		case <-time.After(retryAfter):
		}
	}
}

func (c *Client) once(ctx context.Context, method string, r Request, body []byte) (*http.Response, error) {
	var rd io.Reader
	if body != nil {
		rd = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.URL+r.Path, rd)
	if err != nil {
		return nil, err
	}
	for k, v := range r.Header {
		req.Header[http.CanonicalHeaderKey(k)] = v
	}
	if body != nil && req.Header.Get("Content-Type") == "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.Token != "" {
		req.Header.Set("Authorization", "Bearer "+c.Token)
	}
	if r.Identity != "" {
		req.Header.Set(IdentityHeader, r.Identity)
	}
	hc := c.HTTP
	if hc == nil {
		hc = defaultHTTP
	}
	return hc.Do(req)
}

// broken reports whether the connection broke, core's or, as its 502 says,
// the provider's. A provider that is down (503) or slow (504) is not asked
// again at once: that keeps it down, and the caller waiting.
func broken(resp *http.Response, err error) bool {
	if err == nil {
		return resp.StatusCode == http.StatusBadGateway
	}
	var ne net.Error
	timeout := errors.As(err, &ne) && ne.Timeout()
	return !timeout && !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded)
}

// unavailable is err as ErrUnavailable, without the URL, which means nothing
// to people and may hold what they searched for.
func unavailable(err error) error {
	var ue *url.Error
	if errors.As(err, &ue) {
		err = ue.Err
	}
	return fmt.Errorf("%w: %w", ErrUnavailable, err)
}

// Provider is a plugin that provides a capability, as core lists it.
type Provider struct {
	Name      string `json:"name"`
	Title     string `json:"title"`
	Status    string `json:"status"` // starting, ready, degraded, unhealthy or stopped
	Mount     string `json:"mount"`
	Isolation string `json:"isolation"`
}

// Ready reports whether it can be called: a degraded one still serves what
// it can.
func (p Provider) Ready() bool { return p.Status == "ready" || p.Status == "degraded" }

// Label is what to call it for people: its title, else its name.
func (p Provider) Label() string {
	if p.Title != "" {
		return p.Title
	}
	return p.Name
}

// Providers lists the plugins that provide capability, in kigumi.yml's
// order, those that are down included: only the ones identity may access,
// or all when it is "". None installed is none and no error; an error means
// it is not known which there are.
func (c *Client) Providers(ctx context.Context, capability, identity string) ([]Provider, error) {
	var out struct {
		Items []Provider `json:"items"`
	}
	err := c.JSON(ctx, Request{Path: "/_kigumi/providers/" + url.PathEscape(capability), Identity: identity}, &out)
	if errors.Is(err, ErrNotInstalled) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	ps := []Provider{}
	for _, p := range out.Items {
		if p.Name != "" && !slices.ContainsFunc(ps, func(q Provider) bool { return q.Name == p.Name }) {
			ps = append(ps, p)
		}
	}
	return ps, nil
}

// Mount is where core serves the plugin called name, such as /catalog, for
// links to its pages. A plugin finds its own page with it too: Providers
// never lists the plugin that asks.
func (c *Client) Mount(ctx context.Context, name string) (string, error) {
	var list []struct{ Name, Mount string }
	if err := c.JSON(ctx, Request{Path: "/_kigumi/plugins", MaxAnswer: 4 << 20}, &list); err != nil {
		return "", fmt.Errorf("/_kigumi/plugins: %w", err)
	}
	for _, p := range list {
		if p.Name == name && strings.HasPrefix(p.Mount, "/") {
			return strings.TrimRight(p.Mount, "/"), nil
		}
	}
	return "", fmt.Errorf("/_kigumi/plugins has no mount of %s", name)
}
