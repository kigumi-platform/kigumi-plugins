package main

import (
	"cmp"
	"net/url"
	"slices"
	"strings"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/findings"
)

// One problem, once: tools name the same vulnerability differently, and
// several find the same one.

// told is that a tool found a problem.
type told struct {
	Source   string            `json:"source"` // the plugin
	Scan     string            `json:"scan"`   // its Scan
	Tool     string            `json:"tool"`
	Severity findings.Severity `json:"severity"`
}

// problem is one, with all that tools tell of it.
type problem struct {
	Key      string // the same in every image and entity that has it
	ID       string
	Aliases  []string
	Kind     findings.Kind
	Severity findings.Severity // the worst any tool gives it
	Package  *findings.Package
	Location *findings.Location
	Title    string // empty for a vulnerability: see the table
	URL      string // the same
	By       []told
	Decision *findings.Decision
}

// result is what a source knows of a subject.
type result struct {
	source   string
	scans    []findings.Scan
	findings []findings.Finding
}

// packageOf names a package without its version, so that an update that
// doesn't fix the problem doesn't make it a new one.
func packageOf(p *findings.Package) string {
	if p == nil {
		return ""
	}
	if p.Purl == "" {
		return strings.ToLower(p.Name)
	}
	purl, _, _ := strings.Cut(p.Purl, "#")
	purl, _, _ = strings.Cut(purl, "?")
	if at := strings.LastIndexByte(purl, '@'); at > strings.LastIndexByte(purl, '/') {
		purl = purl[:at]
	}
	if plain, err := url.PathUnescape(purl); err == nil {
		purl = plain // not every tool writes a + as %2B
	}
	return strings.ToLower(purl)
}

// better says that id a is a better name of a vulnerability than b: a CVE,
// then the oldest.
func better(a, b string) bool {
	if x, y := cveNumber(a), cveNumber(b); (x != 0) != (y != 0) {
		return x != 0
	} else if x != y {
		return x < y
	}
	return a < b
}

// join puts together what is the same problem. The worst come first.
func join(rs []result) []*problem {
	var out []*problem
	type name struct{ id, pkg string }
	at := map[name]*problem{}         // by each of its names
	purls := map[string]string{}      // of packages by their name alone, "" for several
	merged := map[*problem]*problem{} // into which one it went
	for _, r := range rs {
		for i := range r.findings {
			if p := r.findings[i].Package; p != nil && p.Purl != "" {
				full, plain := packageOf(p), strings.ToLower(p.Name)
				if was, ok := purls[plain]; ok && was != full {
					full = ""
				}
				purls[plain] = full
			}
		}
	}
	for _, r := range rs {
		tools := map[string]string{}
		for _, s := range r.scans {
			tools[s.ID] = s.Tool
		}
		for i := range r.findings {
			f := &r.findings[i]
			by := told{r.source, f.Scan, tools[f.Scan], f.Severity}
			if f.Kind != findings.Vulnerability || f.Package == nil {
				// Rules of different tools can't be compared.
				out = append(out, &problem{Key: strings.ToLower(by.Tool) + "/" + f.Key, ID: f.ID, Aliases: f.Aliases, Kind: f.Kind, Severity: f.Severity,
					Package: f.Package, Location: f.Location, Title: f.Title, URL: f.URL, By: []told{by}, Decision: f.Decision})
				continue
			}
			pkg := packageOf(f.Package)
			if full := purls[pkg]; f.Package.Purl == "" && full != "" {
				pkg = full
			}
			ids := append([]string{f.ID}, f.Aliases...)
			var p *problem
			for _, id := range ids {
				q := at[name{id, pkg}]
				if q == nil || q == p {
					continue
				}
				if p == nil {
					p = q
					continue
				}
				// What seemed to be two is one, by a name that both have.
				p.take(q)
				merged[q] = p
				for _, id := range append([]string{q.ID}, q.Aliases...) {
					at[name{id, pkg}] = p
				}
			}
			it := &problem{ID: f.ID, Aliases: slices.Clone(f.Aliases), Kind: f.Kind, Severity: f.Severity, Package: f.Package, Location: f.Location, By: []told{by}, Decision: f.Decision}
			if p == nil {
				p = it
				out = append(out, p)
			} else {
				p.take(it)
			}
			for _, id := range ids {
				at[name{id, pkg}] = p
			}
		}
	}
	out = slices.DeleteFunc(out, func(p *problem) bool { return merged[p] != nil })
	for _, p := range out {
		if p.Key != "" {
			continue
		}
		pkg := packageOf(p.Package)
		if full := purls[pkg]; p.Package.Purl == "" && full != "" {
			pkg = full
		}
		p.Key = p.ID + "|" + pkg
	}
	slices.SortFunc(out, func(a, b *problem) int {
		switch {
		case a.Severity.Worse(b.Severity):
			return -1
		case b.Severity.Worse(a.Severity):
			return 1
		}
		return cmp.Or(strings.Compare(a.ID, b.ID), strings.Compare(a.Key, b.Key))
	})
	return out
}

// take adds what q tells of the same problem.
func (p *problem) take(q *problem) {
	for _, id := range append([]string{q.ID}, q.Aliases...) {
		if id != p.ID && !slices.Contains(p.Aliases, id) {
			p.Aliases = append(p.Aliases, id)
		}
	}
	for i, id := range p.Aliases {
		if better(id, p.ID) {
			p.ID, p.Aliases[i] = id, p.ID
		}
	}
	slices.Sort(p.Aliases)
	if q.Severity.Worse(p.Severity) && q.Severity != findings.Unknown || p.Severity == findings.Unknown {
		p.Severity = q.Severity
	}
	if a, b := p.Package, q.Package; a != nil && b != nil {
		n := *a
		n.Purl, n.Version = cmp.Or(a.Purl, b.Purl), cmp.Or(a.Version, b.Version)
		n.FixedIn = slices.Clone(a.FixedIn)
		for _, v := range b.FixedIn {
			if !slices.Contains(n.FixedIn, v) {
				n.FixedIn = append(n.FixedIn, v)
			}
		}
		if n.Fix != findings.FixAvailable && b.Fix != "" { // that there is one counts most
			n.Fix = b.Fix
		}
		p.Package = &n
	}
	if p.Location == nil {
		p.Location = q.Location
	}
	if p.Decision == nil {
		p.Decision = q.Decision
	}
	for _, b := range q.By {
		if !slices.Contains(p.By, b) {
			p.By = append(p.By, b)
		}
	}
}

// marksOf are the marks of p by the lists and config of now.
func marksOf(p *problem, l *lists, c *config) (has [marks]bool) {
	if p.Kind == findings.Vulnerability {
		ids := append([]string{p.ID}, p.Aliases...)
		_, has[exploited] = l.attack(ids...)
		has[probable] = float64(l.likely(ids...)) >= *c.Levels.FixSoon.Likely
	}
	has[leaked] = p.Kind == findings.Secret
	has[severe] = slices.Contains(c.Levels.FixSoon.Severities, p.Severity)
	has[serious] = p.Severity == findings.Critical || p.Severity == findings.High
	return has
}
