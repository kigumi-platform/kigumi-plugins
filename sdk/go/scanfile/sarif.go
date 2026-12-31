package scanfile

import (
	"cmp"
	"encoding/json"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/findings"
)

// What of SARIF is read. Snippets and the like aren't here on purpose: what
// isn't decoded can't leak.
type text struct {
	Text string `json:"text"`
}

type sarifRule struct {
	ID               string `json:"id"`
	Name             string `json:"name"`
	ShortDescription text   `json:"shortDescription"`
	FullDescription  text   `json:"fullDescription"`
	Help             text   `json:"help"`
	HelpURI          string `json:"helpUri"`
	Default          struct {
		Level string `json:"level"`
	} `json:"defaultConfiguration"`
	Properties struct {
		Tags             []string        `json:"tags"`
		SecuritySeverity json.RawMessage `json:"security-severity"` // text, though some write a number
		Purls            []string        `json:"purls"`             // Grype's
	} `json:"properties"`
}

type sarifTool struct {
	Name            string      `json:"name"`
	Version         string      `json:"version"`
	SemanticVersion string      `json:"semanticVersion"`
	Rules           []sarifRule `json:"rules"`
}

type sarifResult struct {
	RuleID    string `json:"ruleId"`
	RuleIndex *int   `json:"ruleIndex"`
	Rule      struct {
		ID        string `json:"id"`
		Index     *int   `json:"index"`
		Component struct {
			Index *int `json:"index"`
		} `json:"toolComponent"`
	} `json:"rule"`
	Kind      string `json:"kind"`
	Level     string `json:"level"`
	Baseline  string `json:"baselineState"`
	Message   text   `json:"message"`
	Locations []struct {
		Physical struct {
			Artifact struct {
				URI string `json:"uri"`
			} `json:"artifactLocation"`
			Region struct {
				StartLine int `json:"startLine"`
			} `json:"region"`
		} `json:"physicalLocation"`
	} `json:"locations"`
	Fingerprints map[string]string `json:"fingerprints"`
	Partial      map[string]string `json:"partialFingerprints"`
	Suppressions []struct {
		Kind          string `json:"kind"`
		Status        string `json:"status"`
		Justification string `json:"justification"`
	} `json:"suppressions"`
}

type sarifRun struct {
	Tool struct {
		Driver     sarifTool   `json:"driver"`
		Extensions []sarifTool `json:"extensions"`
	} `json:"tool"`
	Invocations []struct {
		End string `json:"endTimeUtc"`
	} `json:"invocations"`
	Results    []sarifResult `json:"results"`
	Properties struct {
		RepoDigests []string `json:"repoDigests"` // Trivy's
	} `json:"properties"`
}

func readSARIF(b []byte) (*File, error) {
	var in struct {
		Runs []sarifRun `json:"runs"`
	}
	if json.Unmarshal(b, &in) != nil {
		return nil, ErrFormat
	}
	f := &File{Format: "SARIF-2.1.0"}
	n := 0
	for i := range in.Runs {
		r := &in.Runs[i]
		if r.Tool.Driver.Name = strings.TrimSpace(r.Tool.Driver.Name); r.Tool.Driver.Name == "" {
			return nil, ErrNoTool
		}
		if n += len(r.Results); n > maxRead {
			return nil, ErrTooLarge
		}
		for _, d := range r.Properties.RepoDigests {
			for _, d := range digestRE.FindAllString(d, 1) {
				if !slices.Contains(f.Subjects, d) {
					f.Subjects = append(f.Subjects, d)
				}
			}
		}
		s := r.scan()
		// A tool can write a run for each language: one scan to people.
		if j := slices.IndexFunc(f.Scans, func(o Scan) bool { return o.Tool == s.Tool }); j >= 0 {
			o := &f.Scans[j]
			o.Findings, o.LeftOut = append(o.Findings, s.Findings...), o.LeftOut+s.LeftOut
			o.Kinds = append(o.Kinds, s.Kinds...)
			slices.Sort(o.Kinds)
			o.Kinds = slices.Compact(o.Kinds)
			if s.At.After(o.At) {
				o.At = s.At
			}
			continue
		}
		f.Scans = append(f.Scans, s)
	}
	if len(f.Scans) == 0 {
		return nil, ErrNoScan
	}
	for i := range f.Scans {
		number(f.Scans[i].Findings)
	}
	return f, nil
}

// number tells findings with one key apart: the same rule twice in a line.
func number(fs []findings.Finding) {
	seen := map[string]int{}
	for i := range fs {
		k := fs[i].Key
		if seen[k]++; seen[k] > 1 {
			fs[i].Key = findings.Key(k, strconv.Itoa(seen[k]))
		}
	}
}

// Tools whose results are all of one kind, by the words in their names.
var toolKinds = []struct {
	kind  findings.Kind
	names []string
}{
	{findings.Secret, []string{"gitleaks", "trufflehog", "detect-secrets", "ggshield", "gitguardian"}},
	{findings.Vulnerability, []string{"grype", "osv-scanner", "govulncheck", "dependency-check"}},
	{findings.Configuration, []string{"checkov", "kics", "tfsec", "terrascan", "hadolint", "kube-linter", "kubesec", "dockle"}},
	{findings.Code, []string{"gosec", "semgrep", "opengrep", "bandit", "brakeman", "codeql", "bearer", "njsscan", "snyk code", "find security bugs"}},
}

// kindOf is what a tool finds, "" for one that isn't known or finds several
// kinds, such as Trivy.
func kindOf(tool string) findings.Kind {
	tool = strings.ToLower(tool)
	for _, k := range toolKinds {
		if slices.ContainsFunc(k.names, func(n string) bool { return strings.Contains(tool, n) }) {
			return k.kind
		}
	}
	return ""
}

func (r *sarifRun) scan() Scan {
	d := r.Tool.Driver
	s := Scan{Tool: d.Name, Version: strings.TrimPrefix(cmp.Or(d.SemanticVersion, d.Version), "v")}
	for _, i := range r.Invocations {
		if t := date(i.End); t.After(s.At) {
			s.At = t
		}
	}
	usual := kindOf(d.Name)
	if usual != "" {
		s.Kinds = append(s.Kinds, usual)
	}
	for i := range r.Results {
		res := &r.Results[i]
		if res.Kind != "" && res.Kind != "fail" && res.Kind != "open" && res.Kind != "review" || res.Baseline == "absent" || res.Level == "none" {
			continue // looked at and fine, or gone
		}
		f, ok := r.finding(res, usual)
		if !ok {
			s.LeftOut++
			continue
		}
		if !slices.Contains(s.Kinds, f.Kind) {
			s.Kinds = append(s.Kinds, f.Kind)
		}
		s.Findings = append(s.Findings, f)
	}
	slices.Sort(s.Kinds)
	return s
}

// rule is the rule a result is of, an empty one when the file doesn't
// describe it.
func (r *sarifRun) rule(res *sarifResult) *sarifRule {
	rules := r.Tool.Driver.Rules
	if x := res.Rule.Component.Index; x != nil && *x >= 0 && *x < len(r.Tool.Extensions) {
		rules = r.Tool.Extensions[*x].Rules
	}
	id := cmp.Or(res.RuleID, res.Rule.ID)
	for _, at := range []*int{res.RuleIndex, res.Rule.Index} {
		// A rule's id can have more to it than the rule: CA1000/1.
		if at != nil && *at >= 0 && *at < len(rules) && (id == "" || rules[*at].ID == id || strings.HasPrefix(id, rules[*at].ID+"/")) {
			return &rules[*at]
		}
	}
	for _, list := range append([]sarifTool{r.Tool.Driver}, r.Tool.Extensions...) {
		for i := range list.Rules {
			if list.Rules[i].ID == id {
				return &list.Rules[i]
			}
		}
	}
	return &sarifRule{ID: id}
}

func (ru *sarifRule) tagged(words ...string) bool {
	return slices.ContainsFunc(ru.Properties.Tags, func(t string) bool {
		t = strings.ToLower(t)
		return slices.ContainsFunc(words, func(w string) bool { return t == w || strings.HasPrefix(t, w+"-") || strings.HasPrefix(t, w+":") })
	})
}

// finding is a result as a finding. It is false for one that isn't about
// security, such as a linter's.
func (r *sarifRun) finding(res *sarifResult, usual findings.Kind) (findings.Finding, bool) {
	ru := r.rule(res)
	id := cmp.Or(res.RuleID, res.Rule.ID, ru.ID)
	f := findings.Finding{ID: id, URL: ru.HelpURI}
	public := publicRE.FindString(id)
	lower := strings.ToLower(id)
	switch {
	case public != "" || ru.tagged("vulnerability") || len(ru.Properties.Purls) > 0:
		f.Kind = findings.Vulnerability
	case usual == findings.Secret || ru.tagged("secret", "secrets") || ru.tagged("cwe-798") || ru.tagged("external/cwe/cwe-798") ||
		strings.Contains(lower, "hardcoded-secret") || strings.Contains(lower, ".secrets."):
		f.Kind = findings.Secret
	case usual == findings.Configuration || ru.tagged("misconfiguration", "iac"):
		f.Kind = findings.Configuration
	case usual == findings.Code || usual == findings.Vulnerability || len(ru.Properties.SecuritySeverity) > 0 ||
		ru.tagged("security", "cwe", "owasp") || slices.ContainsFunc(ru.Properties.Tags, func(t string) bool { return strings.HasPrefix(t, "external/cwe") }):
		f.Kind = findings.Code
	default:
		return f, false
	}
	f.Severity = res.severity(ru)
	if len(res.Locations) > 0 {
		p := res.Locations[0].Physical
		if at := filePath(p.Artifact.URI); at != "" {
			f.Location = &findings.Location{Path: at, Line: p.Region.StartLine}
		}
	}
	// The rule's text says what the problem is. A result's message can
	// quote the code, so it is only read when there is nothing else. For a
	// secret, only the rule's short text is: Trivy has the line with the
	// secret in the long one.
	short, full := strings.TrimSpace(ru.ShortDescription.Text), strings.TrimSpace(ru.FullDescription.Text)
	if strings.HasPrefix(short, "Semgrep Finding: ") || public != "" && strings.HasPrefix(short, public) {
		short = "" // only the id again, as Grype has it too
	}
	switch {
	case f.Kind == findings.Secret:
		full = ""
	case short == "" && full == "":
		full = res.Message.Text
	}
	f.Title, f.Description = cmp.Or(strings.TrimSuffix(short, "."), firstSentence(full), id), full
	if f.Kind == findings.Vulnerability {
		r.vulnerability(&f, res, ru, public)
	}
	for _, s := range res.Suppressions {
		if s.Status == "" || s.Status == "accepted" {
			f.Decision = &findings.Decision{State: findings.Accepted, Reason: s.Justification}
			if f.Kind == findings.Secret {
				f.Decision.Reason = "" // may name it
			}
			break
		}
	}
	f.Key = res.key(&f)
	return f, true
}

// vulnerability fills in the package. SARIF has no place for one, so the
// tools write it as text: "Package: apt", "Fixed Version: 2.6.2".
func (r *sarifRun) vulnerability(f *findings.Finding, res *sarifResult, ru *sarifRule, public string) {
	if public != "" {
		f.ID = public
	}
	f.Location = nil // the image itself, or a file that lists packages
	p := &findings.Package{}
	for _, t := range []string{res.Message.Text, ru.Help.Text} {
		for line := range strings.Lines(t) {
			label, v, ok := strings.Cut(strings.TrimSpace(line), ": ")
			if v = strings.TrimSpace(v); !ok || v == "" {
				continue
			}
			switch label {
			case "Package":
				p.Name = cmp.Or(p.Name, v)
			case "Installed Version", "Version":
				p.Version = cmp.Or(p.Version, v)
			case "Fixed Version", "Fix Version":
				if len(p.FixedIn) == 0 {
					for _, x := range strings.Split(v, ",") {
						p.FixedIn = append(p.FixedIn, strings.TrimSpace(x))
					}
				}
			}
		}
	}
	// A rule can be of several packages; its purls then don't tell which.
	if len(ru.Properties.Purls) == 1 {
		p.Purl = ru.Properties.Purls[0]
		n, v := fromPurl(p.Purl)
		p.Name, p.Version = cmp.Or(p.Name, n), cmp.Or(p.Version, v)
	}
	if p.Name != "" {
		f.Package = p
	}
}

// severity is the rule's score as GitHub reads it, or its word, or how
// serious the tool takes the result.
func (res *sarifResult) severity(ru *sarifRule) findings.Severity {
	if x, err := strconv.ParseFloat(strings.Trim(string(ru.Properties.SecuritySeverity), `"`), 64); err == nil && x > 0 {
		return findings.Scored(x)
	}
	for _, t := range ru.Properties.Tags {
		if s := severityOf(t); s != findings.Unknown || strings.EqualFold(t, "unknown") {
			return s
		}
	}
	switch cmp.Or(res.Level, ru.Default.Level) {
	case "error":
		return findings.High
	case "warning":
		return findings.Medium
	case "note":
		return findings.Low
	}
	return findings.Unknown
}

// key stays the same when the code around a finding moves, when the tool
// has a fingerprint for that.
func (res *sarifResult) key(f *findings.Finding) string {
	parts := []string{string(f.Kind), f.ID}
	if f.Package != nil {
		purl, _, _ := strings.Cut(f.Package.Purl, "?")
		if at := strings.LastIndexByte(purl, '@'); at > strings.LastIndexByte(purl, '/') {
			purl = purl[:at]
		}
		return findings.Key(append(parts, cmp.Or(purl, f.Package.Name))...)
	}
	if f.Location != nil {
		parts = append(parts, f.Location.Path)
	}
	for _, prints := range []map[string]string{res.Fingerprints, res.Partial} {
		for _, name := range []string{"primaryLocationLineHash", "matchBasedId/v1"} {
			// Semgrep without an account writes "requires login".
			if v := prints[name]; v != "" && !strings.Contains(v, " ") {
				return findings.Key(append(parts, v)...)
			}
		}
	}
	if f.Location != nil {
		parts = append(parts, strconv.Itoa(f.Location.Line))
	}
	return findings.Key(parts...)
}

// filePath is where a file is, from the root of what was scanned.
func filePath(uri string) string {
	uri = strings.TrimPrefix(uri, "file://")
	if u, err := url.PathUnescape(uri); err == nil {
		uri = u
	}
	return findings.Path(uri)
}
