package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"math/rand/v2"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/controller"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/findings"
)

// How often a project is read, and again after a failure. Tests change them.
var (
	readEvery = 15 * time.Minute
	retryMin  = 5 * time.Second
	retryMax  = 5 * time.Minute
)

const (
	// staleAfter is for how long what was read counts when the server is
	// away since.
	staleAfter = 24 * time.Hour
	// keepAsked is how long a project is read that somebody asked about and
	// no entity of the index has, such as one that is new.
	keepAsked = time.Hour
	// learnEvery is how often what the server measures is read.
	learnEvery = time.Hour
	atOnce     = 4 // projects read at once, of one server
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

// held is what is kept of a project.
type held struct {
	refs  map[string]bool // the entities that show it
	asked time.Time

	tried   bool
	data    *snapshot // nil while unknown, or when missing
	missing bool      // not there, or it can't be read
	at      time.Time // when that was so
	err     error     // of the last try, nil when it worked
	due     time.Time
	now     bool // read it without waiting until then
	digest  string
}

// sonarServer is one SonarQube and the projects that entities use.
type sonarServer struct {
	id, title  string
	public     string // the address people open
	client     *client
	secret     string // the file with its webhook's secret, "" for none
	withIssues bool
	now        func() time.Time
	// read is told of a project that was tried: whether that worked, and
	// whether it changed.
	read func(v *sonarServer, key string, ok, changed bool)
	loop *controller.Controller

	mu       sync.Mutex
	projects map[string]*held
	metrics  map[string]metric
	standard bool
	learned  time.Time
	lastErr  error // of the last call, nil when it worked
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

func (v *sonarServer) run(ctx context.Context) { v.loop.Run(ctx) }

func (v *sonarServer) start() {
	v.loop = controller.New("projects", v.reconcile, controller.Options{Workers: atOnce, BaseBackoff: retryMin, MaxBackoff: retryMax})
}

// use says that the entity ref shows the project.
func (v *sonarServer) use(key, ref string) {
	v.mu.Lock()
	h := v.projects[key]
	fresh := h == nil
	if fresh {
		h = &held{refs: map[string]bool{}}
		v.projects[key] = h
	}
	h.refs[ref] = true
	v.mu.Unlock()
	if fresh {
		v.loop.Enqueue(key)
	}
}

func (v *sonarServer) unuse(key, ref string) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if h := v.projects[key]; h != nil {
		delete(h.refs, ref)
	}
}

func (v *sonarServer) usedBy(key string) []string {
	v.mu.Lock()
	defer v.mu.Unlock()
	var out []string
	if h := v.projects[key]; h != nil {
		for ref := range h.refs {
			out = append(out, ref)
		}
	}
	slices.Sort(out)
	return out
}

// again reads the project at once, when one of its entities is known.
func (v *sonarServer) again(key string) {
	v.mu.Lock()
	h := v.projects[key]
	if h != nil {
		h.now = true
	}
	v.mu.Unlock()
	if h != nil {
		v.loop.Enqueue(key)
	}
}

// look is what is held of the project. It is read when it wasn't yet.
func (v *sonarServer) look(key string) held {
	v.mu.Lock()
	h := v.projects[key]
	fresh := h == nil
	if fresh {
		h = &held{refs: map[string]bool{}}
		v.projects[key] = h
	}
	h.asked = v.now()
	out := *h
	v.mu.Unlock()
	if fresh {
		v.loop.Enqueue(key)
	}
	if !out.at.IsZero() && v.now().Sub(out.at) > staleAfter {
		out.data, out.missing = nil, false
	}
	return out
}

func (v *sonarServer) reconcile(ctx context.Context, key string) (controller.Result, error) {
	now := v.now()
	v.mu.Lock()
	h := v.projects[key]
	switch {
	case h == nil:
		v.mu.Unlock()
		return controller.Result{}, nil
	case len(h.refs) == 0 && now.Sub(h.asked) > keepAsked:
		delete(v.projects, key)
		v.mu.Unlock()
		return controller.Result{}, nil
	case !h.now && now.Before(h.due): // an earlier round's turn
		v.mu.Unlock()
		return controller.Result{}, nil
	}
	h.now = false
	v.mu.Unlock()

	data, err := v.fetch(ctx, key)
	if ctx.Err() != nil {
		return controller.Result{}, ctx.Err()
	}
	// Not all at the same moment.
	wait := readEvery - time.Duration(rand.Int64N(int64(readEvery/10)+1))
	v.mu.Lock()
	h.tried, h.err, v.lastErr = true, err, err
	changed := false
	if err != nil {
		h.due = time.Time{} // the next try is not too early
	} else {
		b, _ := json.Marshal(data)
		sum := sha256.Sum256(b)
		digest := hex.EncodeToString(sum[:12])
		changed = h.digest != "" && h.digest != digest
		h.data, h.missing, h.at, h.digest = data, data == nil, v.now(), digest
		h.due = now.Add(wait * 9 / 10)
	}
	v.mu.Unlock()
	v.read(v, key, err == nil, changed)
	return controller.Result{RequeueAfter: wait}, err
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
		if statusOf(err) == http.StatusNotFound { // a measure is gone, after an upgrade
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
