package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/logs"
)

const (
	callTimeout = 30 * time.Second
	maxBody     = 64 << 20 // of an answer: 500 issues are some 1 MB
	maxError    = 64 << 10

	issuesPage = 500 // the most SonarQube gives at once
	// maxIssues is the most SonarQube lists of one search, in all pages.
	maxIssues = 10_000

	// expiryHeader tells when the token used ends, when it does.
	expiryHeader = "SonarQube-Authentication-Token-Expiration"
	// sonarTime is how SonarQube writes times.
	sonarTime = "2006-01-02T15:04:05-0700"
)

// sonarError is SonarQube refusing or failing a call; status is 0 when it
// could not be reached. Its text is for admins, without the address.
type sonarError struct {
	status int
	err    error
}

func (e *sonarError) Error() string {
	switch e.status {
	case 0:
		return "it can't be reached: " + e.err.Error()
	case http.StatusUnauthorized:
		return "it refused the token: the token is wrong, expired or revoked"
	case http.StatusForbidden:
		return "the token has no permission to browse the project"
	}
	if e.err != nil {
		return fmt.Sprintf("it answered %d: %s", e.status, e.err)
	}
	return fmt.Sprintf("it answered %d", e.status)
}

func (e *sonarError) Unwrap() error { return e.err }

func statusOf(err error) int {
	if e := (*sonarError)(nil); errors.As(err, &e) {
		return e.status
	}
	return -1
}

// client calls one SonarQube's web API, only to read.
type client struct {
	base  string // without a trailing slash
	token string // the file with the token, read on every call
	org   string // SonarQube Cloud's organization, "" for a server
	http  *http.Client

	mu      sync.Mutex
	expires time.Time // the token, zero when it isn't told
}

// newClient makes a client that trusts the authorities in caFile besides
// the system's.
func newClient(base, tokenFile, org, caFile string) (*client, error) {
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
	return &client{base: strings.TrimRight(base, "/"), token: tokenFile, org: org,
		http: &http.Client{Timeout: callTimeout, Transport: logs.Transport(tr),
			// The token goes to the address configured, never where it points.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}, nil
}

func (c *client) get(ctx context.Context, path string, q url.Values, out any) error {
	raw, err := os.ReadFile(c.token)
	if err != nil {
		return fmt.Errorf("the token file %s can't be read", filepath.Base(c.token))
	}
	token := strings.TrimSpace(string(raw))
	if token == "" {
		return fmt.Errorf("the token file %s is empty", filepath.Base(c.token))
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.base+path+"?"+q.Encode(), nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/json")
	res, err := c.http.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err // without the address
		}
		return &sonarError{err: err}
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusUnauthorized {
		until, _ := time.Parse(sonarTime, res.Header.Get(expiryHeader))
		if !until.IsZero() || res.StatusCode == http.StatusOK {
			c.mu.Lock()
			c.expires = until
			c.mu.Unlock()
		}
	}
	if res.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(res.Body, maxError))
		var a struct {
			Errors []struct {
				Msg string `json:"msg"`
			} `json:"errors"`
		}
		e := &sonarError{status: res.StatusCode}
		if json.Unmarshal(b, &a) == nil && len(a.Errors) > 0 {
			e.err = errors.New(clip(a.Errors[0].Msg, 300))
		}
		return e
	}
	b, err := io.ReadAll(io.LimitReader(res.Body, maxBody+1))
	switch {
	case err != nil:
		return &sonarError{err: err}
	case len(b) > maxBody:
		return fmt.Errorf("its answer is over %d MiB", maxBody>>20)
	}
	if err := json.Unmarshal(b, out); err != nil {
		return errors.New("its answer isn't one of SonarQube")
	}
	return nil
}

func (c *client) expiry() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.expires
}

// metric is what SonarQube tells of something it measures.
type metric struct {
	Key  string `json:"key"`
	Name string `json:"name"`
	Type string `json:"type"` // INT, PERCENT, RATING, WORK_DUR, ...
}

// metrics are all it measures. Asking for one it doesn't have fails for
// them all.
func (c *client) metrics(ctx context.Context) (map[string]metric, error) {
	out := map[string]metric{}
	for p := 1; p <= 10; p++ {
		var a struct {
			Metrics []metric `json:"metrics"`
			Total   int      `json:"total"`
		}
		if err := c.get(ctx, "/api/metrics/search", url.Values{"ps": {"500"}, "p": {strconv.Itoa(p)}}, &a); err != nil {
			return nil, err
		}
		for _, m := range a.Metrics {
			out[m.Key] = m
		}
		if len(a.Metrics) == 0 || len(out) >= a.Total {
			break
		}
	}
	return out, nil
}

// standard says that it rates as it did before software qualities, in what
// it calls Standard Experience. An older one doesn't tell.
func (c *client) standard(ctx context.Context) (bool, error) {
	var a struct {
		Mode string `json:"mode"`
	}
	err := c.get(ctx, "/api/v2/clean-code-policy/mode", nil, &a)
	if s := statusOf(err); s == http.StatusNotFound || s == http.StatusForbidden || s == http.StatusBadRequest {
		return false, nil
	}
	return a.Mode == "STANDARD_EXPERIENCE", err
}

type component struct {
	Key           string `json:"key"`
	Name          string `json:"name"`
	Qualifier     string `json:"qualifier"`
	Organization  string `json:"organization"`
	AnalysisDate  string `json:"analysisDate"`
	LeakPeriod    string `json:"leakPeriodDate"`
	Version       string `json:"version"`
	NeedIssueSync bool   `json:"needIssueSync"`
}

// show reads a project, nil when it isn't there, can't be read, or isn't a
// project of the organization. Which it is isn't told. Only this call tells
// that a project can't be read: the others answer as if it were empty.
func (c *client) show(ctx context.Context, key string) (*component, error) {
	var a struct {
		Component component `json:"component"`
	}
	err := c.get(ctx, "/api/components/show", url.Values{"component": {key}}, &a)
	switch s := statusOf(err); {
	case s == http.StatusNotFound || s == http.StatusForbidden:
		return nil, nil
	case err != nil:
		return nil, err
	}
	// A file's key begins with its project's.
	if k := &a.Component; k.Key == key && k.Qualifier == "TRK" && (c.org == "" || k.Organization == c.org) {
		return k, nil
	}
	return nil, nil
}

// measures reads the values of keys: of all the code, and of new code for
// those that begin with new_.
func (c *client) measures(ctx context.Context, project string, keys []string) (map[string]string, error) {
	type period struct {
		Value string `json:"value"`
	}
	var a struct {
		Component struct {
			Measures []struct {
				Metric  string   `json:"metric"`
				Value   string   `json:"value"`
				Period  *period  `json:"period"`
				Periods []period `json:"periods"` // SonarQube Cloud's
			} `json:"measures"`
		} `json:"component"`
	}
	if err := c.get(ctx, "/api/measures/component", url.Values{"component": {project}, "metricKeys": {strings.Join(keys, ",")}}, &a); err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, m := range a.Component.Measures {
		v := m.Value
		if v == "" && m.Period != nil {
			v = m.Period.Value
		}
		if v == "" && len(m.Periods) > 0 {
			v = m.Periods[0].Value
		}
		if v != "" {
			out[m.Metric] = v
		}
	}
	return out, nil
}

// issue is what the plugin reads of a security issue.
type issue struct {
	Key         string   `json:"key"`
	Rule        string   `json:"rule"`
	Severity    string   `json:"severity"`
	Component   string   `json:"component"`
	Line        int      `json:"line"`
	Message     string   `json:"message"`
	Tags        []string `json:"tags"`
	IssueStatus string   `json:"issueStatus"`
	Resolution  string   `json:"resolution"`
	Comments    []struct {
		Markdown  string `json:"markdown"`
		CreatedAt string `json:"createdAt"`
	} `json:"comments"`
	Impacts []struct {
		Quality  string `json:"softwareQuality"`
		Severity string `json:"severity"`
	} `json:"impacts"`
}

type issues struct {
	list  []issue
	rules map[string]string // their names
	paths map[string]string // of the components, from the project's folder
	more  bool              // SonarQube has more than it lists
}

// securityIssues reads the project's issues that weaken its security, those
// somebody decided to leave too.
func (c *client) securityIssues(ctx context.Context, project string) (*issues, error) {
	q := url.Values{"impactSoftwareQualities": {"SECURITY"}, "issueStatuses": {"OPEN,CONFIRMED,ACCEPTED,FALSE_POSITIVE"},
		"additionalFields": {"comments,rules"}, "ps": {strconv.Itoa(issuesPage)}}
	if c.org == "" {
		q.Set("components", project)
	} else {
		q.Set("componentKeys", project)
		q.Set("organization", c.org)
	}
	out := &issues{rules: map[string]string{}, paths: map[string]string{}}
	for p := 1; p*issuesPage <= maxIssues; p++ {
		q.Set("p", strconv.Itoa(p))
		var a struct {
			Total  int `json:"total"`
			Paging struct {
				Total int `json:"total"`
			} `json:"paging"`
			Issues     []issue `json:"issues"`
			Components []struct {
				Key  string `json:"key"`
				Path string `json:"path"`
			} `json:"components"`
			Rules []struct {
				Key  string `json:"key"`
				Name string `json:"name"`
			} `json:"rules"`
		}
		if err := c.get(ctx, "/api/issues/search", q, &a); err != nil {
			return nil, err
		}
		for _, k := range a.Components {
			out.paths[k.Key] = k.Path
		}
		for _, r := range a.Rules {
			out.rules[r.Key] = r.Name
		}
		out.list = append(out.list, a.Issues...)
		total := max(a.Total, a.Paging.Total)
		if len(out.list) >= total {
			return out, nil
		}
		if len(a.Issues) == 0 {
			return nil, errors.New("its list of issues ended early")
		}
	}
	out.more = true
	return out, nil
}

// clip cuts s to at most n bytes, between characters.
func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return strings.ToValidUTF8(s[:n], "") + "…"
}
