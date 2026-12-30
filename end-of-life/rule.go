package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strings"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/glob"
	catalogspec "kigumi.sadman.xyz/kigumi/spec/catalog"
)

// The company's own say on software: SoftwareSupport entities.

const supportKind = "softwaresupport.endoflife.kigumi"

// The limits of the kind, as its schema states them.
const (
	maxVersions = 100
	maxPatterns = 50
	maxPattern  = 300
	maxReason   = 500
	maxTitle    = 80
	maxVersion  = 60
)

var versionRE = regexp.MustCompile(`^[0-9A-Za-z][0-9A-Za-z._+-]{0,59}$`)

// entity is an entity as catalog.v1 answers it: what the plugin reads of it.
type entity struct {
	APIVersion string `json:"apiVersion"`
	Kind       string `json:"kind"`
	Metadata   struct {
		Name      string `json:"name"`
		Namespace string `json:"namespace"`
	} `json:"metadata"`
	Spec json.RawMessage `json:"spec"`
}

func readEntity(b json.RawMessage) (*entity, error) {
	e := &entity{}
	if err := json.Unmarshal(b, e); err != nil {
		return nil, err
	}
	if e.Metadata.Name == "" || e.Metadata.Namespace == "" {
		return nil, errors.New("an entity without a name or namespace")
	}
	return e, nil
}

func (e *entity) kindRef() string { return catalogspec.KindRefOf(e.APIVersion, e.Kind) }

func (e *entity) ref() string {
	return e.kindRef() + ":" + e.Metadata.Namespace + "/" + e.Metadata.Name
}

// supportRule is a SoftwareSupport.
type supportRule struct {
	Owner    string        `json:"owner"`
	Software string        `json:"software"`
	Title    string        `json:"title"`
	Category string        `json:"category"`
	Match    matchRule     `json:"match"`
	Versions []versionRule `json:"versions"`
	Counts   *bool         `json:"counts"`
	Reason   string        `json:"reason"`

	ref string
}

type matchRule struct {
	Packages []string `json:"packages"`
	Images   []string `json:"images"`
}

// versionRule is until when the company supports a version.
type versionRule struct {
	Version        string `json:"version"`
	SupportedUntil string `json:"supportedUntil"`
	Reason         string `json:"reason"`
	Link           string `json:"link"`
	ReplacedBy     string `json:"replacedBy"`
}

// version is the rule for a version, the most exact one.
func (r *supportRule) version(v string) *versionRule {
	if r == nil {
		return nil
	}
	parts := versionParts(v)
	var best *versionRule
	most := 0
	for i := range r.Versions {
		if n := covers(versionParts(r.Versions[i].Version), parts); n > most {
			best, most = &r.Versions[i], n
		}
	}
	return best
}

// leftOut says whether the company has the software not count.
func (r *supportRule) leftOut() bool { return r != nil && r.Counts != nil && !*r.Counts }

func (m *matchRule) hasPackage(base string) bool {
	return base != "" && slices.ContainsFunc(m.Packages, func(p string) bool { return glob.Match(purlPattern(p), base) })
}

func (m *matchRule) hasImage(name string) bool {
	return name != "" && slices.ContainsFunc(m.Images, func(p string) bool { return glob.Match(strings.ToLower(p), name) })
}

func purlPattern(p string) string {
	if d, err := url.PathUnescape(p); err == nil {
		p = d
	}
	return strings.ToLower(p)
}

// finding is something wrong with a rule.
type finding struct {
	field, msg string
	warning    bool
}

// readRule reads a SoftwareSupport by itself. With an error among what it
// found, the rule isn't applied.
func readRule(e *entity, c *config) (*supportRule, []finding) {
	r := &supportRule{ref: e.ref()}
	dec := json.NewDecoder(bytes.NewReader(e.Spec))
	dec.DisallowUnknownFields()
	if err := dec.Decode(r); err != nil {
		return nil, []finding{{field: "spec", msg: strings.TrimPrefix(err.Error(), "json: ")}}
	}
	var out []finding
	bad := func(field, format string, args ...any) {
		out = append(out, finding{field: field, msg: fmt.Sprintf(format, args...)})
	}
	if !slices.Contains(c.GlobalNamespaces, e.Metadata.Namespace) {
		bad("metadata.namespace", "a SoftwareSupport is for the whole company, so it must be in one of the plugin's globalNamespaces")
	}
	if !softwareRE.MatchString(r.Software) {
		bad("spec.software", "a short name in lower case, such as php or ledger-engine")
	}
	if r.Category != "" && !slices.Contains(categories, r.Category) {
		bad("spec.category", "one of %s", strings.Join(categories, ", "))
	}
	if r.leftOut() && r.Reason == "" {
		bad("spec.reason", "say why it doesn't count")
	}
	if len(r.Versions) == 0 && !r.leftOut() && len(r.Match.Packages)+len(r.Match.Images) == 0 {
		bad("spec", "add versions, a match, or counts: false")
	}
	if len(r.Versions) > maxVersions {
		bad("spec.versions", "at most %d", maxVersions)
	}
	for i, p := range r.Match.Packages {
		// *, or a type alone, would claim everything there is.
		if t, rest, ok := strings.Cut(strings.TrimPrefix(p, "pkg:"), "/"); !strings.HasPrefix(p, "pkg:") || !ok || strings.Contains(t, "*") || strings.Trim(rest, "*/") == "" || strings.ContainsAny(p, "?#") {
			bad(fmt.Sprintf("spec.match.packages[%d]", i), "a package URL without a version, such as pkg:maven/com.example/*")
		}
	}
	for i, p := range r.Match.Images {
		if host, rest, ok := strings.Cut(p, "/"); !ok || strings.Contains(host, "*") || strings.Trim(rest, "*/") == "" || strings.ContainsAny(rest, ":@") {
			bad(fmt.Sprintf("spec.match.images[%d]", i), "an image with its registry and without a tag, such as ghcr.io/example/ledger")
		}
	}
	seen := map[string]int{}
	for i, v := range r.Versions {
		at := fmt.Sprintf("spec.versions[%d]", i)
		key := strings.Join(versionParts(v.Version), ".")
		if !versionRE.MatchString(v.Version) || key == "" {
			bad(at+".version", "a version, such as 7 or 7.4")
		} else if j, twice := seen[key]; twice {
			bad(at+".version", "%s is already in versions[%d]", v.Version, j)
		} else {
			seen[key] = i
		}
		if !isDay(v.SupportedUntil) {
			bad(at+".supportedUntil", "a day, such as 2026-12-31")
		}
		if strings.TrimSpace(v.Reason) == "" {
			bad(at+".reason", "say why, for whoever has to act on it")
		}
		if v.Link != "" && webURL(v.Link) == "" {
			bad(at+".link", "an https address")
		}
		if v.ReplacedBy != "" && !versionRE.MatchString(v.ReplacedBy) {
			bad(at+".replacedBy", "a version, such as 8.4")
		}
	}
	return r, out
}

// rules are the company's SoftwareSupports, those that apply by software.
type rules struct {
	by       map[string]*supportRule
	inOrder  []*supportRule       // by software, so that what matches first is the same each time
	findings map[string][]finding // by ref
}

// compile reads the SoftwareSupports in ents and checks them against each
// other and the dates.
func compile(ents []*entity, c *config, d *dates) *rules {
	rs := &rules{by: map[string]*supportRule{}, findings: map[string][]finding{}}
	ents = slices.Clone(ents)
	slices.SortFunc(ents, func(a, b *entity) int { return strings.Compare(a.ref(), b.ref()) })
	first := map[string]string{}
	for _, e := range ents {
		r, fs := readRule(e, c)
		ok := !slices.ContainsFunc(fs, func(f finding) bool { return !f.warning })
		if r != nil && softwareRE.MatchString(r.Software) {
			p := d.byName[r.Software]
			if p != nil {
				r.Software = p.Name // an alias is the same software
			}
			if other := first[r.Software]; other != "" && ok {
				fs = append(fs, finding{field: "spec.software", msg: fmt.Sprintf("%s already has the dates of %s; put all its versions in one", other, r.Software)})
				ok = false
			}
			if ok {
				first[r.Software] = r.ref
				fs = append(fs, r.against(p, d)...)
			}
		}
		if ok && r != nil {
			rs.by[r.Software] = r
			rs.inOrder = append(rs.inOrder, r)
		}
		if len(fs) > 0 {
			rs.findings[e.ref()] = fs
		}
	}
	slices.SortFunc(rs.inOrder, func(a, b *supportRule) int { return strings.Compare(a.Software, b.Software) })
	return rs
}

// against warns of what the public dates make look like a mistake.
func (r *supportRule) against(p *product, d *dates) (out []finding) {
	if len(d.Products) == 0 {
		return nil // none are loaded, so nothing can be said
	}
	warn := func(field, format string, args ...any) {
		out = append(out, finding{field: field, msg: fmt.Sprintf(format, args...), warning: true})
	}
	if p == nil {
		if len(r.Match.Packages)+len(r.Match.Images) == 0 {
			warn("spec.software", "%s has no public dates and no match, so no software is found by it; check the name, or add a match", r.Software)
		}
		return out
	}
	for i, v := range r.Versions {
		if versionRE.MatchString(v.Version) && !p.hasVersion(v.Version) {
			warn(fmt.Sprintf("spec.versions[%d].version", i), "%s has no public version %s", p.Title, v.Version)
		}
		if v.ReplacedBy != "" && !p.hasVersion(v.ReplacedBy) {
			warn(fmt.Sprintf("spec.versions[%d].replacedBy", i), "%s has no public version %s", p.Title, v.ReplacedBy)
		}
	}
	return out
}

// hasVersion says whether version is of a release, or a release of it.
func (p *product) hasVersion(version string) bool {
	v := versionParts(version)
	return slices.ContainsFunc(p.Releases, func(r release) bool {
		n := versionParts(r.Name)
		return covers(n, v) > 0 || covers(v, n) > 0
	})
}
