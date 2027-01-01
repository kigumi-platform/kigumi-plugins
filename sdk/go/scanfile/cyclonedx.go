package scanfile

import (
	"cmp"
	"encoding/json"
	"net/url"
	"slices"
	"strings"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/findings"
)

type component struct {
	Ref        string      `json:"bom-ref"`
	Group      string      `json:"group"`
	Name       string      `json:"name"`
	Version    string      `json:"version"`
	Purl       string      `json:"purl"`
	Components []component `json:"components"`
}

type tool struct {
	Name    string `json:"name"`
	Version string `json:"version"`
}

type rating struct {
	Source struct {
		Name string `json:"name"`
	} `json:"source"`
	Score    *float64 `json:"score"`
	Severity string   `json:"severity"`
	Method   string   `json:"method"`
	Vector   string   `json:"vector"`
}

type cdxVulnerability struct {
	ID     string `json:"id"`
	Source struct {
		Name string `json:"name"`
		URL  string `json:"url"`
	} `json:"source"`
	References []struct {
		ID string `json:"id"`
	} `json:"references"`
	Ratings        []rating `json:"ratings"`
	Description    string   `json:"description"`
	Recommendation string   `json:"recommendation"`
	Advisories     []struct {
		URL string `json:"url"`
	} `json:"advisories"`
	Analysis *struct {
		State  string `json:"state"`
		Detail string `json:"detail"`
	} `json:"analysis"`
	Affects []struct {
		Ref      string `json:"ref"`
		Versions []struct {
			Version string `json:"version"`
			Range   string `json:"range"`
			Status  string `json:"status"`
		} `json:"versions"`
	} `json:"affects"`
}

func readCycloneDX(b []byte, version string) (*File, error) {
	if !slices.Contains([]string{"1.4", "1.5", "1.6", "1.7"}, version) {
		return nil, ErrFormat
	}
	var in struct {
		Metadata struct {
			Timestamp string          `json:"timestamp"`
			Tools     json.RawMessage `json:"tools"`
			Component *component      `json:"component"`
		} `json:"metadata"`
		Components      []component         `json:"components"`
		Vulnerabilities *[]cdxVulnerability `json:"vulnerabilities"`
	}
	if json.Unmarshal(b, &in) != nil {
		return nil, ErrFormat
	}
	if in.Vulnerabilities == nil {
		return nil, ErrNoScan
	}
	t := cdxTool(in.Metadata.Tools)
	if t.Name == "" {
		return nil, ErrNoTool
	}
	f := &File{Format: "CycloneDX-" + version}
	if c := in.Metadata.Component; c != nil {
		// Trivy names the image by its digest.
		if p, err := url.PathUnescape(c.Purl); err == nil && strings.HasPrefix(p, "pkg:oci/") {
			f.Subjects = digestRE.FindAllString(p, 1)
		}
	}
	parts, n := map[string]*component{}, 0
	var walk func(cs []component, depth int) error
	walk = func(cs []component, depth int) error {
		if depth > maxNested {
			return ErrFormat
		}
		for i := range cs {
			if n++; n > maxParts {
				return ErrTooLarge
			}
			if cs[i].Ref != "" {
				parts[cs[i].Ref] = &cs[i]
			}
			if err := walk(cs[i].Components, depth+1); err != nil {
				return err
			}
		}
		return nil
	}
	if err := walk(in.Components, 1); err != nil {
		return nil, err
	}
	s := Scan{Tool: t.Name, Version: t.Version, Kinds: []findings.Kind{findings.Vulnerability}, At: date(in.Metadata.Timestamp)}
	for i := range *in.Vulnerabilities {
		v := &(*in.Vulnerabilities)[i]
		for j, a := range v.Affects {
			if len(s.Findings) == maxRead {
				return nil, ErrTooLarge
			}
			s.Findings = append(s.Findings, v.finding(parts[a.Ref], j))
		}
		if len(v.Affects) == 0 {
			if len(s.Findings) == maxRead {
				return nil, ErrTooLarge
			}
			s.Findings = append(s.Findings, v.finding(nil, -1))
		}
	}
	f.Scans = []Scan{s}
	return f, nil
}

// cdxTool is the tool that made the file, in either form: a list, or since
// 1.5 components.
func cdxTool(raw json.RawMessage) tool {
	var list []tool
	if json.Unmarshal(raw, &list) != nil {
		var in struct {
			Components []tool `json:"components"`
		}
		json.Unmarshal(raw, &in)
		list = in.Components
	}
	for _, t := range list {
		if t.Name = strings.TrimSpace(t.Name); t.Name != "" {
			t.Version = strings.TrimPrefix(strings.TrimSpace(t.Version), "v")
			return t
		}
	}
	return tool{}
}

// finding is v in one of the packages it affects, affects[at], which is part
// when the file lists it.
func (v *cdxVulnerability) finding(part *component, at int) findings.Finding {
	f := findings.Finding{
		Kind: findings.Vulnerability, ID: strings.TrimSpace(v.ID), Description: v.Description,
		Severity: v.severity(), Scores: v.scores(),
	}
	name(&f, v.others()...)
	if strings.HasPrefix(f.ID, "CVE-") {
		f.URL = "https://nvd.nist.gov/vuln/detail/" + f.ID
	} else if strings.HasPrefix(f.ID, "GHSA-") {
		f.URL = "https://github.com/advisories/" + f.ID
	} else if len(v.Advisories) > 0 {
		f.URL = v.Advisories[0].URL
	}
	if at >= 0 {
		a := v.Affects[at]
		p := &findings.Package{}
		if part != nil {
			p.Name, p.Version, p.Purl = part.Name, part.Version, part.Purl
			if part.Group != "" {
				p.Name = part.Group + "/" + part.Name
			}
		} else if strings.HasPrefix(a.Ref, "pkg:") {
			p.Purl = a.Ref
			p.Name, p.Version = fromPurl(a.Ref)
		}
		for _, x := range a.Versions {
			if x.Status == "affected" && p.Version == "" {
				p.Version = x.Version
			}
			if x.Status == "unaffected" {
				if fixed := fixedIn(cmp.Or(x.Range, x.Version)); fixed != "" {
					p.FixedIn = append(p.FixedIn, fixed)
				}
			}
		}
		if len(p.FixedIn) == 0 {
			p.FixedIn = recommended(v.Recommendation, p.Name)
		}
		if p.Name != "" {
			f.Package = p
		}
	}
	f.Title = f.ID
	if t := firstSentence(v.Description); t != "" {
		f.Title = t
	}
	if v.Analysis != nil {
		state := map[string]string{
			"resolved": findings.Fixed, "resolved_with_pedigree": findings.Fixed,
			"false_positive": findings.FalsePositive, "not_affected": findings.NotAffected,
		}[v.Analysis.State]
		if state != "" {
			f.Decision = &findings.Decision{State: state, Reason: v.Analysis.Detail}
		}
	}
	return f
}

// others are the vulnerability's other public ids: those it names, or the
// one that its links lead to. With links to several, it can't be told which
// is the same and which only has to do with it.
func (v *cdxVulnerability) others() []string {
	var out []string
	for _, r := range v.References {
		if r.ID != "" && r.ID != v.ID && !slices.Contains(out, r.ID) {
			out = append(out, r.ID)
		}
	}
	for _, site := range []string{"https://nvd.nist.gov/vuln/detail/", "https://github.com/advisories/"} {
		var ids []string
		for _, a := range v.Advisories {
			if id, ok := strings.CutPrefix(a.URL, site); ok && publicRE.FindString(id) == id && !slices.Contains(ids, id) {
				ids = append(ids, id)
			}
		}
		if len(ids) == 1 && ids[0] != v.ID && !slices.Contains(out, ids[0]) {
			out = append(out, ids[0])
		}
	}
	return out
}

// severity is the tool's own rating. Trivy lists everyone's without telling
// which it takes: the one of the source it found the vulnerability in, or
// else NVD's, or else Red Hat's.
func (v *cdxVulnerability) severity() findings.Severity {
	of := func(match func(r *rating) bool) findings.Severity {
		worst := findings.Unknown
		for i := range v.Ratings {
			if r := &v.Ratings[i]; match(r) {
				if s := severityOf(r.Severity); s != findings.Unknown && (worst == findings.Unknown || s.Worse(worst)) {
					worst = s
				}
			}
		}
		return worst
	}
	for _, who := range []string{"", v.Source.Name, "nvd", "redhat"} {
		if s := of(func(r *rating) bool { return r.Source.Name == who }); s != findings.Unknown {
			return s
		}
	}
	return of(func(*rating) bool { return true })
}

// severityOf reads the words tools use. none is Grype's for what Debian
// calls negligible.
func severityOf(s string) findings.Severity {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "critical", "blocker":
		return findings.Critical
	case "high", "important":
		return findings.High
	case "medium", "moderate":
		return findings.Medium
	case "low", "info", "none", "negligible", "minor":
		return findings.Low
	}
	return findings.Unknown
}

func (v *cdxVulnerability) scores() []findings.Score {
	var out []findings.Score
	for _, r := range v.Ratings {
		if r.Score == nil {
			continue
		}
		method := r.Method
		switch {
		case strings.HasPrefix(r.Vector, "CVSS:4."):
			method = "CVSSv4" // Grype calls it other
		case strings.HasPrefix(r.Vector, "CVSS:3.1"):
			method = "CVSSv31"
		case strings.HasPrefix(r.Vector, "CVSS:3."):
			method = "CVSSv3"
		}
		if !slices.Contains([]string{"CVSSv2", "CVSSv3", "CVSSv31", "CVSSv4"}, method) {
			continue // such as EPSS, or whether it is in CISA's list
		}
		out = append(out, findings.Score{Source: r.Source.Name, Method: method, Score: *r.Score, Vector: r.Vector})
	}
	return out
}

// fixedIn is the version a range of unaffected ones starts at:
// vers:deb/>=2.6.2.
func fixedIn(r string) string {
	if v, ok := strings.CutPrefix(r, "vers:"); ok {
		_, r, _ = strings.Cut(v, "/")
		v, ok := strings.CutPrefix(r, ">=")
		if !ok || strings.Contains(v, "|") {
			return ""
		}
		r = v
	}
	if u, err := url.PathUnescape(r); err == nil {
		r = u
	}
	return r
}

// recommended are the versions Trivy's advice has for a package: "Upgrade a
// to version 1.2, 2.0; Upgrade b to version 3".
func recommended(advice, pkg string) []string {
	for _, one := range strings.Split(advice, "; ") {
		if v, ok := strings.CutPrefix(one, "Upgrade "+pkg+" to version "); ok && pkg != "" {
			return strings.Split(v, ", ")
		}
	}
	return nil
}

// fromPurl is the name and version in a package URL.
func fromPurl(p string) (name, version string) {
	p, _, _ = strings.Cut(strings.TrimPrefix(p, "pkg:"), "?")
	p, _, _ = strings.Cut(p, "#")
	typ, p, _ := strings.Cut(p, "/")
	if at := strings.LastIndexByte(p, '@'); at > 0 {
		p, version = p[:at], p[at+1:]
	}
	switch typ {
	case "deb", "rpm", "apk", "alpm":
		p = p[strings.LastIndexByte(p, '/')+1:] // the system isn't part of the name
	}
	if u, err := url.PathUnescape(p); err == nil {
		p = u
	}
	if u, err := url.PathUnescape(version); err == nil {
		version = u
	}
	return p, version
}
