package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/toolprojects"
)

const (
	issuesPage = 500 // the most SonarQube gives at once
	// maxIssues is the most SonarQube lists of one search, in all pages.
	maxIssues = 10_000

	// expiryHeader tells when the token used ends, when it does.
	expiryHeader = "SonarQube-Authentication-Token-Expiration"
	// sonarTime is how SonarQube writes times.
	sonarTime = "2006-01-02T15:04:05-0700"
)

// client calls one SonarQube's web API, only to read.
type client struct {
	api *toolprojects.Client
	org string // SonarQube Cloud's organization, "" for a server

	mu      sync.Mutex
	expires time.Time // the token, zero when it isn't told
}

func (c *client) get(ctx context.Context, path string, q url.Values, out any) error {
	b, h, err := c.api.Get(ctx, path, q, func(h http.Header, token string) { h.Set("Authorization", "Bearer "+token) })
	status := toolprojects.Status(err)
	if h != nil && status != http.StatusUnauthorized {
		until, _ := time.Parse(sonarTime, h.Get(expiryHeader))
		if !until.IsZero() || err == nil {
			c.mu.Lock()
			c.expires = until
			c.mu.Unlock()
		}
	}
	if status > 0 {
		var a struct {
			Errors []struct {
				Msg string `json:"msg"`
			} `json:"errors"`
		}
		e := &toolprojects.Error{Status: status}
		if json.Unmarshal(b, &a) == nil && len(a.Errors) > 0 {
			e.Err = errors.New(toolprojects.Clip(a.Errors[0].Msg, 300))
		}
		return e
	}
	if err != nil {
		return err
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
	if s := toolprojects.Status(err); s == http.StatusNotFound || s == http.StatusForbidden || s == http.StatusBadRequest {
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
	switch s := toolprojects.Status(err); {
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
