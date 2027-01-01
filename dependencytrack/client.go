package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/findings"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/toolprojects"
)

const (
	pageSize = 500
	// maxViolations is how many policy violations are shown of a version,
	// and maxRead how many entries of one list are read.
	maxViolations = 500
	maxRead       = 20_000
)

// trackServer is one Dependency-Track, 4 or 5: both answer these calls alike.
type trackServer struct {
	api      *toolprojects.Client
	public   string // the address people open
	policies bool
	findings bool
}

// get reads path into out, and answers how many entries its list has, -1
// when that isn't told.
func (v *trackServer) get(ctx context.Context, path string, q url.Values, out any) (int, error) {
	b, h, err := v.api.Get(ctx, "/api/v1"+path, q, func(h http.Header, token string) { h.Set("X-Api-Key", token) })
	if err != nil {
		return -1, err
	}
	if json.Unmarshal(b, out) != nil {
		return -1, errors.New("its answer isn't one of Dependency-Track")
	}
	total, err := strconv.Atoi(h.Get("X-Total-Count"))
	if err != nil {
		total = -1
	}
	return total, nil
}

// pages reads a whole list. Version 4 answers some lists whole whatever page
// is asked for, so each entry is taken once, by its id. more says that there
// are more than maxRead.
func pages[T any](ctx context.Context, v *trackServer, path string, q url.Values, id func(*T) string) (out []T, more bool, err error) {
	seen := map[string]bool{}
	for p := 1; ; p++ {
		q.Set("pageSize", strconv.Itoa(pageSize))
		q.Set("pageNumber", strconv.Itoa(p))
		var page []T
		total, err := v.get(ctx, path, q, &page)
		if err != nil {
			return nil, false, err
		}
		before := len(out)
		for i := range page {
			if k := id(&page[i]); !seen[k] {
				seen[k] = true
				out = append(out, page[i])
			}
		}
		switch {
		case len(out) >= total && total >= 0, len(page) < pageSize && total < 0:
			return out, false, nil
		case len(out) >= maxRead:
			return out, true, nil
		case len(out) == before:
			// Something was added or removed between two pages.
			return nil, false, errors.New("its list changed while it was read")
		}
	}
}

// milli is a time as Dependency-Track writes it, in milliseconds.
type milli int64

func (m milli) time() time.Time {
	if m <= 0 {
		return time.Time{}
	}
	return time.UnixMilli(int64(m)).UTC().Truncate(time.Second)
}

// project is one version of a project.
type project struct {
	UUID       string `json:"uuid"`
	Name       string `json:"name"`
	Version    string `json:"version"`
	Classifier string `json:"classifier"`
	Active     *bool  `json:"active"`
	IsLatest   bool   `json:"isLatest"`
	Uploaded   milli  `json:"lastBomImport"`
	Analyzed   milli  `json:"lastVulnerabilityAnalysis"`
	Metrics    *struct {
		Components int `json:"components"`
		counts
	} `json:"metrics"`
}

// counts are how many vulnerabilities there are of each severity.
type counts struct {
	Critical   int `json:"critical"`
	High       int `json:"high"`
	Medium     int `json:"medium"`
	Low        int `json:"low"`
	Unassigned int `json:"unassigned"`
}

// newest are the versions uploaded last of the project, nil when it isn't
// there or the token can't read it. Which it is isn't told.
func (v *trackServer) newest(ctx context.Context, name string) ([]project, error) {
	var out []project
	_, err := v.get(ctx, "/project", url.Values{"name": {name}, "sortName": {"lastBomImport"}, "sortOrder": {"desc"}, "pageSize": {"50"}, "pageNumber": {"1"}}, &out)
	if err != nil {
		return nil, err
	}
	same := out[:0]
	for _, p := range out {
		if p.Name == name {
			same = append(same, p)
		}
	}
	return same, nil
}

// one reads one version, nil when it isn't there.
func (v *trackServer) one(ctx context.Context, path string, q url.Values) (*project, error) {
	p := &project{}
	_, err := v.get(ctx, path, q, p)
	if toolprojects.Status(err) == http.StatusNotFound {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if p.UUID == "" {
		return nil, errors.New("its answer isn't one of Dependency-Track")
	}
	return p, nil
}

// version finds the version by its name. People write 1.4.0 and v1.4.0 for
// the same one.
func (v *trackServer) version(ctx context.Context, name, version string) (*project, error) {
	p, err := v.one(ctx, "/project/lookup", url.Values{"name": {name}, "version": {version}})
	if p != nil || err != nil {
		return p, err
	}
	return v.one(ctx, "/project/lookup", url.Values{"name": {name}, "version": {otherName(version)}})
}

// otherName is version with a v, or without the one it has.
func otherName(version string) string {
	if rest, ok := strings.CutPrefix(version, "v"); ok {
		return rest
	}
	return "v" + version
}

func sameVersion(a, b string) bool { return a == b || a == otherName(b) }

// latest is the version marked as the latest one, or the one uploaded last.
func (v *trackServer) latest(ctx context.Context, name string, newest []project) (*project, error) {
	p, err := v.one(ctx, "/project/latest/"+url.PathEscape(name), nil)
	if p != nil || err != nil {
		return p, err
	}
	best := -1
	for i, p := range newest {
		if (p.Active == nil || *p.Active) && p.Uploaded > 0 && (best < 0 || p.Uploaded > newest[best].Uploaded) {
			best = i
		}
	}
	if best < 0 {
		return nil, nil
	}
	return v.one(ctx, "/project/"+url.PathEscape(newest[best].UUID), nil)
}

type component struct {
	Name     string `json:"name"`
	Group    string `json:"group"`
	Version  string `json:"version"`
	Purl     string `json:"purl"`
	License  string `json:"license"`
	Resolved *struct {
		ID   string `json:"licenseId"`
		Name string `json:"name"`
	} `json:"resolvedLicense"`
}

func (c *component) name() string {
	if c.Group != "" {
		return c.Group + "/" + c.Name
	}
	return c.Name
}

// violation is a component that breaks a policy.
type violation struct {
	Type      string `json:"type"` // license, security or operational
	Policy    string `json:"policy"`
	Level     string `json:"level"` // violation, warning or info
	Component string `json:"component"`
	Version   string `json:"version,omitempty"`
	License   string `json:"license,omitempty"`
}

var levels = map[string]string{"FAIL": "violation", "WARN": "warning", "INFO": "info"}

// violations reads what breaks a policy and nobody approved.
func (v *trackServer) violations(ctx context.Context, uuid string) ([]violation, error) {
	type entry struct {
		UUID      string    `json:"uuid"`
		Type      string    `json:"type"`
		Component component `json:"component"`
		Condition struct {
			Policy struct {
				Name  string `json:"name"`
				State string `json:"violationState"`
			} `json:"policy"`
		} `json:"policyCondition"`
		Analysis struct {
			State      string `json:"analysisState"`
			Suppressed bool   `json:"isSuppressed"`
		} `json:"analysis"`
	}
	list, more, err := pages(ctx, v, "/violation/project/"+url.PathEscape(uuid), url.Values{}, func(e *entry) string { return e.UUID })
	if err != nil {
		return nil, err
	}
	if more {
		return nil, errors.New("it has too many policy violations to read")
	}
	out := []violation{}
	for i := range list {
		e := &list[i]
		if e.Analysis.Suppressed || e.Analysis.State == "APPROVED" {
			continue
		}
		one := violation{Type: strings.ToLower(e.Type), Policy: e.Condition.Policy.Name, Level: levels[e.Condition.Policy.State], Component: e.Component.name(), Version: e.Component.Version, License: e.Component.License}
		if one.Level == "" {
			one.Level = "info"
		}
		if r := e.Component.Resolved; r != nil {
			if one.License = r.ID; one.License == "" {
				one.License = r.Name
			}
		}
		out = append(out, one)
	}
	return out, nil
}

// outdated is how many direct and other components have a newer version, 0
// also when Dependency-Track doesn't look for those.
func (v *trackServer) outdated(ctx context.Context, uuid string) (int, error) {
	var page []struct{}
	total, err := v.get(ctx, "/component/project/"+url.PathEscape(uuid), url.Values{"onlyOutdated": {"true"}, "pageSize": {"1"}, "pageNumber": {"1"}}, &page)
	return max(total, 0), err
}

type finding struct {
	Matrix        string    `json:"matrix"`
	Component     component `json:"component"`
	Vulnerability struct {
		Source      string           `json:"source"`
		ID          string           `json:"vulnId"`
		Title       string           `json:"title"`
		Description string           `json:"description"`
		Severity    string           `json:"severity"`
		Aliases     []map[string]any `json:"aliases"`
		V2          float64          `json:"cvssV2BaseScore"`
		V2Vector    string           `json:"cvssV2Vector"`
		V3          float64          `json:"cvssV3BaseScore"`
		V3Vector    string           `json:"cvssV3Vector"`
		V4          float64          `json:"cvssV4Score"`
		V4Vector    string           `json:"cvssV4Vector"`
	} `json:"vulnerability"`
	Analysis struct {
		State      string `json:"state"`
		Suppressed bool   `json:"isSuppressed"`
		Detail     string `json:"detail"`
	} `json:"analysis"`
}

// vulnerabilities reads what is known of the version's components, also what
// somebody decided to leave.
func (v *trackServer) vulnerabilities(ctx context.Context, uuid string) ([]findings.Finding, bool, error) {
	list, more, err := pages(ctx, v, "/finding/project/"+url.PathEscape(uuid), url.Values{"suppressed": {"true"}}, func(f *finding) string { return f.Matrix })
	if err != nil {
		return nil, false, err
	}
	out := []findings.Finding{}
	for i := range list {
		out = append(out, v.findingOf(uuid, &list[i]))
	}
	return out, more, nil
}

var severities = map[string]findings.Severity{"CRITICAL": findings.Critical, "HIGH": findings.High, "MEDIUM": findings.Medium, "LOW": findings.Low, "INFO": findings.Low}

func (v *trackServer) findingOf(scan string, f *finding) findings.Finding {
	u := &f.Vulnerability
	names := []string{u.ID}
	for _, a := range u.Aliases {
		for _, name := range []string{"cveId", "ghsaId", "osvId", "snykId", "sonatypeId", "gsdId", "vulnDbId"} {
			if s, _ := a[name].(string); s != "" {
				names = append(names, s)
			}
		}
	}
	id := u.ID
	for _, n := range names {
		if strings.HasPrefix(n, "CVE-") {
			id = n // as other tools name it
			break
		}
	}
	out := findings.Finding{Scan: scan, Kind: findings.Vulnerability, ID: id, Aliases: names, Title: u.Title, Description: u.Description, Severity: severities[u.Severity],
		Package: &findings.Package{Name: f.Component.name(), Version: f.Component.Version, Purl: f.Component.Purl},
		URL:     v.public + "/vulnerabilities/" + url.PathEscape(u.Source) + "/" + url.PathEscape(u.ID)}
	if out.Severity == "" {
		out.Severity = findings.Unknown
	}
	// The version isn't part of the key, so an update that doesn't fix it
	// isn't a new problem.
	purl, _, _ := strings.Cut(f.Component.Purl, "?")
	if at := strings.LastIndexByte(purl, '@'); at > strings.LastIndexByte(purl, '/') {
		purl = purl[:at]
	}
	if purl == "" {
		purl = f.Component.name()
	}
	out.Key = findings.Key(id, purl)
	for _, s := range []struct {
		method, vector string
		score          float64
	}{{"CVSSv4", u.V4Vector, u.V4}, {v3Method(u.V3Vector), u.V3Vector, u.V3}, {"CVSSv2", strings.Trim(u.V2Vector, "()"), u.V2}} {
		if s.score > 0 {
			out.Scores = append(out.Scores, findings.Score{Source: strings.ToLower(u.Source), Method: s.method, Score: s.score, Vector: s.vector})
		}
	}
	state := map[string]string{"NOT_AFFECTED": findings.NotAffected, "FALSE_POSITIVE": findings.FalsePositive, "RESOLVED": findings.Fixed}[f.Analysis.State]
	if state == "" && f.Analysis.Suppressed {
		state = findings.Accepted
	}
	if state != "" {
		out.Decision = &findings.Decision{State: state, Reason: f.Analysis.Detail}
	}
	return out
}

func v3Method(vector string) string {
	if strings.HasPrefix(vector, "CVSS:3.1/") {
		return "CVSSv31"
	}
	return "CVSSv3"
}
