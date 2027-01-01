package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/findings"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/toolprojects"
)

const (
	// learnEvery is how often what the server measures is read.
	learnEvery = time.Hour
	staleAfter = toolprojects.StaleAfter
)

// condition is one that the quality gate sets.
type condition struct {
	Metric string `json:"metric"`
	Name   string `json:"name"`
	Type   string `json:"type"`
	// AtLeast says that the value has to reach Limit; else it can't be over.
	AtLeast bool     `json:"atLeast"`
	Limit   float64  `json:"limit"`
	Value   *float64 `json:"value,omitempty"`
	Passed  bool     `json:"passed"`
}

type gate struct {
	Passed     bool        `json:"passed"`
	Conditions []condition `json:"conditions"`
	// FewLines says that some conditions didn't count, as little was
	// changed.
	FewLines bool `json:"fewLines,omitempty"`
}

// snapshot is a project as it was read. It is never changed.
type snapshot struct {
	Name, Version string
	// AnalyzedAt is zero when it never was.
	AnalyzedAt, NewSince time.Time
	Gate                 *gate
	Standard             bool // rated without software qualities
	Values               map[string]string

	Findings []findings.Finding
	More     bool // there are more than SonarQube lists
	Indexing bool // SonarQube can't tell all issues yet
}

func (p *snapshot) number(key string) *float64 {
	v, err := strconv.ParseFloat(p.Values[key], 64)
	if err != nil {
		return nil
	}
	return &v
}

// either is the value of a measure by its name among software qualities, or
// by the one before them, as the server rates.
func (p *snapshot) either(quality, standard string) *float64 {
	if p.Standard {
		quality, standard = standard, quality
	}
	if v := p.number(quality); v != nil {
		return v
	}
	return p.number(standard)
}

// sonarServer is one SonarQube.
type sonarServer struct {
	title      string
	public     string // the address people open
	client     *client
	withIssues bool
	now        func() time.Time

	mu       sync.Mutex
	metrics  map[string]metric
	standard bool
	learned  time.Time
}

// wanted are the measures asked for, of those the server has.
var wanted = []string{
	"quality_gate_details", "coverage", "new_coverage", "duplicated_lines_density", "new_duplicated_lines_density", "ncloc", "new_lines",
	"software_quality_reliability_rating", "new_software_quality_reliability_rating", "software_quality_reliability_issues", "new_software_quality_reliability_issues",
	"software_quality_maintainability_rating", "new_software_quality_maintainability_rating", "software_quality_maintainability_issues", "new_software_quality_maintainability_issues",
	"software_quality_security_rating", "new_software_quality_security_rating", "software_quality_security_issues", "new_software_quality_security_issues",
	"reliability_rating", "new_reliability_rating", "bugs", "new_bugs",
	"sqale_rating", "new_maintainability_rating", "code_smells", "new_code_smells",
	"security_rating", "new_security_rating", "vulnerabilities", "new_vulnerabilities",
}

// fetch reads a project, nil when it is missing.
func (v *sonarServer) fetch(ctx context.Context, key string) (*snapshot, error) {
	k, err := v.client.show(ctx, key)
	if err != nil || k == nil {
		return nil, err
	}
	out := &snapshot{Name: k.Name, Version: k.Version, Values: map[string]string{}}
	if out.Version == "not provided" {
		out.Version = ""
	}
	if out.AnalyzedAt, _ = time.Parse(sonarTime, k.AnalysisDate); out.AnalyzedAt.IsZero() {
		return out, nil
	}
	out.NewSince, _ = time.Parse(sonarTime, k.LeakPeriod)
	metrics, standard, err := v.learn(ctx)
	if err != nil {
		return nil, err
	}
	out.Standard = standard
	var ask []string
	for _, m := range wanted {
		if _, ok := metrics[m]; ok {
			ask = append(ask, m)
		}
	}
	if out.Values, err = v.client.measures(ctx, key, ask); err != nil {
		if toolprojects.Status(err) == http.StatusNotFound { // a measure is gone, after an upgrade
			v.mu.Lock()
			v.learned = time.Time{}
			v.mu.Unlock()
		}
		return nil, err
	}
	out.Gate = gateOf(out.Values["quality_gate_details"], metrics)
	delete(out.Values, "quality_gate_details")
	if !v.withIssues {
		return out, nil
	}
	if out.Indexing = k.NeedIssueSync; out.Indexing {
		return out, nil
	}
	list, err := v.client.securityIssues(ctx, key)
	if err != nil {
		return nil, err
	}
	out.Findings, out.More = v.findingsOf(key, list), list.more
	return out, nil
}

// learn is what the server measures, and how it rates.
func (v *sonarServer) learn(ctx context.Context) (map[string]metric, bool, error) {
	v.mu.Lock()
	metrics, standard, at := v.metrics, v.standard, v.learned
	v.mu.Unlock()
	if !at.IsZero() && v.now().Sub(at) < learnEvery {
		return metrics, standard, nil
	}
	metrics, err := v.client.metrics(ctx)
	if err != nil {
		return nil, false, err
	}
	if standard, err = v.client.standard(ctx); err != nil {
		return nil, false, err
	}
	v.mu.Lock()
	v.metrics, v.standard, v.learned = metrics, standard, v.now()
	v.mu.Unlock()
	return metrics, standard, nil
}

// gateOf reads the measure with the quality gate's conditions, nil when the
// project has none.
func gateOf(raw string, metrics map[string]metric) *gate {
	var d struct {
		Level      string `json:"level"`
		Ignored    bool   `json:"ignoredConditions"`
		Conditions []struct {
			Metric string `json:"metric"`
			Op     string `json:"op"`
			Error  string `json:"error"`
			Actual string `json:"actual"`
			Level  string `json:"level"`
		} `json:"conditions"`
	}
	if raw == "" || json.Unmarshal([]byte(raw), &d) != nil || d.Level == "" {
		return nil
	}
	g := &gate{Passed: d.Level != "ERROR", FewLines: d.Ignored, Conditions: []condition{}}
	for _, c := range d.Conditions {
		out := condition{Metric: c.Metric, Name: c.Metric, AtLeast: c.Op == "LT", Passed: c.Level != "ERROR"}
		if m, ok := metrics[c.Metric]; ok {
			out.Name, out.Type = m.Name, m.Type
		}
		var err error
		if out.Limit, err = strconv.ParseFloat(c.Error, 64); err != nil {
			continue
		}
		if n, err := strconv.ParseFloat(c.Actual, 64); err == nil {
			out.Value = &n
		}
		g.Conditions = append(g.Conditions, out)
	}
	// What failed comes first.
	slices.SortStableFunc(g.Conditions, func(a, b condition) int {
		switch {
		case a.Passed == b.Passed:
			return 0
		case b.Passed:
			return -1
		}
		return 1
	})
	return g
}

func (v *sonarServer) projectURL(key string) string {
	return v.public + "/dashboard?id=" + url.QueryEscape(key)
}

// link is t's page, "" when its server is no longer in the config.
func (s *server) link(t *toolprojects.Target) string {
	if v := s.settings.Load().servers[t.Server]; v != nil {
		return v.projectURL(t.Project)
	}
	return ""
}

// secretRules tell of passwords and keys in code, besides the rules of the
// repository secrets.
var secretRules = []string{"S2068", "S6418"}

// configRepos are the rules about how things are set up, not about code.
var configRepos = []string{"ansible", "azureresourcemanager", "cloudformation", "docker", "githubactions", "kubernetes", "terraform"}

func kindOf(i *issue) findings.Kind {
	repo, rule, _ := strings.Cut(i.Rule, ":")
	switch {
	case repo == "secrets" || slices.Contains(i.Tags, "secret") || slices.Contains(secretRules, rule):
		return findings.Secret
	case slices.Contains(configRepos, repo):
		return findings.Configuration
	}
	return findings.Code
}

func severityOf(i *issue) findings.Severity {
	for _, m := range i.Impacts {
		if m.Quality == "SECURITY" {
			switch m.Severity {
			case "BLOCKER":
				return findings.Critical
			case "HIGH":
				return findings.High
			case "MEDIUM":
				return findings.Medium
			case "LOW", "INFO":
				return findings.Low
			}
		}
	}
	switch i.Severity {
	case "BLOCKER":
		return findings.Critical
	case "CRITICAL":
		return findings.High
	case "MAJOR":
		return findings.Medium
	case "MINOR", "INFO":
		return findings.Low
	}
	return findings.Unknown
}

const scanID = "sonarqube"

// findingsOf are the issues as security-source.v1 has them.
func (v *sonarServer) findingsOf(project string, list *issues) []findings.Finding {
	out := []findings.Finding{}
	for n := range list.list {
		i := &list.list[n]
		f := findings.Finding{Key: i.Key, Scan: scanID, Kind: kindOf(i), ID: i.Rule, Title: i.Message, Severity: severityOf(i),
			URL: v.public + "/project/issues?id=" + url.QueryEscape(project) + "&open=" + url.QueryEscape(i.Key)}
		if p := list.paths[i.Component]; p != "" {
			f.Location = &findings.Location{Path: p, Line: i.Line}
		}
		reason := ""
		if f.Kind == findings.Secret {
			f.Title = list.rules[i.Rule] // what people write can quote it
		} else if len(i.Comments) > 0 {
			last := i.Comments[0]
			for _, c := range i.Comments[1:] {
				if c.CreatedAt > last.CreatedAt {
					last = c
				}
			}
			reason = last.Markdown
		}
		switch {
		case i.IssueStatus == "ACCEPTED" || i.IssueStatus == "" && i.Resolution == "WONTFIX":
			f.Decision = &findings.Decision{State: findings.Accepted, Reason: reason}
		case i.IssueStatus == "FALSE_POSITIVE" || i.IssueStatus == "" && i.Resolution == "FALSE-POSITIVE":
			f.Decision = &findings.Decision{State: findings.FalsePositive, Reason: reason}
		}
		out = append(out, f)
	}
	slices.SortFunc(out, func(a, b findings.Finding) int { return strings.Compare(a.Key, b.Key) })
	return out
}
