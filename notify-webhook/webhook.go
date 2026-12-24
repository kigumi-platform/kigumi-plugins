package main

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/logs"
)

// The request each delivery makes follows Standard Webhooks
// (https://www.standardwebhooks.com): a JSON body of type, timestamp and
// data, and the webhook-id, webhook-timestamp and webhook-signature
// headers, so receivers verify it with any of its libraries.

const (
	payloadType    = "kigumi.notification"
	maxFileBytes   = 4 << 10
	minSecretBytes = 16
	maxAnswerShown = 200
	retryLater     = 30 * time.Second
	maxRetryAfter  = time.Hour
)

// newClient never follows a redirect: the endpoint is the one declared,
// and a signed request is not handed on to wherever an answer points. It
// connects only to public addresses, unless the request's context allows
// private ones (see allowPrivate), checking the address it connects to,
// so a name that resolves elsewhere later cannot reach inside.
func newClient(config func() *config) *http.Client {
	t := http.DefaultTransport.(*http.Transport).Clone() // honours HTTPS_PROXY
	proxies := proxyAddrs()
	d := &net.Dialer{Timeout: 10 * time.Second}
	t.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		if proxies[addr] {
			return d.DialContext(ctx, network, addr) // the proxy decides where it may go
		}
		host, port, err := net.SplitHostPort(addr)
		if err != nil {
			return nil, err
		}
		ips, err := net.DefaultResolver.LookupIPAddr(ctx, host)
		if err != nil {
			return nil, err
		}
		private, _ := ctx.Value(privateKey{}).(bool)
		var last error = errors.New("no address")
		for _, ip := range ips {
			if !private && internal(ip.IP) {
				last = fmt.Errorf("%s is a private address: only an allowedUrls entry lets a webhook reach one", ip.IP)
				continue
			}
			c, err := d.DialContext(ctx, network, net.JoinHostPort(ip.IP.String(), port))
			if err == nil {
				return c, nil
			}
			last = err
		}
		return nil, last
	}
	// logs.Transport gives each delivery a client span when the plugin
	// traces; it sends no traceparent here, as the endpoint is not core.
	return &http.Client{Transport: logs.Transport(t), CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

type privateKey struct{}

// internal reports whether ip is not a public address: loopback, private,
// link-local (such as a cloud's metadata service), shared or unspecified.
func internal(ip net.IP) bool {
	return ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() ||
		ip.IsInterfaceLocalMulticast() || ip.IsMulticast() || ip.IsUnspecified() || cgnat.Contains(ip)
}

var cgnat = &net.IPNet{IP: net.IPv4(100, 64, 0, 0), Mask: net.CIDRMask(10, 32)}

// proxyAddrs are the proxies' host:port, from the environment.
func proxyAddrs() map[string]bool {
	out := map[string]bool{}
	for _, k := range []string{"HTTPS_PROXY", "https_proxy", "HTTP_PROXY", "http_proxy"} {
		u, err := url.Parse(os.Getenv(k))
		if err != nil || u.Host == "" {
			continue
		}
		port := u.Port()
		if port == "" {
			port = map[string]string{"https": "443"}[u.Scheme]
			if port == "" {
				port = "80"
			}
		}
		out[net.JoinHostPort(u.Hostname(), port)] = true
	}
	return out
}

// secretURLRE matches the URLs of services whose webhook URL is itself the
// credential, its token in the path: Slack, Discord, Microsoft Teams and
// Google Chat. Such a URL goes in urlSecret, never in url. The schema's
// url has the same pattern under not.
var secretURLRE = regexp.MustCompile(`^https?://([^/?#]*\.)?(hooks\.slack\.com|discord(app)?\.com/api/webhooks|webhook\.office\.com|outlook\.office(365)?\.com/webhook|chat\.googleapis\.com)([/?#:]|$)`)

// checkPlainURL checks a Webhook's url, which anyone who may read the
// entity sees: as checkURL, and without what grants access, a query or a
// known secret URL.
func checkPlainURL(s string) error {
	if err := checkURL(s); err != nil {
		return err
	}
	u, _ := url.Parse(s)
	switch {
	case u.RawQuery != "" || u.ForceQuery:
		return errors.New("a query in the URL: everyone who may read the entity sees it; put the whole URL in urlSecret, or a token in tokenSecret")
	case secretURLRE.MatchString(strings.ToLower(s)):
		return fmt.Errorf("a %s webhook URL is its credential: put it in urlSecret", u.Hostname())
	}
	return nil
}

// checkURL allows https anywhere and http only to this host, without
// credentials or a fragment: a token belongs in tokenSecret or urlSecret.
func checkURL(s string) error {
	u, err := url.Parse(s)
	switch {
	case err != nil || u.Host == "":
		return errors.New("not an http or https URL")
	case u.User != nil:
		return errors.New("credentials in the URL: use tokenSecret, or urlSecret for the whole URL")
	case u.Fragment != "":
		return errors.New("a fragment is never sent")
	case u.Scheme == "https":
		return nil
	case u.Scheme == "http" && loopback(u.Hostname()):
		return nil
	case u.Scheme == "http":
		return fmt.Errorf("http goes unencrypted only to this host (localhost), not to %s: use https", u.Hostname())
	}
	return errors.New("not an http or https URL")
}

// loopback reports whether host is this machine.
func loopback(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// redactURL is where a URL goes, for people: its scheme and host, the
// rest left out as it may hold a token.
func redactURL(s string) string {
	u, err := url.Parse(s)
	if err != nil {
		return "(not a URL)"
	}
	out := u.Scheme + "://" + u.Host
	if strings.Trim(u.Path, "/") != "" || u.RawQuery != "" {
		out += "/…"
	}
	return out
}

// readFile reads a secret's file, dropping one trailing newline. Errors
// name the file, never its content.
func readFile(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, maxFileBytes+1))
	if err != nil {
		return "", err
	}
	if len(b) > maxFileBytes {
		return "", fmt.Errorf("%s: larger than %d bytes", path, maxFileBytes)
	}
	v := strings.TrimSuffix(strings.TrimSuffix(string(b), "\n"), "\r")
	if strings.TrimSpace(v) == "" {
		return "", fmt.Errorf("%s: empty", path)
	}
	return v, nil
}

// secrets reads signing secrets, one a line: whsec_ followed by base64,
// as Standard Webhooks writes them, or the raw text.
func secrets(v string) ([][]byte, error) {
	var out [][]byte
	for i, line := range strings.Split(v, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		key := []byte(line)
		if b64, ok := strings.CutPrefix(line, "whsec_"); ok {
			var err error
			if key, err = base64.StdEncoding.DecodeString(b64); err != nil {
				return nil, fmt.Errorf("line %d: whsec_ is followed by base64", i+1)
			}
		}
		if len(key) < minSecretBytes {
			return nil, fmt.Errorf("line %d: a secret has at least %d bytes", i+1, minSecretBytes)
		}
		out = append(out, key)
	}
	return out, nil
}

// sign is the webhook-signature of body: v1,<base64 HMAC-SHA256 of
// "id.timestamp.body"> for each secret, space-separated.
func sign(keys [][]byte, id string, ts int64, body []byte) string {
	var sigs []string
	for _, k := range keys {
		m := hmac.New(sha256.New, k)
		fmt.Fprintf(m, "%s.%d.", id, ts)
		m.Write(body)
		sigs = append(sigs, "v1,"+base64.StdEncoding.EncodeToString(m.Sum(nil)))
	}
	return strings.Join(sigs, " ")
}

// payload is the request body for d.
func payload(d *delivery, now time.Time) ([]byte, error) {
	n := d.Notification
	note := map[string]any{
		"id": n.ID, "plugin": n.Plugin, "topic": n.Topic, "title": n.Title, "severity": n.Severity,
		"at": n.At.UTC().Format(time.RFC3339), "required": n.Required,
	}
	for k, v := range map[string]string{"topicTitle": n.TopicTitle, "body": n.Body, "url": n.URL} {
		if v != "" {
			note[k] = v
		}
	}
	if len(n.Labels) > 0 {
		note["labels"] = n.Labels
	}
	if len(n.Timestamps) > 0 {
		ts := map[string]string{}
		for k, t := range n.Timestamps {
			ts[k] = t.UTC().Format(time.RFC3339)
		}
		note["timestamps"] = ts
	}
	to := map[string]string{"ref": d.To.Ref}
	if d.To.Name != "" {
		to["name"] = d.To.Name
	}
	if d.To.Timezone != "" {
		to["timezone"] = d.To.Timezone
	}
	return json.Marshal(map[string]any{
		"type":      payloadType,
		"timestamp": now.UTC().Format(time.RFC3339),
		"data": map[string]any{
			"destination":  d.To.Destination,
			"to":           to,
			"reason":       n.Reason,
			"notification": note,
		},
	})
}

// result is how a request went: sent, to be tried again after
// retryAfter, or else refused for good; message says what the endpoint
// answered, for the delivery record.
type result struct {
	sent       bool
	status     int
	retryAfter time.Duration
	message    string
	// reason and note are the Webhook's Delivering condition: what anyone
	// who may read the entity may see, so never the endpoint's answer, a
	// secret's path or a URL.
	reason, note string
	// exchange is the request as sent and the answer, for the Deliveries
	// tab of an event subscription; nil when no request was made.
	exchange *exchange
}

// exchange is one request and its answer, as the Deliveries tab shows
// them: secrets masked, bodies cut at maxExchangeBody.
type exchange struct {
	URL      string              `json:"url"`
	Request  map[string][]string `json:"requestHeaders"`
	Body     string              `json:"requestBody"`
	Status   int                 `json:"status,omitempty"`
	Response map[string][]string `json:"responseHeaders,omitempty"`
	Answer   string              `json:"responseBody,omitempty"`
	// Truncated says a body was cut.
	Truncated bool    `json:"truncated,omitempty"`
	Error     string  `json:"error,omitempty"`
	Seconds   float64 `json:"seconds"`
}

const maxExchangeBody = 16 << 10

// masked are headers whose values are never kept: kigumi's, and the
// Webhook's own from secrets.
func masked(h *webhook) map[string]bool {
	m := map[string]bool{"Authorization": true, "Webhook-Signature": true}
	for _, hd := range h.Headers {
		if hd.ValueSecret != "" {
			m[http.CanonicalHeaderKey(hd.Name)] = true
		}
	}
	return m
}

// newExchange records req, its body and where it went: the URL as written
// in the Webhook, or only its host when it came from urlSecret.
func newExchange(h *webhook, target string, req *http.Request, body []byte) *exchange {
	x := &exchange{URL: target, Request: map[string][]string{}}
	if h.URLSecret != "" {
		x.URL = redactURL(target)
	}
	hide := masked(h)
	for k, vs := range req.Header {
		if hide[k] {
			vs = []string{"…"}
		}
		x.Request[k] = vs
	}
	x.Body, x.Truncated = clipBody(body)
	return x
}

func clipBody(b []byte) (string, bool) {
	if len(b) <= maxExchangeBody {
		return string(b), false
	}
	return strings.ToValidUTF8(string(b[:maxExchangeBody]), ""), true
}

// because sets r's reason and note.
func (r result) because(reason, note string) result {
	r.reason, r.note = reason, note
	return r
}

func later(status int, wait time.Duration, msg string) result {
	return result{status: status, retryAfter: wait, message: msg}
}

// request is what post sends: its webhook-id, and its body as made at
// the time it is sent.
type request struct {
	id          string
	contentType string
	body        func(now time.Time) ([]byte, error)
}

// post makes req to h's endpoint.
func (s *server) post(ctx context.Context, c *config, h *webhook, rq request) result {
	target := h.URL
	if h.URLSecret != "" {
		v, err := c.secret(h.URLSecret)
		if err == nil {
			err = checkURL(strings.TrimSpace(v))
		}
		if err != nil {
			return later(0, retryLater, "urlSecret: "+err.Error()).because("SecretMissing", "Secret "+h.URLSecret+" (urlSecret) cannot be read; it is tried again")
		}
		target = strings.TrimSpace(v)
	}
	u, _ := url.Parse(target)
	ok, private := c.allowed(u)
	if !ok {
		// Fixed by the platform adding it to allowedUrls, or the team
		// changing the webhook: until then it is not sent.
		return result{message: redactURL(target) + " is not in allowedUrls"}.because("URLNotAllowed", "The URL is not in the plugin's allowedUrls; not sent")
	}
	ctx = context.WithValue(ctx, privateKey{}, private)
	now := s.now()
	body, err := rq.body(now)
	if err != nil {
		return result{message: err.Error()}.because("Rejected", "Couldn't encode the notification, so it wasn't sent")
	}
	ctx, cancel := context.WithTimeout(ctx, c.Timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(body))
	if err != nil {
		return later(0, retryLater, "the URL cannot be used").because("URLNotAllowed", "The URL cannot be used; it is tried again")
	}
	req.Header.Set("Content-Type", rq.contentType)
	req.Header.Set("User-Agent", "kigumi-"+defaultPluginName+"/"+pluginVersion)
	req.Header.Set("webhook-id", rq.id)
	req.Header.Set("webhook-timestamp", strconv.FormatInt(now.Unix(), 10))
	if h.SigningSecret != "" {
		v, err := c.secret(h.SigningSecret)
		var keys [][]byte
		if err == nil {
			keys, err = secrets(v)
		}
		if err != nil {
			return later(0, retryLater, "signingSecret: "+err.Error()).because("SecretMissing", "Secret "+h.SigningSecret+" (signingSecret) cannot be read; it is tried again")
		}
		req.Header.Set("webhook-signature", sign(keys, rq.id, now.Unix(), body))
	}
	if h.TokenSecret != "" {
		tok, err := c.secret(h.TokenSecret)
		if err != nil {
			return later(0, retryLater, "tokenSecret: "+err.Error()).because("SecretMissing", "Secret "+h.TokenSecret+" (tokenSecret) cannot be read; it is tried again")
		}
		req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(tok))
	}
	for _, hd := range h.Headers {
		v := hd.Value
		if hd.ValueSecret != "" {
			sec, err := c.secret(hd.ValueSecret)
			if err != nil {
				return later(0, retryLater, "headers: "+err.Error()).because("SecretMissing", "Secret "+hd.ValueSecret+" (header "+hd.Name+") cannot be read; it is tried again")
			}
			v = strings.TrimSpace(sec)
		}
		if strings.ContainsAny(v, "\r\n") {
			return result{message: "header " + hd.Name + ": its value is more than one line"}.because("Rejected", "Header "+hd.Name+"'s value is more than one line; not sent")
		}
		req.Header.Set(hd.Name, v)
	}

	x := newExchange(h, target, req, body)
	start := time.Now()
	res := s.do(req, target, x, now)
	x.Seconds = time.Since(start).Seconds()
	res.exchange = x
	return res
}

// do makes req and reads its answer into x.
func (s *server) do(req *http.Request, target string, x *exchange, now time.Time) result {
	resp, err := s.client.Do(req)
	if err != nil {
		// The URL may hold a token: say what failed, not where.
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		x.Error = err.Error()
		return later(0, retryLater, redactURL(target)+" is unreachable: "+err.Error()).because("Unreachable", "The endpoint is unreachable; it will be retried")
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, maxFileBytes))
	x.Status, x.Response = resp.StatusCode, resp.Header.Clone()
	var cut bool
	x.Answer, cut = clipBody(b)
	x.Truncated = x.Truncated || cut
	answered := "The endpoint returned HTTP " + strconv.Itoa(resp.StatusCode)
	msg := "HTTP " + strconv.Itoa(resp.StatusCode)
	if a := excerpt(b); a != "" {
		msg += ": " + a
	}
	switch code := resp.StatusCode; {
	case code >= 200 && code < 300:
		return result{sent: true, status: code, message: msg}.because("Delivered", "The last notification was sent; "+answered)
	case code == http.StatusTooManyRequests:
		return later(code, retryAfter(resp.Header.Get("Retry-After"), now, time.Minute), msg).because("RateLimited", answered+"; it is tried again")
	case code == http.StatusRequestTimeout || code >= 500:
		return later(code, retryAfter(resp.Header.Get("Retry-After"), now, retryLater), msg).because("EndpointFailing", answered+"; it is tried again")
	case code >= 300 && code < 400:
		return result{status: code, message: msg + " (a redirect, not followed: configure the URL it points to)"}.because("Rejected", answered+", a redirect, not followed; not sent")
	}
	return result{status: resp.StatusCode, message: msg}.because("Rejected", answered+"; not sent")
}

// retryAfter reads a Retry-After header, seconds or a date, up to an hour.
func retryAfter(h string, now time.Time, dflt time.Duration) time.Duration {
	d := dflt
	if n, err := strconv.Atoi(strings.TrimSpace(h)); err == nil && n > 0 {
		d = time.Duration(n) * time.Second
	} else if t, err := http.ParseTime(h); err == nil && t.After(now) {
		d = t.Sub(now).Round(time.Second)
	}
	return min(max(d, time.Second), maxRetryAfter)
}

// excerpt is the start of an answer's body, as one line of plain text.
func excerpt(b []byte) string {
	s := strings.Join(strings.Fields(clean(string(b))), " ")
	if r := []rune(s); len(r) > maxAnswerShown {
		s = string(r[:maxAnswerShown]) + "…"
	}
	return s
}

// clean takes control characters out of s.
func clean(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) && r != '\n' && r != '\t' {
			return -1
		}
		return r
	}, s)
}
