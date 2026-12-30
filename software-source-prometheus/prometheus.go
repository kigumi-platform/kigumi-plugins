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
	"regexp"
	"strconv"
	"strings"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/logs"
)

const (
	queryTimeout = 30 * time.Second
	// maxBody bounds what is read of an answer: some 500 bytes a series.
	maxBody  = 64 << 20
	maxError = 64 << 10
)

// query finds every instance of one kind of software, with its version.
type query struct {
	software string
	expr     string
	label    string // with the version
	// pick tells the software and its version from a series' labels, when
	// the label alone doesn't.
	pick func(labels map[string]string) (software, version string)
}

func (q *query) read(labels map[string]string) (software, version string) {
	if q.pick != nil {
		return q.pick(labels)
	}
	return q.software, strings.TrimSpace(labels[q.label])
}

// readyMade are the queries of the exporters most people use. testdata has
// what they answer.
var readyMade = []*query{
	{software: "postgresql", expr: "pg_static", label: "short_version", pick: postgresql},
	{software: "redis", expr: "redis_instance_info", label: "redis_version", pick: redis},
	{software: "valkey", expr: "redis_instance_info", label: "valkey_version", pick: redis},
	{software: "mysql", expr: "mysql_version_info", label: "version", pick: mysql},
	{software: "mariadb", expr: "mysql_version_info", label: "version", pick: mysql},
	{software: "kubernetes", expr: "kubernetes_build_info", label: "git_version", pick: kubernetes},
}

// postgresql: the exporter makes three numbers of PostgreSQL's two.
func postgresql(l map[string]string) (string, string) {
	v := l["short_version"]
	if major, _ := strconv.Atoi(strings.SplitN(v, ".", 2)[0]); major >= 10 && strings.Count(v, ".") == 2 {
		v = strings.TrimSuffix(v, ".0")
	}
	return "postgresql", v
}

// redis: Valkey also gives the version of Redis it is compatible with.
func redis(l map[string]string) (string, string) {
	if v := l["valkey_version"]; v != "" {
		return "valkey", v
	}
	return "redis", l["redis_version"]
}

func mysql(l map[string]string) (string, string) {
	if strings.Contains(strings.ToLower(l["version"]+" "+l["version_comment"]), "mariadb") {
		return "mariadb", l["version"]
	}
	return "mysql", l["version"]
}

var kubernetesRE = regexp.MustCompile(`^v?(1\.\d+\.\d+.*)$`)

// kubernetes: other API servers, such as metrics-server, have the metric
// too, with versions of their own. Clouds support theirs for longer.
func kubernetes(l map[string]string) (string, string) {
	m := kubernetesRE.FindStringSubmatch(l["git_version"])
	switch {
	case m == nil:
		return "", ""
	case strings.Contains(m[1], "-eks-"):
		return "amazon-eks", m[1]
	case strings.Contains(m[1], "-gke."):
		return "google-kubernetes-engine", m[1]
	}
	return "kubernetes", m[1]
}

// promError is Prometheus refusing or failing a query; status is 0 when it
// could not be reached. Its text is for admins, without the address.
type promError struct {
	status int
	err    error
}

func (e *promError) Error() string {
	switch e.status {
	case 0:
		return "it can't be reached: " + e.err.Error()
	case http.StatusUnauthorized:
		return "it refused the credential: it is missing, wrong or expired"
	case http.StatusForbidden:
		return "the credential has no permission to query"
	}
	if e.err != nil {
		return fmt.Sprintf("it answered %d: %s", e.status, e.err)
	}
	return fmt.Sprintf("it answered %d", e.status)
}

func (e *promError) Unwrap() error { return e.err }

// client queries one Prometheus.
type client struct {
	base     string // without a trailing slash
	tenant   string
	token    string // the file with the token, read on every call; "" for none
	username string // with it, the token is a password
	http     *http.Client
}

// trust makes the HTTP client, which trusts the authorities in caFile
// besides the system's.
func (c *client) trust(caFile string) error {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	if caFile != "" {
		pem, err := os.ReadFile(caFile)
		if err != nil {
			return fmt.Errorf("caFile: %w", err)
		}
		pool, err := x509.SystemCertPool()
		if err != nil || pool == nil {
			pool = x509.NewCertPool()
		}
		if !pool.AppendCertsFromPEM(pem) {
			return errors.New("caFile has no certificate")
		}
		tr.TLSClientConfig = &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}
	}
	c.http = &http.Client{Timeout: queryTimeout, Transport: logs.Transport(tr),
		// The credential goes to the address configured, never where it points.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	return nil
}

// query runs expr as of now and answers the labels of its series. partial
// is why some can be missing, "" when none is.
func (c *client) query(ctx context.Context, expr string) (series []map[string]string, partial string, err error) {
	form := url.Values{"query": {expr}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base+"/api/v1/query", strings.NewReader(form.Encode()))
	if err != nil {
		return nil, "", err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	if c.tenant != "" {
		req.Header.Set("X-Scope-OrgID", c.tenant)
	}
	if c.token != "" {
		raw, err := os.ReadFile(c.token)
		if err != nil {
			return nil, "", fmt.Errorf("the token file %s can't be read", filepath.Base(c.token))
		}
		token := strings.TrimSpace(string(raw))
		if token == "" {
			return nil, "", fmt.Errorf("the token file %s is empty", filepath.Base(c.token))
		}
		if c.username != "" {
			req.SetBasicAuth(c.username, token)
		} else {
			req.Header.Set("Authorization", "Bearer "+token)
		}
	}
	res, err := c.http.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err // without the address
		}
		return nil, "", &promError{err: err}
	}
	defer res.Body.Close()
	var a struct {
		Data struct {
			ResultType string `json:"resultType"`
			Result     []struct {
				Metric map[string]string `json:"metric"`
			} `json:"result"`
		} `json:"data"`
		Error    string   `json:"error"`
		Warnings []string `json:"warnings"`
	}
	if res.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(res.Body, maxError))
		e := &promError{status: res.StatusCode}
		if json.Unmarshal(b, &a) == nil && a.Error != "" {
			e.err = errors.New(clip(a.Error, 300))
		}
		return nil, "", e
	}
	b, err := io.ReadAll(io.LimitReader(res.Body, maxBody+1))
	switch {
	case err != nil:
		return nil, "", &promError{err: err}
	case len(b) > maxBody:
		return nil, "", fmt.Errorf("its answer is over %d MiB", maxBody>>20)
	}
	// A scalar's result isn't a list of series, so what it is comes first.
	var kind struct {
		Status string `json:"status"`
		Data   struct {
			ResultType string `json:"resultType"`
		} `json:"data"`
	}
	if json.Unmarshal(b, &kind) != nil || kind.Status != "success" {
		return nil, "", errors.New("its answer isn't one of Prometheus")
	}
	if kind.Data.ResultType != "vector" {
		return nil, "", fmt.Errorf("the query gives a %s, not series with labels", clip(kind.Data.ResultType, 20))
	}
	if err := json.Unmarshal(b, &a); err != nil {
		return nil, "", errors.New("its answer can't be read")
	}
	for _, r := range a.Data.Result {
		series = append(series, r.Metric)
	}
	return series, clip(strings.Join(a.Warnings, "; "), 300), nil
}

// clip cuts s to at most n bytes, between characters.
func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return strings.ToValidUTF8(s[:n], "") + "…"
}
